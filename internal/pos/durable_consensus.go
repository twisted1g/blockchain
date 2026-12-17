package pos

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

// DurableConsensus couples the event-driven engine to application persistence.
// It does not own real clocks or networking. The caller closes store and journal.
type DurableConsensus struct {
	mu     sync.Mutex
	store  *ChainStore
	engine *ConsensusEngine
	failed error
}

type ConsensusView struct {
	State  *State
	TipID  Hash
	Height int64
	Round  uint32
	Step   ConsensusStep
}

func (d *DurableConsensus) View() (ConsensusView, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.viewLocked()
}

func (d *DurableConsensus) viewLocked() (ConsensusView, error) {
	if d.failed != nil {
		return ConsensusView{}, d.failed
	}
	if err := d.checkBase(); err != nil {
		return ConsensusView{}, err
	}
	e := d.engine
	if err := e.ready(); err != nil {
		return ConsensusView{}, err
	}
	return ConsensusView{State: e.base, TipID: e.parent, Height: e.height.Height(), Round: e.round, Step: e.step}, nil
}

type ConsensusInspection struct {
	ConsensusView
	ValidatorID    *ValidatorID
	VotingPower    int64
	TotalPower     int64
	Quorum         int64
	Proposer       ValidatorID
	Proposal       *Hash
	PrevotePower   int64
	PrecommitPower int64
}

// Inspect captures the node's local view of one height and round under the
// consensus lock. Vote weights refer to the observed proposal for that round.
func (d *DurableConsensus) Inspect() (ConsensusInspection, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	view, err := d.viewLocked()
	if err != nil {
		return ConsensusInspection{}, err
	}
	e := d.engine
	set := e.height.set
	proposer, err := set.Proposer(e.base.NetworkID(), view.Height, view.Round)
	if err != nil {
		return ConsensusInspection{}, err
	}
	result := ConsensusInspection{ConsensusView: view, Proposer: proposer, TotalPower: set.Weight(), Quorum: set.Quorum()}
	if e.key != nil {
		id := e.id
		result.ValidatorID = &id
		if validator, ok := set.Lookup(id); ok {
			result.VotingPower = validator.Stake
		}
	}
	if r := e.rounds[view.Round]; r != nil && r.proposal != nil {
		id := r.proposal.Proposal.BlockID
		result.Proposal = &id
		result.PrevotePower = e.blockWeight(view.Round, Prevote, id)
		result.PrecommitPower = e.blockWeight(view.Round, Precommit, id)
	}
	return result, nil
}

func (d *DurableConsensus) Position() (int64, uint32, ConsensusStep, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failed != nil {
		return 0, 0, 0, d.failed
	}
	if err := d.checkBase(); err != nil {
		return 0, 0, 0, err
	}
	if err := d.engine.ready(); err != nil {
		return 0, 0, 0, err
	}
	return d.engine.height.Height(), d.engine.round, d.engine.step, nil
}

// Gossip replays already durable local messages; it never creates a signature.
func (d *DurableConsensus) Gossip() (ConsensusOutput, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failed != nil {
		return ConsensusOutput{}, d.failed
	}
	if err := d.checkBase(); err != nil {
		return ConsensusOutput{}, err
	}
	e := d.engine
	if err := e.ready(); err != nil {
		return ConsensusOutput{}, err
	}
	out := ConsensusOutput{}
	if _, ok := e.ownProposals[e.round]; ok {
		out.Proposals = append(out.Proposals, e.envelope(e.round))
	}
	for _, step := range []uint8{Prevote, Precommit} {
		if vote, ok := e.ownVotes[ownVoteSlot{e.round, step}]; ok {
			out.Votes = append(out.Votes, vote)
		}
		if c, ok := e.messages(e.round).certificates[step]; ok {
			out.Certificates = append(out.Certificates, *cloneCertificate(&c))
		}
	}
	if e.validCertificate != nil && e.validRound != int64(e.round) {
		out.Certificates = append(out.Certificates, *cloneCertificate(e.validCertificate))
	}
	if e.step == StepPropose && e.active {
		author, _ := e.height.set.Proposer(e.base.NetworkID(), e.height.Height(), e.round)
		_, signed := e.ownProposals[e.round]
		out.NeedProposal = author == e.id && !signed
	}
	return out, nil
}

