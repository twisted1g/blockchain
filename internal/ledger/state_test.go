package ledger

import (
	"maps"
	"math"
	"slices"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

const testChain = "local-1"

func TestExecuteBlockTransferAndReplay(t *testing.T) {
	_, key := readTransactionVector(t).keyPair(t)
	sender := addressForKey(key)
	recipient := Address(decodeHex(t, "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"))
	snapshot := State{sender: {Balance: 100}}
	transfer := signedTransfer(t, key, testChain, recipient, 10, 0)
	transactions := [][]byte{transfer, transfer}

	result := ExecuteBlock(testChain, snapshot, transactions)
	wantTransfers := []TransferResult{
		{Code: CodeOK, Sender: sender, Recipient: recipient},
		{Code: CodeInvalidNonce},
	}
	if !slices.Equal(result.Transfers, wantTransfers) {
		t.Fatalf("transfer results = %v, want %v", result.Transfers, wantTransfers)
	}
	confirmed := State{sender: {Balance: 90, Nonce: 1}, recipient: {Balance: 10}}
	if !maps.Equal(result.Changes, confirmed) {
		t.Fatalf("changes = %v, want %v", result.Changes, confirmed)
	}
	if !maps.Equal(snapshot, State{sender: {Balance: 100}}) {
		t.Fatalf("input snapshot changed: %v", snapshot)
	}
	wantHash := [32]byte(decodeHex(t, "f4f151789b30f24deba333d968f7a50c99aebdacac5b86bf990839fa1ae66b65"))
	if hash := snapshot.HashWithChanges(result.Changes); hash != wantHash || confirmed.Hash() != wantHash {
		t.Fatalf("block hash = %x, confirmed state hash = %x, want %x", hash, confirmed.Hash(), wantHash)
	}
	repeated := ExecuteBlock(testChain, snapshot, transactions)
	if !slices.Equal(repeated.Transfers, result.Transfers) || !maps.Equal(repeated.Changes, result.Changes) {
		t.Fatalf("repeated execution = %+v, want %+v", repeated, result)
	}
	if replay := ExecuteBlock(testChain, confirmed, [][]byte{transfer}); replay.Transfers[0].Code != CodeInvalidNonce || len(replay.Changes) != 0 || confirmed.HashWithChanges(replay.Changes) != wantHash {
		t.Fatalf("replay against confirmed state = %+v", replay)
	}
}

func TestExecuteBlockUsesPriorTransfers(t *testing.T) {
	_, firstKey := readTransactionVector(t).keyPair(t)
	_, secondKey := mldsa65.NewKeyFromSeed(new([mldsa65.SeedSize]byte))
	first, second, third := addressForKey(firstKey), addressForKey(secondKey), Address{3}
	transactions := [][]byte{
		signedTransfer(t, secondKey, testChain, third, 4, 0),
		signedTransfer(t, firstKey, testChain, second, 10, 0),
		signedTransfer(t, secondKey, testChain, third, 4, 0),
		signedTransfer(t, firstKey, testChain, third, 1, 1),
	}
	untouched := Address{7}
	initial := State{first: {Balance: 100}, untouched: {Balance: 20}}
	result := ExecuteBlock(testChain, initial, transactions)
	want := State{first: {Balance: 89, Nonce: 2}, second: {Balance: 6, Nonce: 1}, third: {Balance: 5}}
	wantTransfers := []TransferResult{
		{Code: CodeInsufficientFunds},
		{Code: CodeOK, Sender: first, Recipient: second},
		{Code: CodeOK, Sender: second, Recipient: third},
		{Code: CodeOK, Sender: first, Recipient: third},
	}
	if !maps.Equal(result.Changes, want) || !slices.Equal(result.Transfers, wantTransfers) {
		t.Fatalf("execution = %+v, want changes %v and transfers %v", result, want, wantTransfers)
	}
	want[untouched] = initial[untouched]
	if hash := initial.HashWithChanges(result.Changes); hash != want.Hash() {
		t.Fatalf("app hash = %x, want %x", hash, want.Hash())
	}
}

func TestExecuteBlockRejectedTransfers(t *testing.T) {
	_, key := readTransactionVector(t).keyPair(t)
	sender, recipient := addressForKey(key), Address{1}
	initial := State{sender: {Balance: 100}}
	valid := signedTransfer(t, key, testChain, recipient, 10, 0)
	badSignature := slices.Clone(valid)
	badSignature[len(badSignature)-1] ^= 1
	alteredAmount := slices.Clone(valid)
	lastAmountByte := len(alteredAmount) - mldsa65.SignatureSize - 8 - 1
	alteredAmount[lastAmountByte] ^= 1
	for _, test := range []struct {
		name  string
		state State
		data  []byte
		code  Code
	}{
		{"malformed", initial, valid[:len(valid)-1], CodeInvalidFormat},
		{"old version", initial, append([]byte{1}, valid[1:]...), CodeInvalidFormat},
		{"wrong chain", initial, signedTransfer(t, key, "other", recipient, 10, 0), CodeWrongChain},
		{"bad signature", initial, badSignature, CodeInvalidSignature},
		{"altered amount", initial, alteredAmount, CodeInvalidSignature},
		{"zero amount", initial, signedTransfer(t, key, testChain, recipient, 0, 0), CodeInvalidAmount},
		{"negative amount", initial, signedTransfer(t, key, testChain, recipient, -1, 0), CodeInvalidAmount},
		{"self transfer", initial, signedTransfer(t, key, testChain, sender, 10, 0), CodeSelfTransfer},
		{"future nonce", initial, signedTransfer(t, key, testChain, recipient, 10, 1), CodeInvalidNonce},
		{"negative nonce", initial, signedTransfer(t, key, testChain, recipient, 10, -1), CodeInvalidNonce},
		{"insufficient funds", initial, signedTransfer(t, key, testChain, recipient, 101, 0), CodeInsufficientFunds},
		{"unknown sender", nil, valid, CodeInsufficientFunds},
		{"balance overflow", State{sender: {Balance: 100}, recipient: {Balance: math.MaxInt64 - 9}}, valid, CodeOverflow},
		{"nonce overflow", State{sender: {Balance: 100, Nonce: math.MaxInt64}}, signedTransfer(t, key, testChain, recipient, 10, math.MaxInt64), CodeOverflow},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := maps.Clone(test.state)
			if code := CheckTransfer(testChain, test.state, test.data); code != test.code {
				t.Fatalf("CheckTransfer = %s, want %s", code, test.code)
			}
			result := ExecuteBlock(testChain, test.state, [][]byte{test.data})
			if result.Transfers[0].Code != test.code || len(result.Changes) != 0 || test.state.HashWithChanges(result.Changes) != before.Hash() || !maps.Equal(test.state, before) {
				t.Fatalf("execution = %+v, want code %d and unchanged state", result, test.code)
			}
		})
	}
}

