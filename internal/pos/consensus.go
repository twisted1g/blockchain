package pos

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

type voteSlot struct {
	Step      uint8
	Validator ValidatorID
}
type ownVoteSlot struct {
	Round uint32
	Step  uint8
}
type consensusRound struct {
	certificates   map[uint8]Certificate
	proposal       *ProposalEnvelope
	alternatives   []*ProposalEnvelope
	votes          map[voteSlot]Vote
	prevoteTimer   bool
	precommitTimer bool
}

// ConsensusEngine is driven by one event loop. Every successful event is saved
// before its output can be sent. A journal error permanently halts this instance.
type ConsensusEngine struct {
	base             *State
	height           *HeightState
	parent           Hash
	key              *mldsa65.PrivateKey
	id               ValidatorID
	active           bool
	journal          ConsensusJournal
	timeouts         ConsensusTimeouts
	round            uint32
	step             ConsensusStep
	lockedBlock      Hash
	lockedRound      int64
	validBlock       Hash
	validRound       int64
	validCertificate *Certificate
	rounds           map[uint32]*consensusRound
	blocks           map[Hash]Block
	ownVotes         map[ownVoteSlot]Vote
	ownProposals     map[uint32]Proposal
	evidence         []Equivocation
	requested        map[ConsensusRequest]bool
	commitRound      *uint32
	started          bool
	halted           error
}

func NewConsensusEngine(state *State, parent Hash, key *mldsa65.PrivateKey, journal ConsensusJournal, timeouts ConsensusTimeouts) (*ConsensusEngine, error) {
	if journal == nil {
		return nil, errors.New("consensus requires a durable journal")
	}
	if timeouts == (ConsensusTimeouts{}) {
		timeouts = DefaultConsensusTimeouts()
	}
	if err := timeouts.validate(); err != nil {
		return nil, err
	}
	h, err := state.PrepareHeight()
	if err != nil {
		return nil, err
	}
	e := &ConsensusEngine{base: state, height: h, parent: parent, key: key, journal: journal, timeouts: timeouts, step: StepPropose,
		lockedRound: -1, validRound: -1, rounds: make(map[uint32]*consensusRound), blocks: make(map[Hash]Block),
		ownVotes: make(map[ownVoteSlot]Vote), ownProposals: make(map[uint32]Proposal), requested: make(map[ConsensusRequest]bool)}
	if key != nil {
		e.id = IDFromPublicKey(publicKey(key))
		_, e.active = h.set.Lookup(e.id)
	}
	snapshot, err := journal.Load()
	if err != nil {
		return nil, err
	}
	if snapshot != nil {
		if snapshot.Height == h.Height() {
			if err := e.restore(*snapshot); err != nil {
				return nil, fmt.Errorf("restore consensus journal: %w", err)
			}
		} else {
			// Application storage may have committed the previous height before a crash.
			if err := e.acceptPreviousCommit(*snapshot); err != nil {
				return nil, err
			}
			if err := e.persist(); err != nil {
				return nil, err
			}
		}
	} else if err := e.persist(); err != nil {
		return nil, err
	}
	return e, nil
}

func (e *ConsensusEngine) Round() uint32         { return e.round }
func (e *ConsensusEngine) Step() ConsensusStep   { return e.step }
func (e *ConsensusEngine) Locked() (Hash, int64) { return e.lockedBlock, e.lockedRound }
func (e *ConsensusEngine) Valid() (Hash, int64)  { return e.validBlock, e.validRound }

func (e *ConsensusEngine) messages(round uint32) *consensusRound {
	r := e.rounds[round]
	if r == nil {
		r = &consensusRound{votes: make(map[voteSlot]Vote), certificates: make(map[uint8]Certificate)}
		e.rounds[round] = r
	}
	return r
}

func (e *ConsensusEngine) allowedRound(round uint32) bool {
	return uint64(round) <= uint64(e.round)+MaxFutureRounds
}

