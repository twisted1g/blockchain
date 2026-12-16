package pos

import (
	"bytes"
	"errors"
	"math/rand"
	"path/filepath"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

func fixtureKeys(f stateFixture) map[ValidatorID]*mldsa65.PrivateKey {
	keys := make(map[ValidatorID]*mldsa65.PrivateKey)
	for _, key := range f.validators {
		keys[IDFromPublicKey(publicKey(key))] = key
	}
	return keys
}

func newTestEngine(t *testing.T, s *State, key *mldsa65.PrivateKey) (*ConsensusEngine, *SQLiteJournal, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "consensus.sqlite")
	j, err := OpenConsensusJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	e, err := NewConsensusEngine(s, Hash{}, key, j, ConsensusTimeouts{})
	if err != nil {
		t.Fatal(err)
	}
	return e, j, path
}

func externalVote(t *testing.T, s *State, key *mldsa65.PrivateKey, round uint32, step, target uint8, id Hash) Vote {
	t.Helper()
	v := Vote{NetworkID: s.NetworkID(), Height: s.Height() + 1, Round: round, Step: step, Target: target, BlockID: id}
	if err := v.Sign(key); err != nil {
		t.Fatal(err)
	}
	return v
}

func requireOutput(t *testing.T, out ConsensusOutput, err error) ConsensusOutput {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func start(t *testing.T, e *ConsensusEngine) ConsensusOutput {
	t.Helper()
	out, err := e.Start()
	return requireOutput(t, out, err)
}
func deliverVote(t *testing.T, e *ConsensusEngine, v Vote) ConsensusOutput {
	t.Helper()
	out, err := e.ReceiveVote(v)
	return requireOutput(t, out, err)
}
func deliverProposal(t *testing.T, e *ConsensusEngine, p ProposalEnvelope) ConsensusOutput {
	t.Helper()
	out, err := e.ReceiveProposal(p)
	return requireOutput(t, out, err)
}

func TestConsensusNetworkMessagePermutations(t *testing.T) {
	for _, weights := range [][]int64{{1000, 1000, 1000, 1000}, {4, 3, 2, 1}} {
		for seed := int64(0); seed < 5; seed++ {
			f := fixture(t, weights...)
			type event struct {
				to          int
				proposal    *ProposalEnvelope
				block       *Block
				vote        *Vote
				certificate *Certificate
				propose     bool
				round       uint32
			}
			var queue []event
			engines := make([]*ConsensusEngine, len(weights))
			commits := make(map[int]*CommitDecision)
			var enqueue func(int, ConsensusOutput)
			enqueue = func(from int, out ConsensusOutput) {
				if out.Commit != nil {
					commits[from] = out.Commit
				}
				if out.NeedProposal {
					queue = append(queue, event{to: from, propose: true, round: engines[from].Round()})
				}
				for to := range engines {
					if to == from {
						continue
					}
					for _, p := range out.Proposals {
						copy := p
						block := copy.Block
						copy.Block = nil
						queue = append(queue, event{to: to, proposal: &copy})
						if block != nil {
							queue = append(queue, event{to: to, block: block})
						}
					}
					for _, v := range out.Votes {
						copy := v
						queue = append(queue, event{to: to, vote: &copy})
					}
					for _, c := range out.Certificates {
						copy := *cloneCertificate(&c)
						queue = append(queue, event{to: to, certificate: &copy})
					}
				}
			}
			for i, key := range f.validators {
				engines[i], _, _ = newTestEngine(t, f.state, key)
			}
			for i, e := range engines {
				enqueue(i, start(t, e))
			}
			random := rand.New(rand.NewSource(seed))
			for count := 0; len(queue) > 0 && count < 1000; count++ {
				index := random.Intn(len(queue))
				ev := queue[index]
				queue[index] = queue[len(queue)-1]
				queue = queue[:len(queue)-1]
				e := engines[ev.to]
				var out ConsensusOutput
				var err error
				switch {
				case ev.proposal != nil:
					out, err = e.ReceiveProposal(*ev.proposal)
				case ev.block != nil:
					out, err = e.ReceiveBlock(*ev.block)
				case ev.vote != nil:
					out, err = e.ReceiveVote(*ev.vote)
				case ev.certificate != nil:
					out, err = e.ReceiveCertificate(*ev.certificate)
				case ev.propose:
					if e.Round() != ev.round || e.Step() != StepPropose {
						continue
					}
					out, err = e.Propose(nil, 1)
				}
				if err != nil {
					t.Fatal(err)
				}
				enqueue(ev.to, out)
			}
			if len(commits) != len(engines) {
				t.Fatalf("seed %d weights %v: committed %d nodes", seed, weights, len(commits))
			}
			id, _ := commits[0].Block.Header.ID()
			for i, decision := range commits {
				other, _ := decision.Block.Header.ID()
				if other != id || decision.Execution.State.Hash() != commits[0].Execution.State.Hash() {
					t.Fatalf("node %d committed a conflicting value", i)
				}
			}
		}
	}
}

func TestConsensusRestartAfterDurableVoteAndLock(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	keys := fixtureKeys(f)
	block, _ := makeCandidate(t, f.state, Hash{}, keys)
	id, _ := block.Header.ID()
	h, _ := f.state.PrepareHeight()
	p, _ := commitEvidence(t, f.state, block, h.set, keys)
	var key *mldsa65.PrivateKey
	for _, candidate := range f.validators {
		if IDFromPublicKey(publicKey(candidate)) != p.ProposerID {
			key = candidate
			break
		}
	}
	e, j, path := newTestEngine(t, f.state, key)
	start(t, e)
	prevote := deliverProposal(t, e, ProposalEnvelope{Proposal: p, Block: &block})
	if len(prevote.Votes) != 1 || prevote.Votes[0].Step != Prevote {
		t.Fatal("proposal did not produce one prevote")
	}
	var precommit Vote
	for _, candidate := range f.validators {
		if candidate == key {
			continue
		}
		out := deliverVote(t, e, externalVote(t, f.state, candidate, 0, Prevote, BlockTarget, id))
		for _, v := range out.Votes {
			if v.Step == Precommit {
				precommit = v
			}
		}
		if precommit.Signature != (Signature{}) {
			break
		}
	}
	if locked, round := e.Locked(); locked != id || round != 0 {
		t.Fatal("prevote quorum did not lock")
	}
	if precommit.Step != Precommit {
		t.Fatal("quorum did not produce precommit")
	}
	// Crash point: Save has finished, but the caller has not broadcast precommit.
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenConsensusJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	recovered, err := NewConsensusEngine(f.state, Hash{}, key, reopened, ConsensusTimeouts{})
	if err != nil {
		t.Fatal(err)
	}
	out := start(t, recovered)
	if len(out.Votes) != 2 || out.Votes[1] != precommit || out.Votes[0] != prevote.Votes[0] {
		t.Fatal("restart did not replay exact signed bytes")
	}
	if locked, round := recovered.Locked(); locked != id || round != 0 {
		t.Fatal("restart lost lock")
	}
	var decision *CommitDecision
	for _, candidate := range f.validators {
		if candidate == key {
			continue
		}
		out := deliverVote(t, recovered, externalVote(t, f.state, candidate, 0, Precommit, BlockTarget, id))
		if out.Commit != nil {
			decision = out.Commit
			break
		}
	}
	if decision == nil {
		t.Fatal("recovered validator did not commit")
	}
	// A crash after application commit can open the next height from the old WAL.
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	advancedJournal, err := OpenConsensusJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer advancedJournal.Close()
	next, err := NewConsensusEngine(decision.Execution.State, id, key, advancedJournal, ConsensusTimeouts{})
	if err != nil {
		t.Fatal(err)
	}
	if next.height.Height() != 2 || next.round != 0 || next.lockedRound != -1 {
		t.Fatal("next height retained old lock or round")
	}
}

func TestConsensusLatePrevotesAndNilPrecommit(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	keys := fixtureKeys(f)
	block, _ := makeCandidate(t, f.state, Hash{}, keys)
	id, _ := block.Header.ID()
	h, _ := f.state.PrepareHeight()
	p, _ := commitEvidence(t, f.state, block, h.set, keys)
	key := keys[p.ProposerID]
	e, _, _ := newTestEngine(t, f.state, key)
	start(t, e)
	out, err := e.Propose(nil, 1)
	out = requireOutput(t, out, err)
	if len(out.Proposals) != 1 {
		t.Fatal("missing proposal")
	}
	var other []*mldsa65.PrivateKey
	for _, candidate := range f.validators {
		if candidate != key {
			other = append(other, candidate)
		}
	}
	deliverVote(t, e, externalVote(t, f.state, other[0], 0, Prevote, BlockTarget, id))
	out = deliverVote(t, e, externalVote(t, f.state, other[1], 0, Prevote, NilTarget, Hash{}))
	var timeout ConsensusTimeout
	for _, timer := range out.Timers {
		if timer.Step == StepPrevote {
			timeout = timer
		}
	}
	if timeout.Step != StepPrevote {
		t.Fatal("mixed prevote quorum did not start timeout")
	}
	out, err = e.Timeout(timeout)
	out = requireOutput(t, out, err)
	if len(out.Votes) != 1 || out.Votes[0].Step != Precommit || out.Votes[0].Target != NilTarget {
		t.Fatal("prevote timeout did not produce nil precommit")
	}
	deliverVote(t, e, externalVote(t, f.state, other[2], 0, Prevote, BlockTarget, id))
	if valid, round := e.Valid(); valid != id || round != 0 {
		t.Fatal("late quorum did not update valid value")
	}
	if _, round := e.Locked(); round != -1 {
		t.Fatal("late prevotes changed lock after nil precommit")
	}
	if e.ownVotes[ownVoteSlot{0, Precommit}].Target != NilTarget {
		t.Fatal("late quorum replaced an already signed precommit")
	}
	for _, candidate := range other[:2] {
		out = deliverVote(t, e, externalVote(t, f.state, candidate, 0, Precommit, NilTarget, Hash{}))
	}
	for _, timer := range out.Timers {
		if timer.Step == StepPrecommit {
			timeout = timer
		}
	}
	out, err = e.Timeout(timeout)
	requireOutput(t, out, err)
	if e.Round() != 1 {
		t.Fatal("nil precommit quorum did not advance round")
	}
	if valid, round := e.Valid(); valid != id || round != 0 {
		t.Fatal("new round lost valid value")
	}
	// An old timeout cannot advance or change the next round.
	before := e.Round()
	out, err = e.Timeout(timeout)
	requireOutput(t, out, err)
	if e.Round() != before || len(out.Votes) != 0 {
		t.Fatal("stale timeout acted on another round")
	}
}

func TestConsensusRoundJumpDeduplicatesSenders(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	e, _, _ := newTestEngine(t, f.state, nil)
	start(t, e)
	deliverVote(t, e, externalVote(t, f.state, f.validators[0], 5, Prevote, NilTarget, Hash{}))
	deliverVote(t, e, externalVote(t, f.state, f.validators[0], 5, Precommit, NilTarget, Hash{}))
	if e.Round() != 0 {
		t.Fatal("counted one validator twice for round jump")
	}
	deliverVote(t, e, externalVote(t, f.state, f.validators[1], 5, Prevote, NilTarget, Hash{}))
	if e.Round() != 5 {
		t.Fatal("did not jump on >1/3 sender weight")
	}
	v := externalVote(t, f.state, f.validators[2], 70, Prevote, NilTarget, Hash{})
	if _, err := e.ReceiveVote(v); err == nil {
		t.Fatal("accepted an unbounded future round")
	}
}

type failingJournal struct {
	ConsensusJournal
	fail bool
}

func (j *failingJournal) Save(snapshot ConsensusSnapshot) error {
	if j.fail {
		return errors.New("injected disk failure")
	}
	return j.ConsensusJournal.Save(snapshot)
}

func TestConsensusJournalFailureSuppressesBroadcast(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	keys := fixtureKeys(f)
	block, _ := makeCandidate(t, f.state, Hash{}, keys)
	h, _ := f.state.PrepareHeight()
	p, _ := commitEvidence(t, f.state, block, h.set, keys)
	var key *mldsa65.PrivateKey
	for _, k := range f.validators {
		if IDFromPublicKey(publicKey(k)) != p.ProposerID {
			key = k
			break
		}
	}
	_, j, _ := newTestEngine(t, f.state, key)
	wrapper := &failingJournal{ConsensusJournal: j}
	e, err := NewConsensusEngine(f.state, Hash{}, key, wrapper, ConsensusTimeouts{})
	if err != nil {
		t.Fatal(err)
	}
	start(t, e)
	wrapper.fail = true
	out, err := e.ReceiveProposal(ProposalEnvelope{Proposal: p, Block: &block})
	if err == nil || len(out.Votes) != 0 || out.Commit != nil {
		t.Fatal("broadcast escaped a failed journal write")
	}
	wrapper.fail = false
	if _, err := e.Timeout(ConsensusTimeout{Height: 1, Step: StepPropose}); err == nil {
		t.Fatal("engine resumed signing after journal failure")
	}
	saved, err := j.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.OwnVotes) != 0 {
		t.Fatal("failed write unexpectedly persisted a signature")
	}
}

