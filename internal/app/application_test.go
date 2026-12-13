package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"

	"github.com/twisted1g/blockchain/internal/api"
	"github.com/twisted1g/blockchain/internal/ledger"
)

func TestCommitPersistsOnlyFinalizedChanges(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "application.sqlite")
	application, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()

	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	sender := ledger.AddressFromPublicKey([ed25519.PublicKeySize]byte(key.Public().(ed25519.PublicKey)))
	recipient := ledger.Address{1}
	genesis := fmt.Appendf(nil, `{"accounts":[{"address":%q,"balance":100}]}`, sender.String())
	if _, err := application.InitChain(ctx, &abci.RequestInitChain{
		ChainId: "test-chain", InitialHeight: 3, AppStateBytes: genesis,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := application.FinalizeBlock(ctx, &abci.RequestFinalizeBlock{Height: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := application.Commit(ctx, &abci.RequestCommit{}); err != nil {
		t.Fatal(err)
	}

	transfer := ledger.Transaction{
		Version: ledger.TransactionVersion, ChainID: "test-chain", Recipient: recipient, Amount: 10,
	}
	if err := transfer.Sign(key); err != nil {
		t.Fatal(err)
	}
	data, err := transfer.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	before, err := application.CheckTx(ctx, &abci.RequestCheckTx{Tx: data})
	if err != nil || before.Code != uint32(ledger.CodeOK) {
		t.Fatalf("CheckTx before commit: %v, %v", before, err)
	}
	finalized, err := application.FinalizeBlock(ctx, &abci.RequestFinalizeBlock{Height: 4, Txs: [][]byte{data, data}})
	if err != nil {
		t.Fatal(err)
	}
	if finalized.TxResults[0].Code != uint32(ledger.CodeOK) || finalized.TxResults[1].Code != uint32(ledger.CodeInvalidNonce) {
		t.Fatalf("unexpected execution results: %v", finalized.TxResults)
	}
	// A local ABCI caller can modify its response before the block is committed.
	wantHash := bytes.Clone(finalized.AppHash)
	clear(finalized.AppHash)
	checkBalance(t, application, sender, 3, ledger.Account{Balance: 100})
	checkBalance(t, application, recipient, 3, ledger.Account{})

	// Fail an account write after the height and hash have already been written in the SQL transaction.
	if _, err := application.store.db.Exec(`
		CREATE TRIGGER fail_account_write BEFORE INSERT ON accounts
		BEGIN SELECT RAISE(ABORT, 'test error'); END
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := application.Commit(ctx, &abci.RequestCommit{}); err == nil {
		t.Fatal("Commit succeeded despite the failed account write")
	}
	checkBalance(t, application, sender, 3, ledger.Account{Balance: 100})
	var height int64
	if err := application.store.db.QueryRow("SELECT height FROM committed_block WHERE id = 1").Scan(&height); err != nil || height != 3 {
		t.Fatalf("height after rollback = %d, %v; want 3", height, err)
	}
	if _, err := application.store.db.Exec("DROP TRIGGER fail_account_write"); err != nil {
		t.Fatal(err)
	}
	if _, err := application.Commit(ctx, &abci.RequestCommit{}); err != nil {
		t.Fatal(err)
	}
	if err := application.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	checkBalance(t, reopened, sender, 4, ledger.Account{Balance: 90, Nonce: 1})
	checkBalance(t, reopened, recipient, 4, ledger.Account{Balance: 10})
	info, err := reopened.Info(ctx, &abci.RequestInfo{})
	if err != nil || info.LastBlockHeight != 4 || !bytes.Equal(info.LastBlockAppHash, wantHash) {
		t.Fatalf("Info after restart: %v, %v", info, err)
	}
	after, err := reopened.CheckTx(ctx, &abci.RequestCheckTx{Tx: data})
	if err != nil || after.Code != uint32(ledger.CodeInvalidNonce) {
		t.Fatalf("CheckTx after restart: %v, %v", after, err)
	}
}

func checkBalance(t *testing.T, application *Application, address ledger.Address, height int64, want ledger.Account) {
	t.Helper()
	response, err := application.Query(context.Background(), &abci.RequestQuery{Path: api.BalancePath, Data: address[:]})
	if err != nil || response.Code != 0 || response.Height != height {
		t.Fatalf("balance of %s: %v, %v; want height %d", address, response, err, height)
	}
	var account ledger.Account
	if err := json.Unmarshal(response.Value, &account); err != nil || account != want {
		t.Fatalf("balance of %s = %+v, %v; want %+v", address, account, err, want)
	}
}
