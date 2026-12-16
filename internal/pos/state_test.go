package pos

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/twisted1g/blockchain/internal/ledger"
)

type stateFixture struct {
	state      *State
	genesis    Genesis
	wallets    []*mldsa65.PrivateKey
	validators []*mldsa65.PrivateKey
	owners     []ledger.Address
}

func seededKey(seedByte byte) *mldsa65.PrivateKey {
	seed := [mldsa65.SeedSize]byte{seedByte}
	_, key := mldsa65.NewKeyFromSeed(&seed)
	return key
}

func fixture(t *testing.T, stakes ...int64) stateFixture {
	t.Helper()
	f := stateFixture{genesis: Genesis{ProtocolVersion: 1, ChainID: "pos-test", Reserve: 2}}
	for i, stake := range stakes {
		wallet, validator := seededKey(byte(i+101)), seededKey(byte(i+1))
		owner := ledger.AddressFromPublicKey(publicKey(wallet))
		key := publicKey(validator)
		f.wallets = append(f.wallets, wallet)
		f.validators = append(f.validators, validator)
		f.owners = append(f.owners, owner)
		f.genesis.Accounts = append(f.genesis.Accounts, GenesisAccount{Address: owner.String(), Balance: 10_000})
		f.genesis.Validators = append(f.genesis.Validators, GenesisValidator{PublicKey: hex.EncodeToString(key[:]), Owner: owner.String(), Stake: stake})
	}
	state, err := NewState(f.genesis)
	if err != nil {
		t.Fatal(err)
	}
	f.state = state
	return f
}