func TestConsensusEquivocationAndCommitDataOrder(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	keys := fixtureKeys(f)
	block, _ := makeCandidate(t, f.state, Hash{}, keys)
	id, _ := block.Header.ID()
	h, _ := f.state.PrepareHeight()
	p, _ := commitEvidence(t, f.state, block, h.set, keys)
	e, _, _ := newTestEngine(t, f.state, nil)
	start(t, e)
	for _, key := range f.validators[:3] {
		deliverVote(t, e, externalVote(t, f.state, key, 0, Precommit, BlockTarget, id))
	}
	if e.Step() == StepCommit {
		t.Fatal("committed without a block or proposal")
	}
	bad := externalVote(t, f.state, f.validators[0], 0, Precommit, NilTarget, Hash{})
	out := deliverVote(t, e, bad)
	if len(out.Evidence) != 1 {
		t.Fatal("conflicting signature was not recorded")
	}
	if out := deliverVote(t, e, bad); len(out.Evidence) != 0 {
		t.Fatal("duplicate conflict generated extra evidence")
	}
	out, err := e.ReceiveBlock(block)
	requireOutput(t, out, err)
	if e.Step() == StepCommit {
		t.Fatal("committed without signed round proposal")
	}
	out = deliverProposal(t, e, ProposalEnvelope{Proposal: p})
	if out.Commit == nil {
		t.Fatal("did not commit after delayed block and proposal")
	}
	encoded, _ := out.Commit.Block.MarshalBinary()
	original, _ := block.MarshalBinary()
	if !bytes.Equal(encoded, original) {
		t.Fatal("commit changed block bytes")
	}
}