func (e *ConsensusEngine) timer(out *ConsensusOutput, step ConsensusStep) {
	out.Timers = append(out.Timers, ConsensusTimeout{Height: e.height.Height(), Round: e.round, Step: step, After: e.timeouts.duration(step, e.round)})
}

func (e *ConsensusEngine) Start() (ConsensusOutput, error) {
	if e.halted != nil {
		return ConsensusOutput{}, e.halted
	}
	if e.started {
		return ConsensusOutput{}, nil
	}
	e.started = true
	out := ConsensusOutput{}
	if e.step == StepPropose {
		e.timer(&out, StepPropose)
	}
	if p, ok := e.ownProposals[e.round]; ok {
		out.Proposals = append(out.Proposals, e.envelope(p.Round))
	}
	for _, step := range []uint8{Prevote, Precommit} {
		if cert, ok := e.messages(e.round).certificates[step]; ok {
			out.Certificates = append(out.Certificates, *cloneCertificate(&cert))
		}
		if vote, ok := e.ownVotes[ownVoteSlot{e.round, step}]; ok {
			out.Votes = append(out.Votes, vote)
		}
	}
	if e.step == StepCommit {
		decision, err := e.decision(*e.commitRound)
		if err != nil {
			e.halted = err
			return ConsensusOutput{}, err
		}
		out.Commit = decision
	} else if err := e.progress(&out); err != nil {
		e.halted = err
		return ConsensusOutput{}, err
	}
	return e.finish(out)
}

func (e *ConsensusEngine) ready() error {
	if e.halted != nil {
		return e.halted
	}
	if !e.started {
		return errors.New("consensus engine has not started")
	}
	return nil
}

func (e *ConsensusEngine) finish(out ConsensusOutput) (ConsensusOutput, error) {
	if err := e.persist(); err != nil {
		e.halted = fmt.Errorf("consensus journal failed; signing stopped: %w", err)
		return ConsensusOutput{}, e.halted
	}
	if e.step == StepPropose && e.active {
		author, _ := e.height.set.Proposer(e.base.networkID, e.height.Height(), e.round)
		_, signed := e.ownProposals[e.round]
		out.NeedProposal = author == e.id && !signed
	}
	return out, nil
}

func (e *ConsensusEngine) update(fn func(*ConsensusOutput) (bool, error)) (ConsensusOutput, error) {
	if err := e.ready(); err != nil {
		return ConsensusOutput{}, err
	}
	if e.step == StepCommit {
		return ConsensusOutput{}, nil
	}
	out := ConsensusOutput{}
	changed, err := fn(&out)
	if err != nil {
		return ConsensusOutput{}, err
	}
	if !changed {
		return ConsensusOutput{}, nil
	}
	if err := e.progress(&out); err != nil {
		e.halted = err
		return ConsensusOutput{}, err
	}
	return e.finish(out)
}

func cloneCertificate(c *Certificate) *Certificate {
	if c == nil {
		return nil
	}
	copy := *c
	copy.Entries = slices.Clone(c.Entries)
	return &copy
}

func cloneBlock(block Block) Block {
	copy := block
	copy.Transactions = make([][]byte, len(block.Transactions))
	for i, tx := range block.Transactions {
		copy.Transactions[i] = slices.Clone(tx)
	}
	return copy
}

func (e *ConsensusEngine) envelope(round uint32) ProposalEnvelope {
	r := e.rounds[round]
	copy := ProposalEnvelope{Proposal: r.proposal.Proposal, ValidRound: cloneCertificate(r.proposal.ValidRound)}
	if block, ok := e.blocks[copy.Proposal.BlockID]; ok {
		owned := cloneBlock(block)
		copy.Block = &owned
	}
	return copy
}

