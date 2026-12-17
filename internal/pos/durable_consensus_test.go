package pos

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/twisted1g/blockchain/internal/ledger"
)

type checkpointFailureJournal struct {
	ConsensusJournal
	fail bool
}

func (j *checkpointFailureJournal) Save(snapshot ConsensusSnapshot) error {
	if j.fail && snapshot.Height == 2 {
		return errors.New("injected next-height checkpoint failure")
	}
	return j.ConsensusJournal.Save(snapshot)
}

func TestDurableConsensusRetryAfterSQLRollback(t *testing.T) {
	f := fixture(t, 1000)
	store, _ := openTestChain(t, f)
	ctx := context.Background()
	journal, err := OpenConsensusJournal(filepath.Join(t.TempDir(), "votes.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	node, err := NewDurableConsensus(store, f.validators[0], journal, ConsensusTimeouts{})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := node.Start(ctx); err != nil || !out.NeedProposal {
		t.Fatal("durable node did not start", err)
	}
	if _, err := store.db.Exec("CREATE TRIGGER reject_snapshot BEFORE INSERT ON pos_accounts BEGIN SELECT RAISE(ABORT,'disk write failure'); END"); err != nil {
		t.Fatal(err)
	}
	data := transferBytes(t, f.state, f.wallets[0], ledger.Address{42}, 10, 0)
	out, err := node.Propose(ctx, [][]byte{data}, 1)
	if err == nil || out.Commit != nil || len(out.Votes) != 0 {
		t.Fatal("published messages or commit before application storage succeeded")
	}
	state, _, err := store.View()
	if err != nil || state.Height() != 0 {
		t.Fatal("published a rolled-back state", err)
	}
	saved, err := journal.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Step != StepCommit || saved.Height != 1 || len(saved.OwnVotes) != 2 {
		t.Fatal("failed SQL commit lost durable consensus decision")
	}
	proposal, err := ParseProposal(saved.OwnProposals[0])
	if err != nil {
		t.Fatal(err)
	}
	inspection, err := node.Inspect()
	if err != nil || inspection.Step != StepCommit || inspection.State.Height() != 0 ||
		inspection.Proposal == nil || *inspection.Proposal != proposal.BlockID ||
		inspection.PrevotePower != 1000 || inspection.PrecommitPower != 1000 || inspection.Quorum != 667 {
		t.Fatalf("incorrect diagnostics during durable commit: %+v, %v", inspection, err)
	}
	if _, err := store.db.Exec("DROP TRIGGER reject_snapshot"); err != nil {
		t.Fatal(err)
	}
	out, err = node.RetryCommit(ctx)
	if err != nil || out.Commit == nil || !out.NeedProposal {
		t.Fatal("retry did not commit and advance", err)
	}
	state, tip, err := store.View()
	if err != nil || state.Height() != 1 || tip != proposal.BlockID {
		t.Fatal("retry changed the saved proposal", err)
	}
	if node.engine.height.Height() != 2 {
		t.Fatal("engine did not advance after durable commit")
	}
	inspection, err = node.Inspect()
	if err != nil || inspection.Height != 2 || inspection.Proposal != nil ||
		inspection.PrevotePower != 0 || inspection.PrecommitPower != 0 {
		t.Fatalf("diagnostics leaked the previous round's proposal or votes: %+v, %v", inspection, err)
	}
	saved, err = journal.Load()
	if err != nil || saved.Height != 2 || len(saved.OwnVotes) != 0 {
		t.Fatal("journal did not checkpoint next height", err)
	}
}

func TestDurableConsensusRecoversBothCommitCrashWindows(t *testing.T) {
	for _, afterSQL := range []bool{false, true} {
		t.Run(map[bool]string{false: "before application commit", true: "after application commit"}[afterSQL], func(t *testing.T) {
			f := fixture(t, 1000)
			store, path := openTestChain(t, f)
			ctx := context.Background()
			journalPath := filepath.Join(t.TempDir(), "votes.sqlite")
			journal, err := OpenConsensusJournal(journalPath)
			if err != nil {
				t.Fatal(err)
			}
			wrapper := &checkpointFailureJournal{ConsensusJournal: journal}
			node, err := NewDurableConsensus(store, f.validators[0], wrapper, ConsensusTimeouts{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := node.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if afterSQL {
				wrapper.fail = true
			} else {
				if _, err := store.db.Exec("CREATE TRIGGER reject_block BEFORE INSERT ON pos_blocks BEGIN SELECT RAISE(ABORT,'write failure'); END"); err != nil {
					t.Fatal(err)
				}
			}
			out, err := node.Propose(ctx, nil, 1)
			if err == nil || out.Commit != nil {
				t.Fatal("injected crash window did not stop publication")
			}
			saved, err := journal.Load()
			if err != nil || saved.Step != StepCommit || saved.Height != 1 {
				t.Fatal("commit evidence not preserved", err)
			}
			proposal, err := ParseProposal(saved.OwnProposals[0])
			if err != nil {
				t.Fatal(err)
			}
			state, _, err := store.View()
			if err != nil {
				t.Fatal(err)
			}
			want := int64(0)
			if afterSQL {
				want = 1
			}
			if state.Height() != want {
				t.Fatal("unexpected application commit outcome")
			}
			if !afterSQL {
				if _, err := store.db.Exec("DROP TRIGGER reject_block"); err != nil {
					t.Fatal(err)
				}
			}
			journal.Close()
			store.Close()
			reopened, err := OpenChainStore(path, f.genesis)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			recoveredJournal, err := OpenConsensusJournal(journalPath)
			if err != nil {
				t.Fatal(err)
			}
			defer recoveredJournal.Close()
			recovered, err := NewDurableConsensus(reopened, f.validators[0], recoveredJournal, ConsensusTimeouts{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := recovered.Start(ctx); err != nil {
				t.Fatal(err)
			}
			state, tip, err := reopened.View()
			if err != nil || state.Height() != 1 || tip != proposal.BlockID || recovered.engine.height.Height() != 2 {
				t.Fatal("restart did not reconcile application and journal", err)
			}
			checkpoint, err := recoveredJournal.Load()
			if err != nil || checkpoint.Height != 2 || checkpoint.Step != StepPropose {
				t.Fatal("restart did not checkpoint next height", err)
			}
		})
	}
}

func TestCatchupReplayAcrossValidatorSetChanges(t *testing.T) {
	f := fixture(t, 1000, 1000)
	newKey := seededKey(90)
	f.validators = append(f.validators, newKey)
	source, sourcePath := openTestChain(t, f)
	target, targetPath := openTestChain(t, f)
	ctx := context.Background()
	state, parent, _ := source.View()
	bond := stakeBytes(t, state, Bond, f.wallets[0], newKey, 3000, 0)
	for height := int64(1); height <= 5; height++ {
		var transactions [][]byte
		if height == 1 {
			transactions = [][]byte{bond}
		}
		if height == 3 {
			transactions = [][]byte{stakeBytes(t, state, Unbond, f.wallets[0], newKey, 3000, 1)}
		}
		receipt := saveCandidate(t, source, committedCandidate(t, f, state, parent, transactions...))
		state = receipt.State
		parent = receipt.TipID
	}
	journal, err := OpenConsensusJournal(filepath.Join(t.TempDir(), "target-votes.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	node, err := NewDurableConsensus(target, nil, journal, ConsensusTimeouts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := node.Start(ctx); err != nil {
		t.Fatal(err)
	}
	blocks, err := source.Blocks(ctx, 1, MaxSyncBatch)
	if err != nil || len(blocks) != 5 {
		t.Fatal("source did not export complete history", err)
	}
	if _, err := node.Import(ctx, blocks[1]); err == nil {
		t.Fatal("catch-up accepted a height gap")
	}
	for i, block := range blocks {
		if i == 2 {
			current, _, _ := target.View()
			oldSet, err := current.activeSet()
			if err != nil {
				t.Fatal(err)
			}
			id, _ := block.Block.Header.ID()
			var votes []Vote
			keys := fixtureKeys(f)
			for _, v := range oldSet.Validators() {
				votes = append(votes, externalVote(t, current, keys[v.ID()], 0, Precommit, BlockTarget, id))
			}
			oldCert, err := BuildCertificate(current.NetworkID(), oldSet, votes)
			if err != nil {
				t.Fatal(err)
			}
			bad := block
			bad.Certificate = oldCert
			if _, err := node.Import(ctx, bad); err == nil {
				t.Fatal("catch-up accepted old weights after activation")
			}
			unchanged, _, _ := target.View()
			if unchanged.Height() != 2 {
				t.Fatal("invalid certificate changed catch-up height")
			}
		}
		if _, err := node.Import(ctx, block); err != nil {
			t.Fatalf("import block %d: %v", i+1, err)
		}
	}
	caught, tip, err := target.View()
	if err != nil || caught.Hash() != state.Hash() || tip != parent {
		t.Fatal("caught-up state differs from source", err)
	}
	if caught.Registry()[IDFromPublicKey(publicKey(newKey))].ActiveStake != 0 || caught.Account(f.owners[0]).Balance != 10_000 {
		t.Fatal("catch-up lost full exit or payout")
	}
	if _, err := node.Import(ctx, blocks[0]); err != nil {
		t.Fatal("overlapping catch-up batch was not idempotent", err)
	}
	source.Close()
	target.Close()
	for _, path := range []string{sourcePath, targetPath} {
		reopened, err := OpenChainStore(path, f.genesis)
		if err != nil {
			t.Fatal(err)
		}
		snapshot, _, err := reopened.View()
		if err != nil || snapshot.Hash() != state.Hash() {
			t.Fatal("replay after catch-up differs", err)
		}
		reopened.Close()
	}
}

func TestCatchupAcceptsCertifiedDistantRound(t *testing.T) {
	f := fixture(t, 1000, 1000)
	store, _ := openTestChain(t, f)
	ctx := context.Background()
	keys := fixtureKeys(f)
	block, _ := makeCandidate(t, f.state, Hash{}, keys)
	h, _ := f.state.PrepareHeight()
	round := uint32(1000)
	author, _ := h.set.Proposer(f.state.NetworkID(), 1, round)
	block.Header.OriginRound = round
	if err := block.Sign(keys[author]); err != nil {
		t.Fatal(err)
	}
	id, _ := block.Header.ID()
	p := Proposal{NetworkID: f.state.NetworkID(), Height: 1, Round: round, ValidRound: -1, BlockID: id}
	if err := p.Sign(keys[author]); err != nil {
		t.Fatal(err)
	}
	var votes []Vote
	for _, key := range f.validators {
		votes = append(votes, externalVote(t, f.state, key, round, Precommit, BlockTarget, id))
	}
	cert, err := BuildCertificate(f.state.NetworkID(), h.set, votes)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := OpenConsensusJournal(filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	node, err := NewDurableConsensus(store, nil, journal, ConsensusTimeouts{})
	if err != nil {
		t.Fatal(err)
	}
	node.Start(ctx)
	if _, err := node.ReceiveVote(ctx, votes[0]); err == nil {
		t.Fatal("unbounded future gossip bypassed its window")
	}
	out, err := node.Import(ctx, CommittedBlock{Block: block, Proposal: p, Certificate: cert})
	if err != nil || out.Commit == nil {
		t.Fatal("complete distant-round evidence was not accepted", err)
	}
	state, _, err := store.View()
	if err != nil || state.Height() != 1 {
		t.Fatal("certified import was not persisted", err)
	}
}

func TestDurableCatchupRestoresAlreadyKnownAlternative(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	store, path := openTestChain(t, f)
	ctx := context.Background()
	keys := fixtureKeys(f)
	journalPath := filepath.Join(t.TempDir(), "votes.sqlite")
	journal, err := OpenConsensusJournal(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	node, err := NewDurableConsensus(store, nil, journal, ConsensusTimeouts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := node.Start(ctx); err != nil {
		t.Fatal(err)
	}
	first := committedCandidate(t, f, f.state, Hash{})
	second := first
	second.Block = cloneBlock(first.Block)
	second.Block.Header.TimeUnixMS = 2
	if err := second.Block.Sign(keys[second.Block.Header.AuthorID]); err != nil {
		t.Fatal(err)
	}
	h, _ := f.state.PrepareHeight()
	second.Proposal, second.Certificate = commitEvidence(t, f.state, second.Block, h.set, keys)
	for _, record := range []CommittedBlock{first, second} {
		if _, err := node.ReceiveProposal(ctx, ProposalEnvelope{Proposal: record.Proposal, Block: &record.Block}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.Exec("CREATE TRIGGER reject_import BEFORE INSERT ON pos_blocks BEGIN SELECT RAISE(ABORT,'write failure'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := node.Import(ctx, second); err == nil {
		t.Fatal("injected import failure did not occur")
	}
	if _, err := store.db.Exec("DROP TRIGGER reject_import"); err != nil {
		t.Fatal(err)
	}
	journal.Close()
	store.Close()
	reopened, err := OpenChainStore(path, f.genesis)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	restoredJournal, err := OpenConsensusJournal(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredJournal.Close()
	restored, err := NewDurableConsensus(reopened, nil, restoredJournal, ConsensusTimeouts{})
	if err != nil {
		t.Fatal("alternative proposal was duplicated in WAL", err)
	}
	out, err := restored.Start(ctx)
	if err != nil || out.Commit == nil {
		t.Fatal("did not replay alternate commit", err)
	}
	id, _ := second.Block.Header.ID()
	_, tip, err := reopened.View()
	if err != nil || tip != id {
		t.Fatal("recovery chose another proposal", err)
	}
}