func TestConsensusValidCertificateAfterEquivocation(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	keys := fixtureKeys(f)
	block, _ := makeCandidate(t, f.state, Hash{}, keys)
	h, _ := f.state.PrepareHeight()
	p, c := commitEvidence(t, f.state, block, h.set, keys)
	e, _, _ := newTestEngine(t, f.state, nil)
	start(t, e)
	// An equivocator's first vote cannot make an otherwise valid proof unusable.
	deliverVote(t, e, externalVote(t, f.state, f.validators[0], 0, Precommit, NilTarget, Hash{}))
	deliverProposal(t, e, ProposalEnvelope{Proposal: p, Block: &block})
	out, err := e.ReceiveCertificate(c)
	out = requireOutput(t, out, err)
	if out.Commit == nil || len(out.Evidence) != 1 {
		t.Fatal("valid quorum certificate was hidden by first-seen conflicting vote")
	}
}

func TestConsensusPrecommitsBeforePrevotesCanAdvanceRound(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	e, _, _ := newTestEngine(t, f.state, nil)
	start(t, e)
	var out ConsensusOutput
	for _, key := range f.validators[:3] {
		out = deliverVote(t, e, externalVote(t, f.state, key, 0, Precommit, NilTarget, Hash{}))
	}
	var timer ConsensusTimeout
	for _, item := range out.Timers {
		if item.Step == StepPrecommit {
			timer = item
		}
	}
	if timer.Step != StepPrecommit {
		t.Fatal("missing next-round timer for early precommit quorum")
	}
	out, err := e.Timeout(timer)
	requireOutput(t, out, err)
	if e.Round() != 1 {
		t.Fatal("waiting forever for earlier voting steps after precommit quorum")
	}
}