func (d *DurableConsensus) Cached(height int64, round uint32, id Hash) (ProposalEnvelope, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failed != nil {
		return ProposalEnvelope{}, d.failed
	}
	if err := d.checkBase(); err != nil {
		return ProposalEnvelope{}, err
	}
	e := d.engine
	if err := e.ready(); err != nil {
		return ProposalEnvelope{}, err
	}
	if height != e.height.Height() {
		return ProposalEnvelope{}, ErrNotFound
	}
	block, ok := e.blocks[id]
	if !ok {
		return ProposalEnvelope{}, ErrNotFound
	}
	copy := cloneBlock(block)
	result := ProposalEnvelope{Block: &copy}
	if p := e.matchingProposal(round, id); p != nil {
		result.Proposal = p.Proposal
		result.ValidRound = cloneCertificate(p.ValidRound)
	}
	return result, nil
}

func (d *DurableConsensus) checkBase() error {
	state, parent, err := d.store.View()
	if err != nil {
		return err
	}
	if state.Height() != d.engine.base.Height() || parent != d.engine.parent {
		d.failed = errors.New("application head changed outside consensus; reopen node")
		return d.failed
	}
	return nil
}

func NewDurableConsensus(store *ChainStore, key *mldsa65.PrivateKey, journal ConsensusJournal, timeouts ConsensusTimeouts) (*DurableConsensus, error) {
	if store == nil {
		return nil, errors.New("durable consensus needs a chain store")
	}
	state, parent, err := store.View()
	if err != nil {
		return nil, err
	}
	engine, err := NewConsensusEngine(state, parent, key, journal, timeouts)
	if err != nil {
		return nil, err
	}
	return &DurableConsensus{store: store, engine: engine}, nil
}

func mergeConsensusOutput(a, b ConsensusOutput) ConsensusOutput {
	a.NeedProposal = b.NeedProposal
	a.Proposals = append(a.Proposals, b.Proposals...)
	a.Votes = append(a.Votes, b.Votes...)
	a.Certificates = append(a.Certificates, b.Certificates...)
	a.Timers = append(a.Timers, b.Timers...)
	a.Requests = append(a.Requests, b.Requests...)
	a.Evidence = append(a.Evidence, b.Evidence...)
	if b.Commit != nil {
		a.Commit = b.Commit
	}
	return a
}

func (d *DurableConsensus) accept(ctx context.Context, out ConsensusOutput) (ConsensusOutput, error) {
	if out.Commit == nil {
		return out, nil
	}
	receipt, err := d.store.Commit(ctx, committedDecision(out.Commit))
	if err != nil {
		return ConsensusOutput{}, err
	}
	// SQL commit succeeded. A later journal error must halt until both stores are
	// reopened; startup will reconcile this exact crash window from saved evidence.
	next, err := d.engine.Advance(receipt.State, receipt.TipID)
	if err != nil {
		d.failed = fmt.Errorf("application committed; reopen consensus to recover journal: %w", err)
		return ConsensusOutput{}, d.failed
	}
	d.engine = next
	started, err := next.Start()
	if err != nil {
		d.failed = err
		return ConsensusOutput{}, err
	}
	out.Commit.Execution.State = receipt.State
	return mergeConsensusOutput(out, started), nil
}

func (d *DurableConsensus) process(ctx context.Context, event func(*ConsensusEngine) (ConsensusOutput, error)) (ConsensusOutput, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failed != nil {
		return ConsensusOutput{}, d.failed
	}
	if err := d.checkBase(); err != nil {
		return ConsensusOutput{}, err
	}
	out, err := event(d.engine)
	if err != nil {
		return ConsensusOutput{}, err
	}
	return d.accept(ctx, out)
}