func TestExecuteBlockAllowsMaxInt64(t *testing.T) {
	_, key := readTransactionVector(t).keyPair(t)
	sender, recipient := addressForKey(key), Address{1}
	snapshot := State{sender: {Balance: 10, Nonce: math.MaxInt64 - 1}, recipient: {Balance: math.MaxInt64 - 10, Nonce: 7}}
	transfer := signedTransfer(t, key, testChain, recipient, 10, math.MaxInt64-1)
	result := ExecuteBlock(testChain, snapshot, [][]byte{transfer})
	want := State{sender: {Nonce: math.MaxInt64}, recipient: {Balance: math.MaxInt64, Nonce: 7}}
	if result.Transfers[0].Code != CodeOK || !maps.Equal(result.Changes, want) || snapshot.HashWithChanges(result.Changes) != want.Hash() {
		t.Fatalf("execution = %+v, want changes %v", result, want)
	}
}

func addressForKey(key *mldsa65.PrivateKey) Address {
	return AddressFromPublicKey([mldsa65.PublicKeySize]byte(key.Public().(*mldsa65.PublicKey).Bytes()))
}

func signedTransfer(t *testing.T, key *mldsa65.PrivateKey, chainID string, recipient Address, amount, nonce int64) []byte {
	t.Helper()
	tx := Transaction{Version: TransactionVersion, ChainID: chainID, Recipient: recipient, Amount: amount, Nonce: nonce}
	if err := tx.Sign(key); err != nil {
		t.Fatal(err)
	}
	data, err := tx.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return data
}