func TestConsensusReproposalPreservesOriginalBlock(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	keys := fixtureKeys(f)
	h, _ := f.state.PrepareHeight()
	nextAuthor, _ := h.set.Proposer(f.state.NetworkID(), 1, 1)
	e, _, _ := newTestEngine(t, f.state, keys[nextAuthor])
	start(t, e)
	block, _ := makeCandidate(t, f.state, Hash{}, keys)
	id, _ := block.Header.ID()
	p, _ := commitEvidence(t, f.state, block, h.set, keys)
	if p.ProposerID == e.id {
		out, err := e.Propose(nil, 1)
		requireOutput(t, out, err)
	} else {
		deliverProposal(t, e, ProposalEnvelope{Proposal: p, Block: &block})
	}
	for validator, key := range keys {
		if validator != e.id {
			deliverVote(t, e, externalVote(t, f.state, key, 0, Prevote, BlockTarget, id))
		}
	}
	if locked, round := e.Locked(); locked != id || round != 0 {
		t.Fatal("missing round-zero lock")
	}
	var out ConsensusOutput
	for validator, key := range keys {
		if validator != e.id {
			out = deliverVote(t, e, externalVote(t, f.state, key, 0, Precommit, NilTarget, Hash{}))
		}
	}
	// The local block precommit and three nil precommits form an any-target quorum.
	var timer ConsensusTimeout
	for _, item := range out.Timers {
		if item.Step == StepPrecommit {
			timer = item
		}
	}
	if timer.Step == 0 {
		timer = ConsensusTimeout{Height: 1, Round: 0, Step: StepPrecommit}
	}
	out, err := e.Timeout(timer)
	requireOutput(t, out, err)
	if e.Round() != 1 {
		t.Fatal("did not advance from split precommits")
	}
	out, err = e.Propose([][]byte{[]byte("different transaction")}, 99)
	out = requireOutput(t, out, err)
	if len(out.Proposals) != 1 || out.Proposals[0].Proposal.ValidRound != 0 || out.Proposals[0].ValidRound == nil {
		t.Fatal("missing reproposal certificate")
	}
	original, _ := block.MarshalBinary()
	repeated, _ := out.Proposals[0].Block.MarshalBinary()
	if !bytes.Equal(original, repeated) {
		t.Fatal("reproposal changed origin author, reward, time or transactions")
	}
	if err := out.Proposals[0].Proposal.VerifyBlock(f.state.NetworkID(), h.set, *out.Proposals[0].Block, out.Proposals[0].ValidRound); err != nil {
		t.Fatal(err)
	}
}