func (e *ConsensusEngine) verifyEnvelope(p ProposalEnvelope) error {
	if p.Proposal.Height != e.height.Height() || !e.allowedRound(p.Proposal.Round) {
		return errors.New("proposal outside current height or round window")
	}
	if err := p.Proposal.Verify(e.base.networkID, e.height.set); err != nil {
		return err
	}
	if p.Proposal.ValidRound == -1 {
		if p.ValidRound != nil {
			return errors.New("fresh proposal has unexpected certificate")
		}
	} else {
		c := p.ValidRound
		if c == nil || c.Height != p.Proposal.Height || int64(c.Round) != p.Proposal.ValidRound || c.Step != Prevote || c.BlockID != p.Proposal.BlockID {
			return errors.New("proposal certificate context mismatch")
		}
		if err := c.Verify(e.base.networkID, e.height.set); err != nil {
			return err
		}
	}
	if p.Block != nil {
		if _, err := e.height.verifyBlock(e.parent, *p.Block); err != nil {
			return err
		}
		if err := p.Proposal.VerifyBlock(e.base.networkID, e.height.set, *p.Block, p.ValidRound); err != nil {
			return err
		}
	}
	return nil
}

func (e *ConsensusEngine) Propose(transactions [][]byte, timeUnixMS int64) (ConsensusOutput, error) {
	return e.update(func(out *ConsensusOutput) (bool, error) {
		if !e.active || e.step != StepPropose {
			return false, errors.New("cannot propose at this step")
		}
		author, _ := e.height.set.Proposer(e.base.networkID, e.height.Height(), e.round)
		if author != e.id {
			return false, errors.New("local validator is not this round's proposer")
		}
		if _, ok := e.ownProposals[e.round]; ok {
			out.Proposals = append(out.Proposals, e.envelope(e.round))
			return true, nil
		}
		var block Block
		validRound := int64(-1)
		var certificate *Certificate
		if e.validRound >= 0 {
			block = e.blocks[e.validBlock]
			validRound = e.validRound
			certificate = cloneCertificate(e.validCertificate)
		} else {
			execution, err := e.height.Execute(e.id, transactions)
			if err != nil {
				return false, err
			}
			root, err := TransactionRoot(transactions)
			if err != nil {
				return false, err
			}
			block = Block{Header: Header{Version: 1, NetworkID: e.base.networkID, Height: e.height.Height(), ParentID: e.parent,
				OriginRound: e.round, TimeUnixMS: timeUnixMS, TxCount: uint32(len(transactions)), TxRoot: root, AppHash: execution.State.Hash()}, Transactions: transactions}
			if err := block.Sign(e.key); err != nil {
				return false, err
			}
		}
		id, err := block.Header.ID()
		if err != nil {
			return false, err
		}
		p := Proposal{NetworkID: e.base.networkID, Height: e.height.Height(), Round: e.round, ValidRound: validRound, BlockID: id}
		if err := p.Sign(e.key); err != nil {
			return false, err
		}
		e.ownProposals[e.round] = p
		e.messages(e.round).proposal = &ProposalEnvelope{Proposal: p, ValidRound: certificate}
		e.cacheBlock(block)
		out.Proposals = append(out.Proposals, e.envelope(e.round))
		return true, nil
	})
}

func (e *ConsensusEngine) ReceiveProposal(envelope ProposalEnvelope) (ConsensusOutput, error) {
	return e.update(func(out *ConsensusOutput) (bool, error) {
		if err := e.verifyEnvelope(envelope); err != nil {
			return false, err
		}
		p := envelope.Proposal
		if p.ProposerID == e.id {
			own, ok := e.ownProposals[p.Round]
			if !ok || !sameProposal(own, p) {
				e.halted = errors.New("local key signed an unrecorded proposal")
				return false, e.halted
			}
		}
		r := e.messages(p.Round)
		if r.proposal != nil {
			if !sameProposal(r.proposal.Proposal, p) {
				a, _ := r.proposal.Proposal.MarshalBinary()
				b, _ := p.MarshalBinary()
				changed := e.recordEvidence("proposal", a, b, out)
				known := false
				for _, alternative := range r.alternatives {
					if sameProposal(alternative.Proposal, p) {
						known = true
					}
				}
				if !known {
					copy := &ProposalEnvelope{Proposal: p, ValidRound: cloneCertificate(envelope.ValidRound)}
					if len(r.alternatives) < 2 {
						r.alternatives = append(r.alternatives, copy)
						changed = true
					} else if e.blockWeight(p.Round, Precommit, p.BlockID) >= e.height.set.Quorum() {
						r.alternatives[0] = copy
						changed = true
					}
				}
				if envelope.Block != nil && (changed || known) {
					e.cacheBlock(*envelope.Block)
					changed = true
				}
				return changed, nil
			}
			if envelope.Block != nil {
				if _, ok := e.blocks[p.BlockID]; !ok {
					e.cacheBlock(*envelope.Block)
					return true, nil
				}
			}
			return false, nil
		}
		r.proposal = &ProposalEnvelope{Proposal: p, ValidRound: cloneCertificate(envelope.ValidRound)}
		if envelope.Block != nil {
			e.cacheBlock(*envelope.Block)
		}
		return true, nil
	})
}

