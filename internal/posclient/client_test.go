package posclient_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/twisted1g/blockchain/internal/httpapi"
	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/nodeapi"
	"github.com/twisted1g/blockchain/internal/pos"
	"github.com/twisted1g/blockchain/internal/posclient"
	"github.com/twisted1g/blockchain/internal/posnode"
)

func TestWalletAPIWithRealPoSNode(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(t.TempDir(), "network")
	must(posnode.InitTestnet(home, posnode.TestnetOptions{Count: 1, P2PPort: 27656, RPCPort: 8081, Reserve: 0}))
	cfg, err := posnode.LoadConfig(filepath.Join(home, "node0"))
	must(err)
	cfg.Listen = "/ip4/127.0.0.1/tcp/0"
	cfg.RPCListen = "127.0.0.1:0"
	cfg.BlockIntervalMS = 30
	cfg.Bootstrap = nil
	n, err := posnode.NewNode(context.Background(), cfg)
	must(err)
	defer n.Close()
	must(n.Start())
	backend, err := posclient.New(n.RPCAddress())
	must(err)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var status nodeapi.Status
	for {
		status, err = backend.Status(ctx)
		must(err)
		if status.Height > 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	api := httptest.NewServer(httpapi.New(backend, 5*time.Second, nil))
	defer api.Close()
	call := func(method, path string, body any, target any) int {
		t.Helper()
		data, err := json.Marshal(body)
		must(err)
		req, err := http.NewRequestWithContext(ctx, method, api.URL+path, bytes.NewReader(data))
		must(err)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		must(err)
		defer res.Body.Close()
		must(json.NewDecoder(res.Body).Decode(target))
		return res.StatusCode
	}
	wallet, err := posnode.ReadWallet(filepath.Join(cfg.Home, "wallet.key"))
	must(err)
	sender := ledger.AddressFromPublicKey([mldsa65.PublicKeySize]byte(wallet.Public().(*mldsa65.PublicKey).Bytes()))
	recipientPath := filepath.Join(t.TempDir(), "recipient.key")
	recipient, err := posnode.GenerateWallet(recipientPath)
	must(err)
	recipientWallet, err := posnode.ReadWallet(recipientPath)
	must(err)
	signWith := func(key *mldsa65.PrivateKey, nonce, amount int64, to ledger.Address) []byte {
		tx := ledger.Transaction{Version: 2, ChainID: status.ChainID, Recipient: to, Amount: amount, Nonce: nonce}
		must(tx.Sign(key))
		raw, err := tx.MarshalBinary()
		must(err)
		return raw
	}
	sign := func(nonce, amount int64, to ledger.Address) []byte { return signWith(wallet, nonce, amount, to) }
	submit := func(raw []byte, code int) nodeapi.TxResult {
		var result struct {
			nodeapi.TxResult
			Status string `json:"status"`
		}
		if got := call("POST", "/api/v1/transactions", map[string]string{"bytes": base64.StdEncoding.EncodeToString(raw)}, &result); got != code {
			t.Fatalf("submit HTTP %d: %+v", got, result)
		}
		if result.Hash != nodeapi.HashTransaction(raw) {
			t.Fatal("wrong returned hash")
		}
		return result.TxResult
	}
	firstRaw := sign(0, 10, recipient)
	first := submit(firstRaw, 200)
	incoming := submit(signWith(recipientWallet, 0, 2, sender), 200)
	third := submit(sign(1, 1, recipient), 200)
	var block nodeapi.Block
	if got := call("GET", fmt.Sprintf("/api/v1/blocks/%d", first.Height), nil, &block); got != 200 {
		t.Fatal(got)
	}
	if len(block.Transactions) != 1 || !bytes.Equal(block.Transactions[0].Bytes, firstRaw) || block.Transactions[0].Sender != sender.String() {
		t.Fatalf("block lost transaction data: %+v", block)
	}
	type page struct {
		Items []struct {
			nodeapi.Transaction
			Status string `json:"status"`
		}
		Height int64  `json:"snapshot_height,string"`
		Next   string `json:"next_cursor"`
	}
	var p page
	path := "/api/v1/accounts/" + sender.String() + "/transactions?limit=1"
	if call("GET", path, nil, &p) != 200 || len(p.Items) != 1 || p.Items[0].Hash != third.Hash || p.Next == "" {
		t.Fatalf("first history page: %+v", p)
	}
	snapshot := p.Height
	// New commits must not move records between the existing cursor's pages.
	submit(sign(2, 5, recipient), 200)
	seen := []string{p.Items[0].Hash}
	for p.Next != "" {
		var next page
		if call("GET", path+"&cursor="+url.QueryEscape(p.Next), nil, &next) != 200 {
			t.Fatal("history failed")
		}
		if next.Height != snapshot {
			t.Fatal("snapshot moved")
		}
		for _, x := range next.Items {
			if x.Status != "confirmed" {
				t.Fatal(x)
			}
			seen = append(seen, x.Hash)
		}
		p = next
	}
	if !slices.Equal(seen, []string{third.Hash, incoming.Hash, first.Hash}) {
		t.Fatalf("unstable or duplicate history: %v", seen)
	}
	if again := submit(firstRaw, 200); again.Height != first.Height {
		t.Fatal("idempotent submission moved")
	}
	if replay := submit(sign(0, 10, recipient), 422); replay.Height != 0 || replay.Code != uint32(ledger.CodeInvalidNonce) {
		t.Fatal(replay)
	}
	account, _, err := backend.Account(ctx, sender)
	must(err)
	if account.Balance != 9986 || account.Nonce != 3 {
		t.Fatal(account)
	}
	var found struct {
		nodeapi.Transaction
		Status string `json:"status"`
	}
	if call("GET", "/api/v1/transactions/"+first.Hash, nil, &found) != 200 || found.Status != "confirmed" || !bytes.Equal(found.Bytes, firstRaw) {
		t.Fatal("transaction lookup lost result")
	}
	var staking nodeapi.StakingState
	if call("GET", "/api/v1/staking", nil, &staking) != 200 || staking.ChainID != status.ChainID || staking.MinimumStake != 100 || staking.ActivationDelay != 2 || len(staking.Validators) != 1 {
		t.Fatalf("staking metadata: %+v", staking)
	}
	var network pos.Hash
	decoded, err := hex.DecodeString(staking.NetworkID)
	must(err)
	copy(network[:], decoded)
	validator, err := posnode.ReadValidator(filepath.Join(cfg.Home, "validator.key"))
	must(err)
	for i, kind := range []uint8{pos.Bond, pos.Unbond} {
		tx := pos.StakeTransaction{ChainID: status.ChainID, Kind: kind, Amount: 100, Nonce: 3 + int64(i)}
		copy(tx.ValidatorKey[:], validator.Public().(*mldsa65.PublicKey).Bytes())
		must(tx.Sign(network, wallet, validator))
		raw, err := tx.MarshalBinary()
		must(err)
		result := submit(raw, 200)
		var stakeFound nodeapi.Transaction
		if call("GET", "/api/v1/transactions/"+result.Hash, nil, &stakeFound) != 200 || stakeFound.Kind == "" || stakeFound.ValidatorID == "" || stakeFound.Amount == nil || *stakeFound.Amount != 100 {
			t.Fatalf("staking explorer data: %+v", stakeFound)
		}
		for {
			if call("GET", "/api/v1/staking", nil, &staking) != 200 {
				t.Fatal("staking query failed")
			}
			if staking.Height >= result.Height+2 {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
		want := int64(1100)
		if kind == pos.Unbond {
			want = 1000
		}
		if staking.Validators[0].ActiveStake != want || staking.Validators[0].PendingKind != 0 {
			t.Fatalf("wrong activated stake: %+v", staking.Validators[0])
		}
	}
	account, _, err = backend.Account(ctx, sender)
	must(err)
	if account.Balance != 9986 || account.Nonce != 5 {
		t.Fatalf("staking refund/nonce: %+v", account)
	}
}

func TestSubmissionTimeoutKeepsUnknownHash(t *testing.T) {
	raw := []byte("signed transaction")
	hash := nodeapi.HashTransaction(raw)
	var posts atomic.Int32
	rpc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			posts.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(202)
		json.NewEncoder(w).Encode(map[string]any{"hash": hash, "height": "0", "code": 0, "status": "pending"})
	}))
	defer rpc.Close()
	backend, err := posclient.New(rpc.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	result, err := backend.Broadcast(ctx, raw)
	if !errors.Is(err, context.DeadlineExceeded) || result.Hash != hash || posts.Load() != 1 {
		t.Fatalf("timeout lost submission identity: %+v %v posts=%d", result, err, posts.Load())
	}
	bytesHash, _ := nodeapi.ParseTxHash(hash)
	if _, err := backend.Transaction(context.Background(), bytesHash); !errors.Is(err, nodeapi.ErrNotFound) {
		t.Fatalf("pending lookup must remain unconfirmed: %v", err)
	}
}