func TestConsensusLockRejectsUnjustifiedNewBlock(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	keys := fixtureKeys(f)
	h, _ := f.state.PrepareHeight()
	block, _ := makeCandidate(t, f.state, Hash{}, keys)
	id, _ := block.Header.ID()
	p, _ := commitEvidence(t, f.state, block, h.set, keys)
	newAuthor, _ := h.set.Proposer(f.state.NetworkID(), 1, 2)
	var key *mldsa65.PrivateKey
	for validator, candidate := range keys {
		if validator != p.ProposerID && validator != newAuthor {
			key = candidate
			break
		}
	}
	e, _, _ := newTestEngine(t, f.state, key)
	start(t, e)
	deliverProposal(t, e, ProposalEnvelope{Proposal: p, Block: &block})
	for validator, candidate := range keys {
		if validator != e.id {
			deliverVote(t, e, externalVote(t, f.state, candidate, 0, Prevote, BlockTarget, id))
		}
	}
	for validator, candidate := range keys {
		if validator != e.id {
			deliverVote(t, e, externalVote(t, f.state, candidate, 2, Prevote, NilTarget, Hash{}))
		}
	}
	if e.Round() != 2 {
		t.Fatal("failed to jump with preserved lock")
	}
	changed := cloneBlock(block)
	changed.Header.OriginRound = 2
	changed.Header.TimeUnixMS = 2
	if err := changed.Sign(keys[newAuthor]); err != nil {
		t.Fatal(err)
	}
	newID, _ := changed.Header.ID()
	fresh := Proposal{NetworkID: f.state.NetworkID(), Height: 1, Round: 2, ValidRound: -1, BlockID: newID}
	if err := fresh.Sign(keys[newAuthor]); err != nil {
		t.Fatal(err)
	}
	// If this engine is the proposer, an external signature from its key must halt.
	if newAuthor == e.id {
		if _, err := e.ReceiveProposal(ProposalEnvelope{Proposal: fresh, Block: &changed}); err == nil {
			t.Fatal("accepted unrecorded local signature")
		}
		return
	}
	out := deliverProposal(t, e, ProposalEnvelope{Proposal: fresh, Block: &changed})
	if len(out.Votes) == 0 || out.Votes[0].Step != Prevote || out.Votes[0].Target != NilTarget {
		t.Fatal("voted for conflicting block without unlocking certificate")
	}
	if locked, round := e.Locked(); locked != id || round != 0 {
		t.Fatal("nil vote released the existing lock")
	}
}