func sameProposal(a, b Proposal) bool {
	a.Signature = Signature{}
	b.Signature = Signature{}
	return a == b
}
func sameVote(a, b Vote) bool { a.Signature = Signature{}; b.Signature = Signature{}; return a == b }

func (e *ConsensusEngine) recordEvidence(kind string, first, second []byte, out *ConsensusOutput) bool {
	for _, saved := range e.evidence {
		if saved.Kind == kind && bytes.Equal(saved.First, first) {
			return false
		}
	}
	item := Equivocation{Kind: kind, First: slices.Clone(first), Second: slices.Clone(second)}
	e.evidence = append(e.evidence, item)
	out.Evidence = append(out.Evidence, Equivocation{Kind: kind, First: slices.Clone(first), Second: slices.Clone(second)})
	return true
}

func (e *ConsensusEngine) ReceiveVote(vote Vote) (ConsensusOutput, error) {
	return e.update(func(out *ConsensusOutput) (bool, error) {
		if vote.Height != e.height.Height() || !e.allowedRound(vote.Round) {
			return false, errors.New("vote outside current height or round window")
		}
		if err := vote.Verify(e.base.networkID, e.height.set); err != nil {
			return false, err
		}
		if vote.ValidatorID == e.id {
			own, ok := e.ownVotes[ownVoteSlot{vote.Round, vote.Step}]
			if !ok || !sameVote(own, vote) {
				e.halted = errors.New("local key signed an unrecorded vote")
				return false, e.halted
			}
		}
		r := e.messages(vote.Round)
		slot := voteSlot{vote.Step, vote.ValidatorID}
		if first, ok := r.votes[slot]; ok {
			if sameVote(first, vote) {
				return false, nil
			}
			a, _ := first.MarshalBinary()
			b, _ := vote.MarshalBinary()
			return e.recordEvidence("vote", a, b, out), nil
		}
		r.votes[slot] = vote
		return true, nil
	})
}

func (e *ConsensusEngine) ReceiveBlock(block Block) (ConsensusOutput, error) {
	return e.update(func(out *ConsensusOutput) (bool, error) {
		if !e.allowedRound(block.Header.OriginRound) {
			return false, errors.New("block outside round window")
		}
		if _, err := e.height.verifyBlock(e.parent, block); err != nil {
			return false, err
		}
		id, _ := block.Header.ID()
		if _, ok := e.blocks[id]; ok {
			return false, nil
		}
		e.cacheBlock(block)
		return true, nil
	})
}