func stakeBytes(t *testing.T, s *State, kind uint8, wallet, validator *mldsa65.PrivateKey, amount, nonce int64) []byte {
	t.Helper()
	tx := StakeTransaction{ChainID: s.ChainID(), Kind: kind, ValidatorKey: publicKey(validator), Amount: amount, Nonce: nonce}
	if err := tx.Sign(s.NetworkID(), wallet, validator); err != nil {
		t.Fatal(err)
	}
	data, err := tx.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func transferBytes(t *testing.T, s *State, wallet *mldsa65.PrivateKey, to ledger.Address, amount, nonce int64) []byte {
	t.Helper()
	tx := ledger.Transaction{Version: 2, ChainID: s.ChainID(), Recipient: to, Amount: amount, Nonce: nonce}
	if err := tx.Sign(wallet); err != nil {
		t.Fatal(err)
	}
	data, err := tx.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func execute(t *testing.T, s *State, transactions ...[]byte) Execution {
	t.Helper()
	h, err := s.PrepareHeight()
	if err != nil {
		t.Fatal(err)
	}
	author, err := h.Validators().Proposer(s.NetworkID(), h.Height(), 0)
	if err != nil {
		t.Fatal(err)
	}
	execution, err := h.Execute(author, transactions)
	if err != nil {
		t.Fatal(err)
	}
	if execution.State.Supply() != s.Supply() {
		t.Fatal("supply changed")
	}
	return execution
}

func requireCode(t *testing.T, result TransactionResult, code ResultCode) {
	t.Helper()
	if result.Code != code {
		t.Fatalf("result = %d (%s), want %d (%s)", result.Code, result.Code, code, code)
	}
}

func TestGenesisIdentityAndValidation(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	if f.state.Height() != 0 || f.state.Supply() != 44_002 {
		t.Fatal("wrong initial supply or height")
	}
	data, err := json.Marshal(f.genesis)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := DecodeGenesis(data)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Hash() != f.state.Hash() || parsed.NetworkID() != f.state.NetworkID() {
		t.Fatal("JSON round trip changed genesis identity")
	}
	shuffled := f.genesis
	shuffled.Accounts = slices.Clone(f.genesis.Accounts)
	shuffled.Validators = slices.Clone(f.genesis.Validators)
	slices.Reverse(shuffled.Accounts)
	slices.Reverse(shuffled.Validators)
	for i := range shuffled.Accounts {
		shuffled.Accounts[i].Address = strings.ToUpper(shuffled.Accounts[i].Address)
	}
	for i := range shuffled.Validators {
		shuffled.Validators[i].PublicKey = strings.ToUpper(shuffled.Validators[i].PublicKey)
	}
	other, err := NewState(shuffled)
	if err != nil || other.Hash() != parsed.Hash() || other.NetworkID() != parsed.NetworkID() {
		t.Fatal("genesis depends on order or hex case", err)
	}
	for name, mutate := range map[string]func(*Genesis){
		"version": func(g *Genesis) { g.ProtocolVersion = 2 }, "chain": func(g *Genesis) { g.ChainID = "" },
		"reserve": func(g *Genesis) { g.Reserve = -1 }, "overflow": func(g *Genesis) { g.Reserve = math.MaxInt64 },
		"balance": func(g *Genesis) { g.Accounts[0].Balance = -1 }, "address": func(g *Genesis) { g.Accounts[0].Address = "abc" },
		"duplicate address": func(g *Genesis) { g.Accounts = append(g.Accounts, g.Accounts[0]) },
		"no validators":     func(g *Genesis) { g.Validators = nil }, "too many validators": func(g *Genesis) { g.Validators = make([]GenesisValidator, 65) },
		"duplicate key": func(g *Genesis) { g.Validators = append(g.Validators, g.Validators[0]) },
		"zero stake":    func(g *Genesis) { g.Validators[0].Stake = 0 }, "negative stake": func(g *Genesis) { g.Validators[0].Stake = -1 },
		"key length": func(g *Genesis) { g.Validators[0].PublicKey = "ff" },
		"key hex":    func(g *Genesis) { g.Validators[0].PublicKey = strings.Repeat("z", 3904) },
		"owner":      func(g *Genesis) { g.Validators[0].Owner = "ff" },
	} {
		t.Run(name, func(t *testing.T) {
			g := f.genesis
			g.Accounts = slices.Clone(g.Accounts)
			g.Validators = slices.Clone(g.Validators)
			mutate(&g)
			if _, err := NewState(g); err == nil {
				t.Fatal("accepted invalid genesis")
			}
		})
	}
	for _, invalid := range [][]byte{append(slices.Clone(data), []byte(" {}")...), append([]byte(`{"unknown":true,`), data[1:]...), []byte("null"), make([]byte, MaxGenesisBytes+1)} {
		if _, err := DecodeGenesis(invalid); err == nil {
			t.Fatal("accepted malformed genesis")
		}
	}
	// Accessors must not let clients change a consensus snapshot.
	accounts := f.state.Accounts()
	accounts[f.owners[0]] = ledger.Account{}
	registry := f.state.Registry()
	delete(registry, IDFromPublicKey(publicKey(f.validators[0])))
	if f.state.Account(f.owners[0]).Balance != 10_000 || len(f.state.Registry()) != 4 {
		t.Fatal("state accessor leaked mutable storage")
	}
}

func TestGenesisHashVector(t *testing.T) {
	// Independently calculated with Node's SHA3-256 and explicit wire fields.
	// The zero public key is synthetic data for hashing, not a signing key.
	g := Genesis{ProtocolVersion: 1, ChainID: "pos-vector", Reserve: 2,
		Accounts:   []GenesisAccount{{Address: strings.Repeat("11", 32), Balance: 100}},
		Validators: []GenesisValidator{{PublicKey: strings.Repeat("00", 1952), Owner: strings.Repeat("22", 32), Stake: 1000}}}
	s, err := NewState(g)
	if err != nil {
		t.Fatal(err)
	}
	hash, network := s.Hash(), s.NetworkID()
	if hex.EncodeToString(hash[:]) != "f5295d27d393a85d97eb29855a9a4097b3e60fd3e59b71e35a14dcd25d1d7c1f" {
		t.Fatalf("AppHash vector = %x", hash)
	}
	if hex.EncodeToString(network[:]) != "d2e07852c5b814edde164ecc005201df798f902eb8f7615ca322235320ca6246" {
		t.Fatalf("network ID vector = %x", network)
	}
}

func TestStakeLifecycle(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	newKey := seededKey(90)
	id := IDFromPublicKey(publicKey(newKey))
	initialHash := f.state.Hash()
	bond := stakeBytes(t, f.state, Bond, f.wallets[0], newKey, 100, 0)
	first := execute(t, f.state, bond)
	requireCode(t, first.Results[0], 0)
	if f.state.Hash() != initialHash || len(f.state.Registry()) != 4 {
		t.Fatal("execution changed the input snapshot")
	}
	s := first.State
	if s.Account(f.owners[0]) != (ledger.Account{Balance: 9900, Nonce: 1}) || s.Reserve() != 2 {
		t.Fatal("bond debit or nonce is incorrect")
	}
	if record := s.Registry()[id]; record.ActiveStake != 0 || record.PendingKind != Bond || record.ActivationHeight != 3 {
		t.Fatal("bond activated too early")
	}
	second := execute(t, s)
	s = second.State
	if s.Registry()[id].ActiveStake != 0 {
		t.Fatal("bond active at h+1")
	}
	h, err := s.PrepareHeight()
	if err != nil {
		t.Fatal(err)
	}
	if h.Validators().Weight() != 4100 || h.Height() != 3 {
		t.Fatal("bond not active at h+2")
	}
	unbond := stakeBytes(t, s, Unbond, f.wallets[0], newKey, 100, 1)
	third := execute(t, s, unbond)
	requireCode(t, third.Results[0], 0)
	s = third.State
	if s.Registry()[id].ActiveStake != 100 || s.Account(f.owners[0]).Balance != 9900 {
		t.Fatal("unbond returned funds too early")
	}
	s = execute(t, s).State
	if s.Registry()[id].ActiveStake != 100 {
		t.Fatal("unbond changed weight at h+1")
	}
	h, err = s.PrepareHeight()
	if err != nil {
		t.Fatal(err)
	}
	if h.Validators().Weight() != 4000 || h.Account(f.owners[0]) != (ledger.Account{Balance: 10_000, Nonce: 2}) {
		t.Fatal("weight and payment did not change together at h+2")
	}
	s = execute(t, s).State
	if v := s.Registry()[id]; v.ActiveStake != 0 || v.Owner != f.owners[0] || v.PendingKind != 0 || v.ActivationHeight != 0 || v.PendingAmount != 0 {
		t.Fatal("full exit lost owner or retained pending fields")
	}
	wrongOwner := stakeBytes(t, s, Bond, f.wallets[1], newKey, 100, 0)
	failed := execute(t, s, wrongOwner)
	requireCode(t, failed.Results[0], CodeInvalidOwner)
	if failed.State.Hash() != s.Hash() {
		t.Fatal("wrong owner changed state")
	}
	reentry := stakeBytes(t, s, Bond, f.wallets[0], newKey, 100, 2)
	entered := execute(t, s, reentry)
	requireCode(t, entered.Results[0], 0)
	if entered.State.Registry()[id].ActivationHeight != 8 {
		t.Fatal("reentry activation height incorrect")
	}
}

func TestStakeFailureDoesNotConsumeNonce(t *testing.T) {
	f := fixture(t, 1000, 1000)
	newKey := seededKey(90)
	tests := []struct {
		name          string
		kind          uint8
		key           *mldsa65.PrivateKey
		amount, nonce int64
		code          ResultCode
	}{
		{"zero", Bond, newKey, 0, 0, ResultCode(ledger.CodeInvalidAmount)},
		{"negative", Unbond, f.validators[0], -1, 0, ResultCode(ledger.CodeInvalidAmount)},
		{"nonce", Bond, newKey, 100, 1, ResultCode(ledger.CodeInvalidNonce)},
		{"funds", Bond, newKey, 10_001, 0, ResultCode(ledger.CodeInsufficientFunds)},
		{"minimum entry", Bond, newKey, 99, 0, CodeBelowMinimumStake},
		{"minimum remainder", Unbond, f.validators[0], 901, 0, CodeBelowMinimumStake},
		{"too much", Unbond, f.validators[0], 1001, 0, CodeInsufficientStake},
		{"unknown", Unbond, newKey, 100, 0, CodeUnknownValidator},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			tx := stakeBytes(t, f.state, test.kind, f.wallets[0], test.key, test.amount, test.nonce)
			failed := execute(t, f.state, tx)
			requireCode(t, failed.Results[0], test.code)
			if failed.State.Hash() != f.state.Hash() {
				t.Fatal("failed transaction changed state")
			}
		})
	}
	invalid := stakeBytes(t, f.state, Bond, f.wallets[0], newKey, 99, 0)
	valid := stakeBytes(t, f.state, Bond, f.wallets[0], newKey, 100, 0)
	result := execute(t, f.state, invalid, valid)
	requireCode(t, result.Results[0], CodeBelowMinimumStake)
	requireCode(t, result.Results[1], 0)
	if result.State.Account(f.owners[0]).Nonce != 1 {
		t.Fatal("failure consumed nonce")
	}
	unbond := stakeBytes(t, f.state, Unbond, f.wallets[0], f.validators[0], 900, 0)
	result = execute(t, f.state, unbond)
	requireCode(t, result.Results[0], 0)
	busy := stakeBytes(t, result.State, Bond, f.wallets[0], f.validators[0], 1, 1)
	failed := execute(t, result.State, busy)
	requireCode(t, failed.Results[0], CodePendingStake)
	s := execute(t, result.State).State
	s = execute(t, s).State
	if s.Registry()[IDFromPublicKey(publicKey(f.validators[0]))].ActiveStake != 100 || s.Account(f.owners[0]).Balance != 10_900 {
		t.Fatal("partial withdrawal did not retain 100")
	}
	// An already-active validator can top up by less than the entry minimum.
	topup := stakeBytes(t, s, Bond, f.wallets[0], f.validators[0], 1, 1)
	requireCode(t, execute(t, s, topup).Results[0], 0)
}

