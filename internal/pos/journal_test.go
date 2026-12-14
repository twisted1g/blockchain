package pos

import (
	"path/filepath"
	"testing"
)

func TestConsensusJournalExclusiveOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.sqlite")
	first, err := OpenConsensusJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if second, err := OpenConsensusJournal(path); err == nil {
		second.Close()
		t.Fatal("two processes could own the same signing journal")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenConsensusJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
}

func TestConsensusJournalRejectsHistoryLossAndIdentityChange(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	keys := fixtureKeys(f)
	block, _ := makeCandidate(t, f.state, Hash{}, keys)
	h, _ := f.state.PrepareHeight()
	p, _ := commitEvidence(t, f.state, block, h.set, keys)
	key := keys[p.ProposerID]
	e, j, _ := newTestEngine(t, f.state, key)
	start(t, e)
	out, err := e.Propose(nil, 1)
	requireOutput(t, out, err)
	saved, err := j.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.OwnVotes) != 1 || len(saved.OwnProposals) != 1 {
		t.Fatal("journal did not save local signing history")
	}
	for name, mutate := range map[string]func(*ConsensusSnapshot){
		"lost vote":      func(s *ConsensusSnapshot) { s.OwnVotes = nil },
		"lost proposal":  func(s *ConsensusSnapshot) { s.OwnProposals = nil },
		"duplicate slot": func(s *ConsensusSnapshot) { s.OwnVotes = append(s.OwnVotes, s.OwnVotes[0]) },
		"network":        func(s *ConsensusSnapshot) { s.NetworkID[0] ^= 1 },
		"key":            func(s *ConsensusSnapshot) { s.ValidatorID[0] ^= 1 },
		"height":         func(s *ConsensusSnapshot) { s.Height++ },
		"phase":          func(s *ConsensusSnapshot) { s.Step = StepPropose },
	} {
		t.Run(name, func(t *testing.T) {
			copy, err := copySnapshot(*saved)
			if err != nil {
				t.Fatal(err)
			}
			mutate(&copy)
			if err := j.Save(copy); err == nil {
				t.Fatal("accepted unsafe journal transition")
			}
		})
	}
	copy, _ := j.Load()
	copy.OwnVotes[0][0] ^= 1
	actual, _ := j.Load()
	if actual.OwnVotes[0][0] != saved.OwnVotes[0][0] {
		t.Fatal("Load leaked mutable journal bytes")
	}
	for _, other := range f.validators {
		if other != key {
			if _, err := NewConsensusEngine(f.state, Hash{}, other, j, ConsensusTimeouts{}); err == nil {
				t.Fatal("opened journal with another validator key")
			}
			break
		}
	}
}

func TestConsensusJournalDetectsCorruption(t *testing.T) {
	f := fixture(t, 1000)
	_, j, path := newTestEngine(t, f.state, f.validators[0])
	if _, err := j.db.Exec("UPDATE consensus_journal SET payload=x'00' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := OpenConsensusJournal(path); err == nil {
		reopened.Close()
		t.Fatal("opened corrupted journal")
	}
}

func TestConsensusRecoveryRejectsMissingLockProof(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	keys := fixtureKeys(f)
	block, _ := makeCandidate(t, f.state, Hash{}, keys)
	id, _ := block.Header.ID()
	h, _ := f.state.PrepareHeight()
	p, _ := commitEvidence(t, f.state, block, h.set, keys)
	e, j, _ := newTestEngine(t, f.state, nil)
	start(t, e)
	deliverProposal(t, e, ProposalEnvelope{Proposal: p, Block: &block})
	for _, key := range f.validators[:3] {
		deliverVote(t, e, externalVote(t, f.state, key, 0, Prevote, BlockTarget, id))
	}
	if _, round := e.Locked(); round != 0 {
		t.Fatal("test did not establish a lock")
	}
	saved, _ := j.Load()
	saved.Votes = nil
	saved.Certificates = nil
	if err := j.Save(*saved); err != nil {
		t.Fatal(err)
	}
	if _, err := NewConsensusEngine(f.state, Hash{}, nil, j, ConsensusTimeouts{}); err == nil {
		t.Fatal("restored a lock without its quorum proof")
	}
}