func (d *DurableConsensus) Start(ctx context.Context) (ConsensusOutput, error) {
	return d.process(ctx, func(e *ConsensusEngine) (ConsensusOutput, error) { return e.Start() })
}
func (d *DurableConsensus) Propose(ctx context.Context, transactions [][]byte, timeUnixMS int64) (ConsensusOutput, error) {
	return d.process(ctx, func(e *ConsensusEngine) (ConsensusOutput, error) { return e.Propose(transactions, timeUnixMS) })
}
func (d *DurableConsensus) ReceiveProposal(ctx context.Context, p ProposalEnvelope) (ConsensusOutput, error) {
	return d.process(ctx, func(e *ConsensusEngine) (ConsensusOutput, error) { return e.ReceiveProposal(p) })
}
func (d *DurableConsensus) ReceiveVote(ctx context.Context, v Vote) (ConsensusOutput, error) {
	return d.process(ctx, func(e *ConsensusEngine) (ConsensusOutput, error) { return e.ReceiveVote(v) })
}
func (d *DurableConsensus) ReceiveBlock(ctx context.Context, b Block) (ConsensusOutput, error) {
	return d.process(ctx, func(e *ConsensusEngine) (ConsensusOutput, error) { return e.ReceiveBlock(b) })
}
func (d *DurableConsensus) ReceiveCertificate(ctx context.Context, c Certificate) (ConsensusOutput, error) {
	return d.process(ctx, func(e *ConsensusEngine) (ConsensusOutput, error) { return e.ReceiveCertificate(c) })
}
func (d *DurableConsensus) Timeout(ctx context.Context, timer ConsensusTimeout) (ConsensusOutput, error) {
	return d.process(ctx, func(e *ConsensusEngine) (ConsensusOutput, error) { return e.Timeout(timer) })
}

// RetryCommit is safe after a rolled-back SQL write. No vote is signed again.
func (d *DurableConsensus) RetryCommit(ctx context.Context) (ConsensusOutput, error) {
	return d.process(ctx, func(e *ConsensusEngine) (ConsensusOutput, error) {
		if err := e.ready(); err != nil {
			return ConsensusOutput{}, err
		}
		if e.step != StepCommit {
			return ConsensusOutput{}, errors.New("no pending application commit")
		}
		decision, err := e.decision(*e.commitRound)
		if err != nil {
			return ConsensusOutput{}, err
		}
		return ConsensusOutput{Commit: decision}, nil
	})
}

// Import verifies a sequential catch-up block and records consensus evidence in
// the journal before the application commit can discard this height's signatures.
func (d *DurableConsensus) Import(ctx context.Context, record CommittedBlock) (ConsensusOutput, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failed != nil {
		return ConsensusOutput{}, d.failed
	}
	if err := d.checkBase(); err != nil {
		return ConsensusOutput{}, err
	}
	state, _, err := d.store.View()
	if err != nil {
		return ConsensusOutput{}, err
	}
	id, err := record.Block.Header.ID()
	if err != nil {
		return ConsensusOutput{}, err
	}
	if record.Block.Header.Height <= state.Height() {
		_, err := d.store.Commit(ctx, record)
		return ConsensusOutput{}, err
	}
	out, err := d.engine.AdoptCommit(record.Block, record.Proposal, record.ValidRound, record.Certificate)
	if err != nil {
		return ConsensusOutput{}, err
	}
	out, err = d.accept(ctx, out)
	if err != nil {
		return ConsensusOutput{}, err
	}
	_, tip, err := d.store.View()
	if err != nil {
		return ConsensusOutput{}, err
	}
	if tip != id {
		return ConsensusOutput{}, ErrConflictingBlock
	}
	return out, nil
}