func TestStakeSignaturesAndWireFormat(t *testing.T) {
	f := fixture(t, 1000, 1000)
	newKey := seededKey(90)
	for _, kind := range []uint8{Bond, Unbond} {
		data := stakeBytes(t, f.state, kind, f.wallets[0], newKey, 100, 0)
		parsed, err := ParseStakeTransaction(data)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := parsed.MarshalBinary()
		if err != nil || !bytes.Equal(encoded, data) {
			t.Fatal("staking round trip changed bytes", err)
		}
		if kind == Unbond && parsed.OwnershipSignature != (Signature{}) {
			t.Fatal("unbond has ownership proof")
		}
		for _, invalid := range [][]byte{nil, data[:len(data)-1], append(slices.Clone(data), 0)} {
			if _, err := ParseStakeTransaction(invalid); err == nil {
				t.Fatal("accepted malformed staking bytes")
			}
		}
	}
	tx := StakeTransaction{ChainID: f.state.ChainID(), Kind: Bond, Amount: 100}
	if err := tx.Sign(Hash{1}, f.wallets[0], newKey); err != nil {
		t.Fatal(err)
	}
	data, _ := tx.MarshalBinary()
	result := execute(t, f.state, data)
	requireCode(t, result.Results[0], CodeInvalidOwnership)
	if err := tx.Sign(f.state.NetworkID(), f.wallets[0], newKey); err != nil {
		t.Fatal(err)
	}
	tx.WalletSignature[0] ^= 1
	data, _ = tx.MarshalBinary()
	result = execute(t, f.state, data)
	requireCode(t, result.Results[0], ResultCode(ledger.CodeInvalidSignature))
	tx.ChainID = "other"
	if err := tx.Sign(f.state.NetworkID(), f.wallets[0], newKey); err != nil {
		t.Fatal(err)
	}
	data, _ = tx.MarshalBinary()
	requireCode(t, execute(t, f.state, data).Results[0], ResultCode(ledger.CodeWrongChain))
	if err := tx.Sign(f.state.NetworkID(), nil, newKey); err == nil {
		t.Fatal("signed without wallet")
	}
	if err := tx.Sign(f.state.NetworkID(), f.wallets[0], nil); err == nil {
		t.Fatal("bond signed without validator")
	}
	// Unbond only needs the owner's key.
	tx = StakeTransaction{ChainID: f.state.ChainID(), Kind: Unbond, ValidatorKey: publicKey(f.validators[0]), Amount: 900}
	if err := tx.Sign(f.state.NetworkID(), f.wallets[0], nil); err != nil {
		t.Fatal(err)
	}
	data, _ = tx.MarshalBinary()
	requireCode(t, execute(t, f.state, data).Results[0], 0)
	tx.OwnershipSignature[0] = 1
	if _, err := tx.MarshalBinary(); err == nil {
		t.Fatal("encoded ownership proof on unbond")
	}
}

