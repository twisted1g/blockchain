package posnode

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/twisted1g/blockchain/internal/api"
	"github.com/twisted1g/blockchain/internal/app"
	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/pos"
)

// Docker controls process failures outside this test. Only this disposable test
// service mounts all operator keys; validator containers mount their own volume.
type dockerRecord struct {
	Network   string
	Peers     [4]string
	Height    int64
	Reserve   int64
	Accounts  map[string]ledger.Account
	Stake     [4]int64
	Transfers []TransactionResponse
}

type dockerBlock struct {
	Hash     string `json:"hash"`
	AppHash  string `json:"app_hash"`
	Proposer string `json:"proposer"`
}

func TestDockerPoSTestnet(t *testing.T) {
	phase := os.Getenv("BC_POS_SMOKE_PHASE")
	if phase == "" {
		t.Skip("run scripts/smoke-pos.ps1 against disposable Docker volumes")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 110*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var clients [4]*Client
	for i := range clients {
		clients[i] = NewClient(fmt.Sprintf("http://node%d:8080", i))
	}
	var genesis pos.Genesis
	data, err := os.ReadFile("/bootstrap/testnet/genesis.json")
	must(err)
	must(json.Unmarshal(data, &genesis))
	initial, err := pos.NewState(genesis)
	must(err)
	r := dockerRecord{}
	const recordPath = "/wallet/pos-smoke.json"
	if phase == "equal" {
		network := initial.NetworkID()
		r.Network = hex.EncodeToString(network[:])
		r.Reserve = genesis.Reserve
		r.Accounts = make(map[string]ledger.Account)
		for _, a := range genesis.Accounts {
			r.Accounts[a.Address] = ledger.Account{Balance: a.Balance}
		}
		for i := range r.Stake {
			r.Stake[i] = genesis.Validators[i].Stake
		}
	} else {
		data, err = os.ReadFile(recordPath)
		must(err)
		must(json.Unmarshal(data, &r))
	}
	status := func(i int) Status { s, err := clients[i].Status(ctx); must(err); return s }
	wait := func(i int, height int64) {
		for {
			s, err := clients[i].Status(ctx)
			if err == nil && s.Height >= height {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("node%d did not reach %d: status=%+v error=%v", i, height, s, err)
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	block := func(i int, height int64) dockerBlock {
		var b dockerBlock
		_, err := clients[i].Request(ctx, "GET", fmt.Sprintf("/blocks/%d", height), nil, &b)
		must(err)
		return b
	}
	confirm := func(i int, raw []byte) TransactionResponse {
		x, err := clients[i].Submit(ctx, raw)
		must(err)
		if x.Code != 0 {
			t.Fatalf("submit: %+v", x)
		}
		if x.Height == 0 {
			x, err = clients[i].WaitTransaction(ctx, x.Hash)
			must(err)
		}
		if x.Code != 0 || x.Status != "confirmed" {
			t.Fatalf("confirm: %+v", x)
		}
		r.Height = x.Height
		return x
	}
	proof := func(i int, x TransactionResponse) {
		var p ProofResponse
		_, err := clients[i].Request(ctx, "GET", fmt.Sprintf("/blocks/%d/proof/%d", x.Height, x.Index), nil, &p)
		must(err)
		h, err := pos.ParseHeader(p.Header)
		must(err)
		inclusion, err := pos.ParseTransactionProof(p.Proof)
		must(err)
		id, err := h.ID()
		must(err)
		if h.Height != x.Height || inclusion.Index != x.Index || hex.EncodeToString(id[:]) != block(i, x.Height).Hash || pos.TransactionHash(p.Transaction) != pos.TransactionHash(x.Bytes) || !inclusion.Verify(h.TxRoot, h.TxCount, p.Transaction) {
			t.Fatal("inclusion proof is not bound to the committed transaction/header")
		}
		p.Transaction[len(p.Transaction)-1] ^= 1
		if inclusion.Verify(h.TxRoot, h.TxCount, p.Transaction) {
			t.Fatal("altered transaction passed inclusion proof")
		}
		p.Transaction[len(p.Transaction)-1] ^= 1
		inclusion.Index = h.TxCount
		if inclusion.Verify(h.TxRoot, h.TxCount, p.Transaction) {
			t.Fatal("altered inclusion proof passed verification")
		}
	}
	stake := func(i int, kind uint8, amount int64) {
		wallet, err := ReadWallet(fmt.Sprintf("/nodes/node%d/home/wallet.key", i))
		must(err)
		key, err := ReadValidator(fmt.Sprintf("/nodes/node%d/home/validator.key", i))
		must(err)
		owner := genesis.Validators[i].Owner
		a := r.Accounts[owner]
		tx := pos.StakeTransaction{ChainID: genesis.ChainID, Kind: kind, Amount: amount, Nonce: a.Nonce}
		copy(tx.ValidatorKey[:], key.Public().(*mldsa65.PublicKey).Bytes())
		must(tx.Sign(initial.NetworkID(), wallet, key))
		raw, err := tx.MarshalBinary()
		must(err)
		x := confirm(0, raw)
		a.Nonce++
		if kind == pos.Bond {
			a.Balance -= amount
			r.Stake[i] += amount
		} else {
			a.Balance += amount
			r.Stake[i] -= amount
		}
		r.Accounts[owner] = a
		r.Height = x.Height + pos.StakeDelay
		wait(0, r.Height)
	}
	online := []int{0, 1, 2, 3}
	switch phase {
	case "equal":
		wait(0, 1)
		wallet, err := ReadWallet("/nodes/node0/home/wallet.key")
		must(err)
		owner := genesis.Validators[0].Owner
		to := ledger.Address{0x71}
		for _, amount := range []int64{10, 7, 3} {
			a := r.Accounts[owner]
			tx := ledger.Transaction{Version: 2, ChainID: genesis.ChainID, Recipient: to, Amount: amount, Nonce: a.Nonce}
			must(tx.Sign(wallet))
			raw, err := tx.MarshalBinary()
			must(err)
			x := confirm(0, raw)
			x.Bytes = raw
			r.Transfers = append(r.Transfers, x)
			a.Balance -= amount
			a.Nonce++
			r.Accounts[owner] = a
			recipient := r.Accounts[to.String()]
			recipient.Balance += amount
			r.Accounts[to.String()] = recipient
			if r.Reserve > 0 {
				author := block(0, x.Height).Proposer
				found := false
				for _, v := range genesis.Validators {
					var key pos.PublicKey
					_, err := hex.Decode(key[:], []byte(v.PublicKey))
					must(err)
					id := pos.IDFromPublicKey(key)
					if hex.EncodeToString(id[:]) == author {
						a := r.Accounts[v.Owner]
						a.Balance++
						r.Accounts[v.Owner] = a
						found = true
						break
					}
				}
				if !found {
					t.Fatal("unknown block author")
				}
				r.Reserve--
			}
		}
		// Run the same signed transfers with the same authors through the ABCI
		// application used by CometBFT. Its complete AppHash has another format.
		oracle, err := app.Open(filepath.Join(t.TempDir(), "oracle.db"))
		must(err)
		defer oracle.Close()
		accounts := []map[string]any{}
		payouts := []map[string]string{}
		for _, a := range genesis.Accounts {
			accounts = append(accounts, map[string]any{"address": a.Address, "balance": a.Balance})
		}
		for _, v := range genesis.Validators {
			var key pos.PublicKey
			_, err := hex.Decode(key[:], []byte(v.PublicKey))
			must(err)
			id := pos.IDFromPublicKey(key)
			payouts = append(payouts, map[string]string{"validator": hex.EncodeToString(id[:]), "address": v.Owner})
		}
		g, err := json.Marshal(map[string]any{"protocol_version": 2, "accounts": accounts, "rewards": map[string]any{"reserve": genesis.Reserve, "payouts": payouts}})
		must(err)
		_, err = oracle.InitChain(ctx, &abci.RequestInitChain{ChainId: genesis.ChainID, AppStateBytes: g})
		must(err)
		for i, x := range r.Transfers {
			author, err := hex.DecodeString(block(0, x.Height).Proposer)
			must(err)
			out, err := oracle.FinalizeBlock(ctx, &abci.RequestFinalizeBlock{Height: int64(i + 1), Txs: [][]byte{x.Bytes}, ProposerAddress: author})
			must(err)
			if len(out.TxResults) != 1 || out.TxResults[0].Code != x.Code {
				t.Fatal("ABCI transfer result differs")
			}
			_, err = oracle.Commit(ctx, &abci.RequestCommit{})
			must(err)
		}
		for address, want := range r.Accounts {
			a, err := ledger.ParseAddress(address)
			must(err)
			out, err := oracle.Query(ctx, &abci.RequestQuery{Path: api.BalancePath, Data: a[:]})
			must(err)
			var got ledger.Account
			must(json.Unmarshal(out.Value, &got))
			if got != want {
				t.Fatalf("ABCI balance/nonce differs: %s %+v != %+v", address, got, want)
			}
		}
	case "three", "resumed":
		online = []int{0, 1, 2}
		wait(0, r.Height+2)
		r.Height = status(0).Height
	case "halt-equal", "halt-weighted":
		if phase == "halt-equal" {
			online = []int{0, 1}
		} else {
			online = []int{1, 2, 3}
		}
		// Allow an already certified block to finish before observing the halt.
		time.Sleep(2 * time.Second)
		before := make(map[int]int64)
		for _, i := range online {
			before[i] = status(i).Height
		}
		time.Sleep(4 * time.Second)
		for _, i := range online {
			if got := status(i).Height; got != before[i] {
				t.Fatalf("node%d committed without quorum: %d -> %d", i, before[i], got)
			}
		}
		r.Height = before[online[0]]
	case "weighted":
		online = []int{0, 1, 2}
		stake(0, pos.Bond, 1000)
	case "recovered":
		wait(0, r.Height+2)
		r.Height = status(0).Height
	case "weighted-resumed":
		wait(0, r.Height+1)
		stake(0, pos.Unbond, 1000)
	case "exit":
		stake(3, pos.Unbond, 1000)
	case "rejoin":
		wait(3, r.Height+2)
		stake(3, pos.Bond, 1000)
	case "voting":
		online = []int{0, 1}
		// With two equal validators offline, these signatures cannot form a
		// commit. Kill the remaining processes after they persist their votes.
		time.Sleep(2 * time.Second)
		for _, i := range online {
			for {
				s := status(i)
				if s.Step == pos.StepPrevote || s.Step == pos.StepPrecommit {
					t.Logf("node%d ready for crash: height=%d round=%d step=%d", i, s.ConsensusHeight, s.Round, s.Step)
					if s.Height > r.Height {
						r.Height = s.Height
					}
					break
				}
				select {
				case <-ctx.Done():
					t.Fatalf("node%d did not enter voting", i)
				case <-time.After(50 * time.Millisecond):
				}
			}
		}
	case "verify":
		wait(0, r.Height+2)
		r.Height = status(0).Height
	default:
		t.Fatalf("unknown Docker phase %q", phase)
	}
	// Compare immutable blocks at one height; live tips may advance between RPCs.
	total := r.Reserve
	for _, a := range r.Accounts {
		total += a.Balance
	}
	for _, amount := range r.Stake {
		total += amount
	}
	if total != initial.Supply() {
		t.Fatalf("accounting changed supply: %d != %d", total, initial.Supply())
	}
	for _, i := range online {
		wait(i, r.Height)
	}
	wantBlock := block(online[0], r.Height)
	for _, i := range online {
		s := status(i)
		if s.NetworkID != r.Network || s.Reserve != r.Reserve || s.Supply != initial.Supply() {
			t.Fatalf("node%d network/accounting mismatch: %+v", i, s)
		}
		if r.Peers[i] != "" && r.Peers[i] != s.PeerID {
			t.Fatalf("node%d identity changed", i)
		}
		r.Peers[i] = s.PeerID
		if b := block(i, r.Height); b.Hash != wantBlock.Hash || b.AppHash != wantBlock.AppHash {
			t.Fatalf("node%d fork at height %d", i, r.Height)
		}
		for address, want := range r.Accounts {
			got, err := clients[i].Account(ctx, address)
			must(err)
			if got.Balance != want.Balance || got.Nonce != want.Nonce {
				t.Fatalf("node%d account %s: %+v != %+v", i, address, got, want)
			}
		}
		var validators struct {
			Items []ValidatorInfo `json:"items"`
		}
		_, err := clients[i].Request(ctx, "GET", "/validators", nil, &validators)
		must(err)
		for j, v := range genesis.Validators {
			found := false
			for _, got := range validators.Items {
				if got.PublicKey == v.PublicKey {
					found = true
					if got.ActiveStake != r.Stake[j] || got.PendingKind != 0 {
						t.Fatalf("node%d validator%d: %+v", i, j, got)
					}
				}
			}
			if !found {
				t.Fatal("validator registry lost")
			}
		}
		for _, x := range r.Transfers {
			got, err := clients[i].Transaction(ctx, x.Hash)
			must(err)
			if got.Height != x.Height || got.Index != x.Index || got.Code != x.Code {
				t.Fatal("transaction position changed")
			}
			proof(i, x)
		}
	}
	if len(r.Transfers) > 0 {
		x := r.Transfers[0]
		got, err := clients[online[0]].Submit(ctx, x.Bytes)
		must(err)
		if got.Hash != x.Hash || got.Height != x.Height {
			t.Fatal("exact transaction replay is not idempotent")
		}
		// A different signature creates another hash but must not reuse the nonce.
		tx, err := ledger.DecodeTransaction(x.Bytes)
		must(err)
		wallet, err := ReadWallet("/nodes/node0/home/wallet.key")
		must(err)
		must(tx.Sign(wallet))
		raw, err := tx.MarshalBinary()
		must(err)
		got, err = clients[online[0]].Submit(ctx, raw)
		must(err)
		if got.Code != uint32(ledger.CodeInvalidNonce) || got.Status != "rejected" {
			t.Fatalf("nonce replay accepted: %+v", got)
		}
	}
	data, err = json.MarshalIndent(r, "", "  ")
	must(err)
	must(os.WriteFile(recordPath+".tmp", data, 0600))
	must(os.Rename(recordPath+".tmp", recordPath))
	t.Logf("phase=%s height=%d nodes=%v reserve=%d stakes=%v", phase, r.Height, online, r.Reserve, r.Stake)
}
