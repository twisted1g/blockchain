package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/crypto"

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

	publicKey, key := mldsa65.NewKeyFromSeed(new([mldsa65.SeedSize]byte))
	sender := ledger.AddressFromPublicKey([mldsa65.PublicKeySize]byte(publicKey.Bytes()))
	recipient := ledger.Address{1}
	proposer := [crypto.AddressSize]byte{1}
	payout := ledger.Address{2}
	genesis := fmt.Appendf(nil, `{
		"protocol_version":2,
		"accounts":[{"address":%q,"balance":100}],
		"rewards":{"reserve":3,"payouts":[{"validator":"%x","address":%q}]}
	}`, sender, proposer, payout)
	oldGenesis := bytes.Replace(genesis, []byte(`"protocol_version":2,`), nil, 1)
	if _, err := application.InitChain(ctx, &abci.RequestInitChain{
		ChainId: "test-chain", InitialHeight: 3, AppStateBytes: oldGenesis,
	}); err == nil {
		t.Fatal("accepted genesis without protocol_version")
	}
	initialized, err := application.InitChain(ctx, &abci.RequestInitChain{
		ChainId: "test-chain", InitialHeight: 3, AppStateBytes: genesis,
	})
	if err != nil {
		t.Fatal(err)
	}
	const genesisHash = "aad745f3717b44b8824aa8aac51e070f700338223dac16fd58fb8a5e9a286574"
	if got := fmt.Sprintf("%x", initialized.AppHash); got != genesisHash {
		t.Fatalf("genesis AppHash = %s, want %s", got, genesisHash)
	}
	firstBlock, err := application.FinalizeBlock(ctx, &abci.RequestFinalizeBlock{Height: 3})
	if err != nil || !bytes.Equal(firstBlock.AppHash, initialized.AppHash) {
		t.Fatalf("first empty block: %v, %v", firstBlock, err)
	}
	if _, err := application.Commit(ctx, &abci.RequestCommit{}); err != nil {
		t.Fatal(err)
	}
	checkBalance(t, application, payout, 3, ledger.Account{})
	checkReserve(t, application, 3)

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
	finalized, err := application.FinalizeBlock(ctx, &abci.RequestFinalizeBlock{
		Height: 4, ProposerAddress: proposer[:], Txs: [][]byte{data, data},
	})
	if err != nil {
		t.Fatal(err)
	}
	if finalized.TxResults[0].Code != uint32(ledger.CodeOK) || finalized.TxResults[1].Code != uint32(ledger.CodeInvalidNonce) {
		t.Fatalf("unexpected execution results: %v", finalized.TxResults)
	}
	success, rejected := finalized.TxResults[0].Events, finalized.TxResults[1].Events
	attributes := []abci.EventAttribute{
		{Key: "sender", Value: sender.String(), Index: true},
		{Key: "recipient", Value: recipient.String(), Index: true},
	}
	if len(success) != 1 || success[0].Type != "transfer" || !slices.Equal(success[0].Attributes, attributes) || len(rejected) != 0 {
		t.Fatalf("unexpected execution events: success %v, rejected %v", success, rejected)
	}
	const expectedHash = "61f721fa361a1612d5d7a807ef84f9e8a6893e8ade5a6e5ecaf35f21ddef3113"
	if got := fmt.Sprintf("%x", finalized.AppHash); got != expectedHash {
		t.Fatalf("AppHash after reward = %s, want %s", got, expectedHash)
	}
	// A local ABCI caller can modify its response before the block is committed.
	wantHash := bytes.Clone(finalized.AppHash)
	clear(finalized.AppHash)
	checkBalance(t, application, sender, 3, ledger.Account{Balance: 100})
	checkBalance(t, application, recipient, 3, ledger.Account{})
	checkBalance(t, application, payout, 3, ledger.Account{})
	checkReserve(t, application, 3)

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
	checkBalance(t, application, payout, 3, ledger.Account{})
	checkReserve(t, application, 3)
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
	checkBalance(t, reopened, payout, 4, ledger.Account{Balance: 1})
	checkReserve(t, reopened, 2)
	info, err := reopened.Info(ctx, &abci.RequestInfo{})
	if err != nil || info.AppVersion != 2 || info.LastBlockHeight != 4 || !bytes.Equal(info.LastBlockAppHash, wantHash) {
		t.Fatalf("Info after restart: %v, %v", info, err)
	}
	after, err := reopened.CheckTx(ctx, &abci.RequestCheckTx{Tx: data})
	if err != nil || after.Code != uint32(ledger.CodeInvalidNonce) {
		t.Fatalf("CheckTx after restart: %v, %v", after, err)
	}

	rejectedBlock, err := reopened.FinalizeBlock(ctx, &abci.RequestFinalizeBlock{
		Height: 5, ProposerAddress: proposer[:], Txs: [][]byte{data},
	})
	if err != nil || !bytes.Equal(rejectedBlock.AppHash, wantHash) {
		t.Fatalf("block with only a rejected transfer: %v, %v", rejectedBlock, err)
	}
	if _, err := reopened.Commit(ctx, &abci.RequestCommit{}); err != nil {
		t.Fatal(err)
	}
	checkReserve(t, reopened, 2)

	// Pay to a wallet receiving transfers in the same block, after both transfers.
	transfer.Recipient = payout
	transfer.Amount = 1
	txs := make([][]byte, 2)
	for i := range txs {
		transfer.Nonce = int64(i + 1)
		if err := transfer.Sign(key); err != nil {
			t.Fatal(err)
		}
		txs[i], err = transfer.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reopened.FinalizeBlock(ctx, &abci.RequestFinalizeBlock{
		Height: 6, ProposerAddress: proposer[:], Txs: txs,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Commit(ctx, &abci.RequestCommit{}); err != nil {
		t.Fatal(err)
	}
	checkBalance(t, reopened, sender, 6, ledger.Account{Balance: 88, Nonce: 3})
	checkBalance(t, reopened, payout, 6, ledger.Account{Balance: 4})
	checkReserve(t, reopened, 1)
}

func checkReserve(t *testing.T, application *Application, want int64) {
	t.Helper()
	var stored int64
	err := application.store.db.QueryRow("SELECT reserve FROM rewards WHERE id = 1").Scan(&stored)
	if err != nil || stored != want || application.committed.rewards.reserve != want {
		t.Fatalf("reserve: stored %d (%v), committed %d; want %d", stored, err, application.committed.rewards.reserve, want)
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