func TestScheduledValidatorBounds(t *testing.T) {
	f := fixture(t, 1000)
	withdraw := stakeBytes(t, f.state, Unbond, f.wallets[0], f.validators[0], 1000, 0)
	result := execute(t, f.state, withdraw)
	requireCode(t, result.Results[0], CodeValidatorCount)
	// Joining and exiting on the same future height is possible, in this order.
	join := stakeBytes(t, f.state, Bond, f.wallets[0], seededKey(90), 100, 0)
	withdraw = stakeBytes(t, f.state, Unbond, f.wallets[0], f.validators[0], 1000, 1)
	result = execute(t, f.state, join, withdraw)
	requireCode(t, result.Results[0], 0)
	requireCode(t, result.Results[1], 0)
	s := execute(t, result.State).State
	h, err := s.PrepareHeight()
	if err != nil || h.Validators().Weight() != 100 || len(h.Validators().Validators()) != 1 {
		t.Fatal("simultaneous replacement failed", err)
	}
	// A check of only the new operation's immediate count would miss this case.
	f = fixture(t, 1000, 1000)
	first := stakeBytes(t, f.state, Unbond, f.wallets[0], f.validators[0], 1000, 0)
	s = execute(t, f.state, first).State
	second := stakeBytes(t, s, Unbond, f.wallets[1], f.validators[1], 1000, 0)
	result = execute(t, s, second)
	requireCode(t, result.Results[0], CodeValidatorCount)
	if result.State.Hash() != s.Hash() {
		t.Fatal("invalid future exit changed state")
	}
	weights := make([]int64, 64)
	for i := range weights {
		weights[i] = 1000
	}
	f = fixture(t, weights...)
	join = stakeBytes(t, f.state, Bond, f.wallets[0], seededKey(90), 100, 0)
	result = execute(t, f.state, join)
	requireCode(t, result.Results[0], CodeValidatorCount)
	withdraw = stakeBytes(t, f.state, Unbond, f.wallets[0], f.validators[0], 1000, 0)
	join = stakeBytes(t, f.state, Bond, f.wallets[0], seededKey(90), 100, 1)
	result = execute(t, f.state, withdraw, join)
	requireCode(t, result.Results[0], 0)
	requireCode(t, result.Results[1], 0)
	if len(result.State.Registry()) != 65 {
		t.Fatal("registry wrongly limited to active count")
	}
}