// ReceiveCertificate accepts a quorum proof independently of first-seen votes.
// An equivocator's earlier nil vote must not invalidate a later valid proof.
func (e *ConsensusEngine) ReceiveCertificate(c Certificate) (ConsensusOutput, error) {
	return e.update(func(out *ConsensusOutput) (bool, error) {
		if c.Height != e.height.Height() || !e.allowedRound(c.Round) {
			return false, errors.New("certificate outside height or round window")
		}
		if err := c.Verify(e.base.networkID, e.height.set); err != nil {
			return false, err
		}
		for _, entry := range c.Entries {
			if entry.ValidatorID == e.id {
				own, ok := e.ownVotes[ownVoteSlot{c.Round, c.Step}]
				if !ok || own.Target != BlockTarget || own.BlockID != c.BlockID {
					e.halted = errors.New("certificate contains an unrecorded local signature")
					return false, e.halted
				}
			}
		}
		r := e.messages(c.Round)
		if old, ok := r.certificates[c.Step]; ok {
			if old.BlockID != c.BlockID {
				return false, errors.New("conflicting quorum certificates violate the fault assumption")
			}
			return false, nil
		}
		for _, entry := range c.Entries {
			vote := Vote{NetworkID: c.NetworkID, Height: c.Height, Round: c.Round, Step: c.Step, Target: BlockTarget, BlockID: c.BlockID, ValidatorID: entry.ValidatorID, Signature: entry.Signature}
			if old, ok := r.votes[voteSlot{c.Step, entry.ValidatorID}]; ok && !sameVote(old, vote) {
				a, _ := old.MarshalBinary()
				b, _ := vote.MarshalBinary()
				e.recordEvidence("vote", a, b, out)
			}
		}
		r.certificates[c.Step] = *cloneCertificate(&c)
		return true, nil
	})
}

func (e *ConsensusEngine) cacheBlock(block Block) {
	id, _ := block.Header.ID()
	if len(e.blocks) >= MaxCachedBlocks {
		ids := make([]Hash, 0, len(e.blocks))
		for old := range e.blocks {
			if old == e.lockedBlock || old == e.validBlock || old == id {
				continue
			}
			if r := e.rounds[e.round]; r != nil && r.proposal != nil && r.proposal.Proposal.BlockID == old {
				continue
			}
			ids = append(ids, old)
		}
		slices.SortFunc(ids, func(a, b Hash) int { return bytes.Compare(a[:], b[:]) })
		if len(ids) > 0 {
			delete(e.blocks, ids[0])
			for request := range e.requested {
				if request.BlockID == ids[0] {
					delete(e.requested, request)
				}
			}
		}
	}
	e.blocks[id] = cloneBlock(block)
	for request := range e.requested {
		if request.BlockID == id && !request.Proposal {
			delete(e.requested, request)
		}
	}
}

func (e *ConsensusEngine) Timeout(timeout ConsensusTimeout) (ConsensusOutput, error) {
	return e.update(func(out *ConsensusOutput) (bool, error) {
		if timeout.Height != e.height.Height() || timeout.Round != e.round {
			return false, nil
		}
		r := e.messages(e.round)
		if timeout.Step == StepPrecommit && r.precommitTimer {
			if e.round == math.MaxUint32 {
				e.halted = errors.New("consensus round exhausted")
				return false, e.halted
			}
			e.enterRound(e.round+1, out)
			return true, nil
		}
		if timeout.Step != e.step {
			return false, nil
		}
		switch e.step {
		case StepPropose:
			return true, e.sendVote(Prevote, NilTarget, Hash{}, out)
		case StepPrevote:
			if !r.prevoteTimer {
				return false, nil
			}
			return true, e.sendVote(Precommit, NilTarget, Hash{}, out)
		}
		return false, nil
	})
}

// Advance is called only after the runner has atomically committed the decision.
func (e *ConsensusEngine) Advance(committed *State, parent Hash) (*ConsensusEngine, error) {
	if err := e.ready(); err != nil {
		return nil, err
	}
	if e.step != StepCommit {
		return nil, errors.New("cannot advance an uncommitted height")
	}
	decision, err := e.decision(*e.commitRound)
	if err != nil {
		return nil, err
	}
	id, _ := decision.Block.Header.ID()
	if committed == nil || committed.Height() != e.height.Height() || committed.NetworkID() != e.base.NetworkID() || committed.Hash() != decision.Execution.State.Hash() || parent != id {
		return nil, errors.New("committed application state does not match decision")
	}
	next, err := NewConsensusEngine(committed, parent, e.key, e.journal, e.timeouts)
	if err == nil {
		e.halted = errors.New("consensus engine advanced to next height")
	}
	return next, err
}