func TestConsensusHigherCertificateAllowsNewLock(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	keys := fixtureKeys(f)
	h, _ := f.state.PrepareHeight()
	author0, _ := h.set.Proposer(f.state.NetworkID(), 1, 0)
	author1, _ := h.set.Proposer(f.state.NetworkID(), 1, 1)
	author2, _ := h.set.Proposer(f.state.NetworkID(), 1, 2)
	var key *mldsa65.PrivateKey
	for id, candidate := range keys {
		if id != author0 && id != author1 && id != author2 {
			key = candidate
			break
		}
	}
	e, _, _ := newTestEngine(t, f.state, key)
	start(t, e)
	block, _ := makeCandidate(t, f.state, Hash{}, keys)
	id, _ := block.Header.ID()
	p, _ := commitEvidence(t, f.state, block, h.set, keys)
	deliverProposal(t, e, ProposalEnvelope{Proposal: p, Block: &block})
	for validator, candidate := range keys {
		if validator != e.id {
			deliverVote(t, e, externalVote(t, f.state, candidate, 0, Prevote, BlockTarget, id))
		}
	}
	for validator, candidate := range keys {
		if validator != e.id {
			deliverVote(t, e, externalVote(t, f.state, candidate, 2, Prevote, NilTarget, Hash{}))
			if e.Round() == 2 {
				break
			}
		}
	}
	if e.Round() != 2 {
		t.Fatal("test did not reach later round")
	}
	changed := cloneBlock(block)
	changed.Header.OriginRound = 1
	changed.Header.TimeUnixMS = 2
	if err := changed.Sign(keys[author1]); err != nil {
		t.Fatal(err)
	}
	newID, _ := changed.Header.ID()
	var votes []Vote
	for validator, candidate := range keys {
		if validator != e.id {
			votes = append(votes, externalVote(t, f.state, candidate, 1, Prevote, BlockTarget, newID))
		}
	}
	cert, err := BuildCertificate(f.state.NetworkID(), h.set, votes)
	if err != nil {
		t.Fatal(err)
	}
	proposal := Proposal{NetworkID: f.state.NetworkID(), Height: 1, Round: 2, ValidRound: 1, BlockID: newID}
	if err := proposal.Sign(keys[author2]); err != nil {
		t.Fatal(err)
	}
	out := deliverProposal(t, e, ProposalEnvelope{Proposal: proposal, ValidRound: &cert, Block: &changed})
	if len(out.Votes) == 0 || out.Votes[0].Step != Prevote || out.Votes[0].Target != BlockTarget || out.Votes[0].BlockID != newID {
		t.Fatal("newer prevote certificate did not justify changing vote")
	}
	for validator, candidate := range keys {
		if validator != e.id {
			deliverVote(t, e, externalVote(t, f.state, candidate, 2, Prevote, BlockTarget, newID))
		}
	}
	// Other validators' earlier nil votes are retained as first-seen; a certificate
	// still authorizes the new block without counting any validator twice.
	votes = nil
	for validator, candidate := range keys {
		if validator != e.id {
			votes = append(votes, externalVote(t, f.state, candidate, 2, Prevote, BlockTarget, newID))
		}
	}
	cert, err = BuildCertificate(f.state.NetworkID(), h.set, votes)
	if err != nil {
		t.Fatal(err)
	}
	out, err = e.ReceiveCertificate(cert)
	requireOutput(t, out, err)
	if locked, round := e.Locked(); locked != newID || round != 2 {
		t.Fatal("new quorum did not replace the old lock")
	}
}

