package pos

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/twisted1g/blockchain/internal/ledger"
)

func openTestChain(t *testing.T, f stateFixture) (*ChainStore, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "chain.sqlite")
	s, err := OpenChainStore(path, f.genesis)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func committedCandidate(t *testing.T, f stateFixture, s *State, parent Hash, transactions ...[]byte) CommittedBlock {
	t.Helper()
	keys := fixtureKeys(f)
	b, _ := makeCandidate(t, s, parent, keys, transactions...)
	h, err := s.PrepareHeight()
	if err != nil {
		t.Fatal(err)
	}
	p, c := commitEvidence(t, s, b, h.set, keys)
	return CommittedBlock{Block: b, Proposal: p, Certificate: c}
}

func saveCandidate(t *testing.T, s *ChainStore, record CommittedBlock) CommitReceipt {
	t.Helper()
	receipt, err := s.Commit(context.Background(), record)
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func TestChainStoreAtomicStateResultsAndProofs(t *testing.T) {
	f := fixture(t, 1000, 1000)
	store, path := openTestChain(t, f)
	ctx := context.Background()
	transfer := transferBytes(t, f.state, f.wallets[0], f.owners[1], 25, 0)
	bond := stakeBytes(t, f.state, Bond, f.wallets[0], seededKey(90), 100, 1)
	record := committedCandidate(t, f, f.state, Hash{}, transfer, bond, []byte{0xff}, transfer)
	// Results received from a peer must never override local execution.
	record.Results = []TransactionResult{{Code: 999}}
	receipt := saveCandidate(t, store, record)
	if receipt.State.Hash() != record.Block.Header.AppHash || receipt.State.Account(f.owners[0]).Nonce != 2 {
		t.Fatal("wrong published snapshot")
	}
	saved, err := store.Block(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for i, code := range []ResultCode{0, 0, ResultCode(ledger.CodeInvalidFormat), ResultCode(ledger.CodeInvalidNonce)} {
		requireCode(t, saved.Results[i], code)
	}
	found, err := store.FindTransaction(ctx, TransactionHash(transfer))
	if err != nil || found.Index != 0 || found.Result.Code != 0 {
		t.Fatal("hash lookup did not prefer successful occurrence", err)
	}
	failed, err := store.TransactionAt(ctx, 1, 3)
	if err != nil || failed.Result.Code != ResultCode(ledger.CodeInvalidNonce) {
		t.Fatal("duplicate occurrence lost", err)
	}
	proof, err := store.Proof(ctx, 1, 2)
	if err != nil || !proof.Verify(saved.Block.Header.TxRoot, 4, []byte{0xff}) {
		t.Fatal("proof for failed execution is invalid", err)
	}
	changed := proof
	changed.Index = 1
	if changed.Verify(saved.Block.Header.TxRoot, 4, []byte{0xff}) {
		t.Fatal("accepted changed proof index")
	}
	page, err := store.History(ctx, f.owners[0], 100, 0, nil)
	if err != nil || len(page.Items) != 1 || page.Items[0].Index != 0 || page.SnapshotHeight != 1 {
		t.Fatal("history included staking, replay or reward", err)
	}
	copy := receipt.State.Accounts()
	copy[f.owners[0]] = ledger.Account{}
	saved.Block.Transactions[0][0] ^= 1
	again, err := store.Block(ctx, 1)
	if err != nil || again.Block.Transactions[0][0] != 2 {
		t.Fatal("returned block aliases stored data", err)
	}
	if _, err := store.Block(ctx, 2); !errors.Is(err, ErrNotFound) {
		t.Fatal("future block was visible")
	}
	if _, err := store.Proof(ctx, 1, 4); !errors.Is(err, ErrNotFound) {
		t.Fatal("proof exists outside block")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenChainStore(path, f.genesis)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	state, tip, err := reopened.View()
	if err != nil || state.Hash() != receipt.State.Hash() || tip != receipt.TipID {
		t.Fatal("restart did not replay state", err)
	}
	page, err = reopened.History(ctx, f.owners[0], 100, 0, nil)
	if err != nil || len(page.Items) != 1 {
		t.Fatal("restart lost address index", err)
	}
}

func TestChainStoreHistorySnapshotAndTransactionOrder(t *testing.T) {
	f := fixture(t, 1000, 1000)
	store, _ := openTestChain(t, f)
	ctx := context.Background()
	s, parent, _ := store.View()
	a := transferBytes(t, s, f.wallets[0], f.owners[1], 2, 0)
	b := transferBytes(t, s, f.wallets[1], f.owners[0], 1, 0)
	r := saveCandidate(t, store, committedCandidate(t, f, s, parent, a, b))
	c := transferBytes(t, r.State, f.wallets[0], f.owners[1], 3, 1)
	r = saveCandidate(t, store, committedCandidate(t, f, r.State, r.TipID, c))
	first, err := store.History(ctx, f.owners[0], 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.SnapshotHeight != 2 || len(first.Items) != 1 || first.Items[0].Height != 2 || first.Next == nil {
		t.Fatal("bad first history page")
	}
	d := transferBytes(t, r.State, f.wallets[1], f.owners[0], 1, 1)
	saveCandidate(t, store, committedCandidate(t, f, r.State, r.TipID, d))
	second, err := store.History(ctx, f.owners[0], 1, first.SnapshotHeight, first.Next)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Items) != 1 || second.Items[0].Height != 1 || second.Items[0].Index != 1 || second.Next == nil {
		t.Fatal("new blocks changed old history snapshot")
	}
	third, err := store.History(ctx, f.owners[0], 1, first.SnapshotHeight, second.Next)
	if err != nil {
		t.Fatal(err)
	}
	if len(third.Items) != 1 || third.Items[0].Index != 0 || third.Next != nil {
		t.Fatal("history pagination skipped or duplicated an occurrence")
	}
	latest, err := store.History(ctx, f.owners[0], 100, 0, nil)
	if err != nil || len(latest.Items) != 4 || latest.Items[0].Height != 3 {
		t.Fatal("latest history did not include new transfer", err)
	}
	if _, err := store.History(ctx, f.owners[0], 101, 0, nil); err == nil {
		t.Fatal("accepted excessive page size")
	}
	if _, err := store.History(ctx, f.owners[0], 1, 1, &TransactionPosition{Height: 2}); err == nil {
		t.Fatal("accepted cursor outside snapshot")
	}
}

func TestChainStoreRollsBackAllWrites(t *testing.T) {
	for _, table := range []string{"pos_transactions", "pos_accounts"} {
		t.Run(table, func(t *testing.T) {
			f := fixture(t, 1000, 1000)
			store, path := openTestChain(t, f)
			tx := transferBytes(t, f.state, f.wallets[0], f.owners[1], 10, 0)
			record := committedCandidate(t, f, f.state, Hash{}, tx)
			if _, err := store.db.Exec("CREATE TRIGGER reject_write BEFORE INSERT ON " + table + " BEGIN SELECT RAISE(ABORT,'injected write failure'); END"); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Commit(context.Background(), record); err == nil {
				t.Fatal("injected write failure did not fail commit")
			}
			state, tip, err := store.View()
			if err != nil || state.Height() != 0 || tip != (Hash{}) || state.Hash() != f.state.Hash() {
				t.Fatal("failed commit published state", err)
			}
			for _, table := range []string{"pos_blocks", "pos_transactions"} {
				var count int
				if err := store.db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
					t.Fatal("part of failed block remained durable", err)
				}
			}
			reopened, err := OpenChainStore(path, f.genesis)
			if err != nil {
				t.Fatal("rollback left an inconsistent database", err)
			}
			reopened.Close()
			if _, err := store.db.Exec("DROP TRIGGER reject_write"); err != nil {
				t.Fatal(err)
			}
			saveCandidate(t, store, record)
		})
	}
}

func TestChainStoreCommitErrorRequiresReopen(t *testing.T) {
	f := fixture(t, 1000)
	store, path := openTestChain(t, f)
	if _, err := store.db.Exec(`CREATE TABLE commit_parent(id INTEGER PRIMARY KEY);
	 CREATE TABLE commit_child(id INTEGER REFERENCES commit_parent(id) DEFERRABLE INITIALLY DEFERRED);
	 CREATE TRIGGER reject_commit AFTER INSERT ON pos_blocks BEGIN INSERT INTO commit_child VALUES(1); END;`); err != nil {
		t.Fatal(err)
	}
	record := committedCandidate(t, f, f.state, Hash{})
	if _, err := store.Commit(context.Background(), record); err == nil {
		t.Fatal("deferred constraint did not fail SQL commit")
	}
	if _, _, err := store.View(); err == nil {
		t.Fatal("served a potentially stale snapshot after commit error")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenChainStore(path, f.genesis)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	state, _, err := reopened.View()
	if err != nil || state.Height() != 0 {
		t.Fatal("failed SQL commit was not rolled back", err)
	}
}

func TestChainStoreRejectsForksStaleWritersAndWrongGenesis(t *testing.T) {
	f := fixture(t, 1000, 1000)
	store, path := openTestChain(t, f)
	stale, err := OpenChainStore(path, f.genesis)
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Close()
	record := committedCandidate(t, f, f.state, Hash{})
	saveCandidate(t, store, record)
	if _, err := stale.Commit(context.Background(), record); err == nil {
		t.Fatal("stale writer advanced from old head")
	}
	again, err := store.Commit(context.Background(), record)
	if err != nil || !again.AlreadyCommitted {
		t.Fatal("repeated committed block was not idempotent", err)
	}
	changed := record
	changed.Block = cloneBlock(record.Block)
	changed.Block.Header.TimeUnixMS++
	if err := changed.Block.Sign(fixtureKeys(f)[changed.Block.Header.AuthorID]); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(context.Background(), changed); !errors.Is(err, ErrConflictingBlock) {
		t.Fatal("accepted conflicting block at known height", err)
	}
	wrong := f.genesis
	wrong.ChainID = "another-chain"
	if other, err := OpenChainStore(path, wrong); err == nil {
		other.Close()
		t.Fatal("opened chain with another trusted genesis")
	}
}

func TestChainStoreDetectsHistoryStateAndIndexCorruption(t *testing.T) {
	for _, mutation := range []string{
		"UPDATE pos_accounts SET balance=balance+1",
		"UPDATE pos_transactions SET code=6,sender=NULL,recipient=NULL",
		"DELETE FROM pos_transactions; DELETE FROM pos_blocks",
		"INSERT INTO pos_transactions SELECT 999,tx_index,hash,bytes,code,sender,recipient,validator_id FROM pos_transactions",
	} {
		t.Run(mutation, func(t *testing.T) {
			f := fixture(t, 1000, 1000)
			store, path := openTestChain(t, f)
			data := transferBytes(t, f.state, f.wallets[0], f.owners[1], 1, 0)
			saveCandidate(t, store, committedCandidate(t, f, f.state, Hash{}, data))
			store.Close()
			db, err := sql.Open("sqlite", journalDSN(path))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(mutation); err != nil {
				db.Close()
				t.Fatal(err)
			}
			db.Close()
			if reopened, err := OpenChainStore(path, f.genesis); err == nil {
				reopened.Close()
				t.Fatal("opened corrupted chain")
			}
		})
	}
}

func TestChainStoreRechecksStoredCertificateSignatures(t *testing.T) {
	f := fixture(t, 1000, 1000)
	store, path := openTestChain(t, f)
	saveCandidate(t, store, committedCandidate(t, f, f.state, Hash{}))
	store.Close()
	db, err := sql.Open("sqlite", journalDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	var certificate []byte
	if err := db.QueryRow("SELECT commit_certificate FROM pos_blocks WHERE height=1").Scan(&certificate); err != nil {
		t.Fatal(err)
	}
	certificate[len(certificate)-1] ^= 1
	if _, err := db.Exec("UPDATE pos_blocks SET commit_certificate=? WHERE height=1", certificate); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if reopened, err := OpenChainStore(path, f.genesis); err == nil {
		reopened.Close()
		t.Fatal("trusted stored certificate without checking its signature")
	}
}