func TestSharedNonceRewardsAndIndependentCandidates(t *testing.T) {
	f := fixture(t, 1000, 1000)
	newKey := seededKey(90)
	bond := stakeBytes(t, f.state, Bond, f.wallets[0], newKey, 100, 0)
	transfer := transferBytes(t, f.state, f.wallets[0], f.owners[1], 25, 1)
	h, err := f.state.PrepareHeight()
	if err != nil {
		t.Fatal(err)
	}
	author, _ := h.Validators().Proposer(f.state.NetworkID(), 1, 0)
	first, err := h.Execute(author, [][]byte{bond, transfer})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range first.Results {
		requireCode(t, r, 0)
	}
	if first.Results[0].Transfer != nil || first.Results[1].Transfer == nil {
		t.Fatal("staking counted as transfer")
	}
	if first.State.Reserve() != 1 || first.State.Account(f.owners[0]).Nonce != 2 {
		t.Fatal("reward or shared nonce incorrect")
	}
	want0, want1 := int64(9875), int64(10_025)
	if author == IDFromPublicKey(publicKey(f.validators[0])) {
		want0++
	} else {
		want1++
	}
	if first.State.Account(f.owners[0]).Balance != want0 || first.State.Account(f.owners[1]).Balance != want1 {
		t.Fatal("balances or author reward incorrect")
	}
	second, err := h.Execute(author, [][]byte{bond, transfer})
	if err != nil || second.State.Hash() != first.State.Hash() {
		t.Fatal("candidate execution is not repeatable", err)
	}
	if f.state.Reserve() != 2 || f.state.Account(f.owners[0]).Nonce != 0 {
		t.Fatal("candidate altered committed snapshot")
	}
	reverse, err := h.Execute(author, [][]byte{transfer, bond})
	if err != nil {
		t.Fatal(err)
	}
	requireCode(t, reverse.Results[0], ResultCode(ledger.CodeInvalidNonce))
	requireCode(t, reverse.Results[1], 0)
	if reverse.State.Reserve() != 2 {
		t.Fatal("reward for failed transfer")
	}
	for _, txs := range [][][]byte{{{}}, make([][]byte, 129), {make([]byte, MaxBlockBytes)}} {
		if _, err := h.Execute(author, txs); err == nil {
			t.Fatal("accepted invalid block transaction list")
		}
	}
	if _, err := h.Execute(ValidatorID{}, nil); err == nil {
		t.Fatal("accepted inactive author")
	}
}

func TestStakeHeightAndNonceOverflow(t *testing.T) {
	f := fixture(t, 1000)
	s := f.state.clone()
	s.height = math.MaxInt64 - 2
	data := stakeBytes(t, s, Bond, f.wallets[0], f.validators[0], 100, 0)
	result := execute(t, s, data)
	requireCode(t, result.Results[0], ResultCode(ledger.CodeOverflow))
	s = result.State
	s = execute(t, s).State
	if _, err := s.PrepareHeight(); err == nil {
		t.Fatal("height overflowed")
	}
	s = f.state.clone()
	account := s.accounts[f.owners[0]]
	account.Nonce = math.MaxInt64
	s.accounts[f.owners[0]] = account
	data = stakeBytes(t, s, Bond, f.wallets[0], f.validators[0], 100, math.MaxInt64)
	requireCode(t, execute(t, s, data).Results[0], ResultCode(ledger.CodeOverflow))
}