func TestConsensusSingleValidatorAdvanceAcrossStakeChange(t *testing.T) {
	f := fixture(t, 1000)
	e, _, _ := newTestEngine(t, f.state, f.validators[0])
	for height := int64(1); height <= 3; height++ {
		out := start(t, e)
		if !out.NeedProposal {
			t.Fatal("single validator not asked to propose")
		}
		var transactions [][]byte
		if height == 1 {
			transactions = [][]byte{stakeBytes(t, e.base, Unbond, f.wallets[0], f.validators[0], 900, 0)}
		}
		out, err := e.Propose(transactions, height)
		out = requireOutput(t, out, err)
		if out.Commit == nil {
			t.Fatal("single validator did not finish its quorum")
		}
		if len(out.Votes) != 2 || out.Votes[0].Step != Prevote || out.Votes[1].Step != Precommit {
			t.Fatal("single validator skipped vote stages")
		}
		id, _ := out.Commit.Block.Header.ID()
		if _, err := e.Advance(out.Commit.Execution.State, Hash{1}); err == nil {
			t.Fatal("advanced with wrong parent")
		}
		next, err := e.Advance(out.Commit.Execution.State, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Propose(nil, height); err == nil {
			t.Fatal("old engine remained usable after advancing")
		}
		e = next
		if height == 2 && (e.height.set.Weight() != 100 || e.height.Account(f.owners[0]).Balance != 10_900) {
			t.Fatal("next height did not activate unbond and payment")
		}
	}
}

func TestConsensusStopsWithoutQuorumAndResumes(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	keys := fixtureKeys(f)
	h, _ := f.state.PrepareHeight()
	author, _ := h.set.Proposer(f.state.NetworkID(), 1, 0)
	e, _, _ := newTestEngine(t, f.state, keys[author])
	start(t, e)
	out, err := e.Propose(nil, 1)
	out = requireOutput(t, out, err)
	id := out.Proposals[0].Proposal.BlockID
	var other []*mldsa65.PrivateKey
	for validator, key := range keys {
		if validator != author {
			other = append(other, key)
		}
	}
	out = deliverVote(t, e, externalVote(t, f.state, other[0], 0, Prevote, BlockTarget, id))
	if out.Commit != nil || e.Step() != StepPrevote || len(e.ownVotes) != 1 {
		t.Fatal("progressed with only half the voting weight")
	}
	out, err = e.Timeout(ConsensusTimeout{Height: 1, Round: 0, Step: StepPrevote})
	requireOutput(t, out, err)
	if e.Step() != StepPrevote {
		t.Fatal("an unarmed timeout bypassed quorum")
	}
	out = deliverVote(t, e, externalVote(t, f.state, other[1], 0, Prevote, BlockTarget, id))
	if e.Step() != StepPrecommit || out.Commit != nil {
		t.Fatal("prevote quorum did not lead to precommit")
	}
	out = deliverVote(t, e, externalVote(t, f.state, other[0], 0, Precommit, BlockTarget, id))
	if out.Commit != nil {
		t.Fatal("committed with half the precommit weight")
	}
	out = deliverVote(t, e, externalVote(t, f.state, other[1], 0, Precommit, BlockTarget, id))
	if out.Commit == nil {
		t.Fatal("did not resume after quorum returned")
	}
}

func TestConsensusDelayedCommitFromPreviousRound(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	keys := fixtureKeys(f)
	block, _ := makeCandidate(t, f.state, Hash{}, keys)
	id, _ := block.Header.ID()
	h, _ := f.state.PrepareHeight()
	p, c := commitEvidence(t, f.state, block, h.set, keys)
	e, _, _ := newTestEngine(t, f.state, nil)
	start(t, e)
	out, err := e.ReceiveCertificate(c)
	out = requireOutput(t, out, err)
	var timer ConsensusTimeout
	for _, item := range out.Timers {
		if item.Step == StepPrecommit {
			timer = item
		}
	}
	out, err = e.Timeout(timer)
	requireOutput(t, out, err)
	if e.Round() != 1 {
		t.Fatal("did not leave the incomplete old round")
	}
	out, err = e.ReceiveBlock(block)
	requireOutput(t, out, err)
	out = deliverProposal(t, e, ProposalEnvelope{Proposal: p})
	if out.Commit == nil || out.Commit.Certificate.Round != 0 {
		t.Fatal("did not accept delayed commit proof from an older round")
	}
	committed, _ := out.Commit.Block.Header.ID()
	if committed != id {
		t.Fatal("delayed commit changed block")
	}
}
