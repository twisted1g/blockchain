package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"

	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/rpcclient"
)

type backendStub struct {
	status         rpcclient.Status
	account        ledger.Account
	err            error
	indexed        int64
	indexErr       error
	sent, received []rpcclient.Transaction
	broadcast      func(context.Context, []byte) (rpcclient.TxResult, error)
	tx             rpcclient.Transaction
}

func (b *backendStub) Status(context.Context) (rpcclient.Status, error) { return b.status, b.err }
func (b *backendStub) Account(context.Context, ledger.Address) (ledger.Account, int64, error) {
	return b.account, b.status.Height, b.err
}
func (b *backendStub) Broadcast(ctx context.Context, data []byte) (rpcclient.TxResult, error) {
	return b.broadcast(ctx, data)
}
func (b *backendStub) Transaction(context.Context, []byte) (rpcclient.Transaction, error) {
	return b.tx, b.err
}
func (b *backendStub) Block(_ context.Context, height int64) (rpcclient.Block, error) {
	return rpcclient.Block{Height: height, Transactions: []rpcclient.Transaction{}}, b.err
}
func (b *backendStub) IndexedHeight(context.Context, int64) (int64, error) {
	return b.indexed, b.indexErr
}
func (b *backendStub) Transfers(_ context.Context, _ ledger.Address, direction string, height int64, offset, limit int) ([]rpcclient.Transaction, error) {
	items := b.sent
	if direction == "recipient" {
		items = b.received
	}
	filtered := make([]rpcclient.Transaction, 0)
	for _, item := range items {
		if item.Height <= height {
			filtered = append(filtered, item)
		}
	}
	if offset >= len(filtered) {
		return []rpcclient.Transaction{}, nil
	}
	end := min(offset+limit, len(filtered))
	return filtered[offset:end], b.err
}

func request(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestAccountPrecisionAndErrors(t *testing.T) {
	b := &backendStub{status: rpcclient.Status{ChainID: "test", Height: math.MaxInt64}, account: ledger.Account{Balance: math.MaxInt64, Nonce: math.MaxInt64}}
	h := New(b, time.Second, nil)
	path := "/api/v1/accounts/" + (ledger.Address{}).String()
	w := request(t, h, "GET", path, "")
	var result map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"balance", "nonce", "height"} {
		if result[field] != "9223372036854775807" {
			t.Fatalf("%s = %q", field, result[field])
		}
	}
	for _, test := range []struct {
		path   string
		err    error
		status int
		code   string
	}{
		{"/api/v1/accounts/bad", nil, 400, "invalid_address"},
		{path, errors.New("connection refused"), 503, "upstream_unavailable"},
		{path, context.DeadlineExceeded, 504, "upstream_timeout"},
		{"/api/v1/transactions/" + strings.Repeat("a", 64), rpcclient.ErrNotFound, 404, "not_found"},
		{"/api/v1/transactions/zz", nil, 400, "invalid_hash"},
		{"/api/v1/blocks/0", nil, 400, "invalid_height"},
		{"/api/v1/blocks?limit=101", nil, 400, "invalid_pagination"},
		{"/api/v1/blocks?cursor=???", nil, 400, "invalid_pagination"},
	} {
		b.err = test.err
		w := request(t, h, "GET", test.path, "")
		if w.Code != test.status || !strings.Contains(w.Body.String(), `"code":"`+test.code+`"`) {
			t.Fatalf("%s: %d %s", test.path, w.Code, w.Body)
		}
	}
	w = request(t, h, "DELETE", path, "")
	if w.Code != 405 || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("method response: %d %s", w.Code, w.Body)
	}
}

func signedBytes(t *testing.T) []byte {
	t.Helper()
	_, key := mldsa65.NewKeyFromSeed(new([mldsa65.SeedSize]byte))
	tx := ledger.Transaction{
		Version: ledger.TransactionVersion, ChainID: strings.Repeat("a", math.MaxUint16),
		Recipient: ledger.Address{1}, Amount: math.MaxInt64,
	}
	if err := tx.Sign(key); err != nil {
		t.Fatal(err)
	}
	data, err := tx.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestBroadcastOutcomes(t *testing.T) {
	data := signedBytes(t)
	body := fmt.Sprintf(`{"bytes":%q}`, base64.StdEncoding.EncodeToString(data))
	hash := sha256.Sum256(data)
	for _, test := range []struct {
		name    string
		result  rpcclient.TxResult
		err     error
		status  int
		outcome string
	}{
		{"confirmed", rpcclient.TxResult{Height: 4}, nil, 200, "confirmed"},
		{"rejected", rpcclient.TxResult{Code: 7}, nil, 422, "rejected"},
		{"failed", rpcclient.TxResult{Height: 4, Code: 6}, nil, 422, "failed"},
		{"timeout", rpcclient.TxResult{}, context.DeadlineExceeded, 202, "unknown"},
		{"disconnected", rpcclient.TxResult{}, errors.New("connection lost"), 202, "unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := &backendStub{broadcast: func(ctx context.Context, got []byte) (rpcclient.TxResult, error) {
				if !slices.Equal(got, data) {
					t.Fatal("signed bytes changed")
				}
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("missing deadline")
				}
				result := test.result
				result.Hash = hex.EncodeToString(hash[:])
				return result, test.err
			}}
			w := request(t, New(b, time.Second, nil), "POST", "/api/v1/transactions", body)
			if w.Code != test.status || !strings.Contains(w.Body.String(), `"status":"`+test.outcome+`"`) || !strings.Contains(w.Body.String(), hex.EncodeToString(hash[:])) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
}

func TestBroadcastValidation(t *testing.T) {
	h := New(&backendStub{broadcast: func(context.Context, []byte) (rpcclient.TxResult, error) {
		t.Fatal("invalid request reached node")
		return rpcclient.TxResult{}, nil
	}}, time.Second, nil)
	legacy := signedBytes(t)
	legacy[0] = 1
	legacyBody := fmt.Sprintf(`{"bytes":%q}`, base64.StdEncoding.EncodeToString(legacy))
	for _, body := range []string{`null`, `{}`, `{"bytes":"!"}`, `{"bytes":"AQ=="}`, `{"bytes":"AQ==","key":"secret"}`, `{} {}`, legacyBody} {
		w := request(t, h, "POST", "/api/v1/transactions", body)
		if w.Code != 400 {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	w := request(t, h, "POST", "/api/v1/transactions", `{"bytes":"`+strings.Repeat("A", 128*1024)+`"}`)
	if w.Code != 413 {
		t.Fatalf("oversized: %d %s", w.Code, w.Body)
	}
	w = request(t, h, "POST", "/api/v1/transactions", "")
	if w.Code != 415 {
		t.Fatalf("content type: %d", w.Code)
	}
}

func TestCORSAndHealth(t *testing.T) {
	b := &backendStub{status: rpcclient.Status{Height: 2}}
	h := New(b, time.Second, []string{"http://localhost:3000"})
	for _, test := range []struct {
		origin string
		status int
	}{{"http://localhost:3000", 204}, {"https://unknown.example", 403}} {
		r := httptest.NewRequest("OPTIONS", "/api/v1/transactions", nil)
		r.Header.Set("Origin", test.origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != test.status {
			t.Fatalf("CORS %d %s", w.Code, w.Body)
		}
		if test.status == 204 && w.Header().Get("Access-Control-Allow-Origin") != test.origin {
			t.Fatal("missing allowed origin")
		}
	}
	if w := request(t, h, "GET", "/healthz", ""); w.Code != 200 {
		t.Fatalf("health %d", w.Code)
	}
	b.status.CatchingUp = true
	if w := request(t, h, "GET", "/healthz", ""); w.Code != 503 {
		t.Fatalf("syncing health %d", w.Code)
	}
}

func TestHistorySnapshotMerge(t *testing.T) {
	tx := func(h int64, i uint32) rpcclient.Transaction {
		return rpcclient.Transaction{TxResult: rpcclient.TxResult{Hash: fmt.Sprintf("%d-%d", h, i), Height: h}, Index: i}
	}
	b := &backendStub{status: rpcclient.Status{ChainID: "test", Height: 10}, indexed: 10,
		sent:     []rpcclient.Transaction{tx(10, 3), tx(10, 1), tx(8, 0)},
		received: []rpcclient.Transaction{tx(10, 2), tx(10, 1), tx(9, 0), tx(7, 0)},
	}
	h := New(b, time.Second, nil)
	base := "/api/v1/accounts/" + (ledger.Address{1}).String() + "/transactions?limit=2"
	path := base
	var hashes []string
	var previous string
	for attempt := 0; attempt < 10; attempt++ {
		w := request(t, h, "GET", path, "")
		if w.Code != 200 {
			t.Fatalf("history: %d %s", w.Code, w.Body)
		}
		var page struct {
			Items  []transactionResponse `json:"items"`
			Height string                `json:"snapshot_height"`
			Next   string                `json:"next_cursor"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if page.Height != "10" {
			t.Fatalf("snapshot changed: %s", page.Height)
		}
		for _, item := range page.Items {
			hashes = append(hashes, item.Hash)
		}
		if page.Next == "" {
			break
		}
		if page.Next == previous {
			t.Fatal("cursor did not advance")
		}
		previous = page.Next
		path = base + "&cursor=" + url.QueryEscape(page.Next)
		if attempt == 0 {
			b.status.Height = 11
			b.indexed = 11
			b.sent = append([]rpcclient.Transaction{tx(11, 0)}, b.sent...)
		}
	}
	if want := []string{"10-3", "10-2", "10-1", "9-0", "8-0", "7-0"}; !reflect.DeepEqual(hashes, want) {
		t.Fatalf("history %v, want %v", hashes, want)
	}
	w := request(t, h, "GET", "/api/v1/accounts/"+(ledger.Address{2}).String()+"/transactions?cursor="+url.QueryEscape(previous), "")
	if w.Code != 400 {
		t.Fatalf("foreign cursor: %d %s", w.Code, w.Body)
	}
	b.indexErr = rpcclient.ErrIndexNotReady
	w = request(t, h, "GET", base, "")
	if w.Code != 503 || !strings.Contains(w.Body.String(), "index_not_ready") {
		t.Fatalf("index lag: %d %s", w.Code, w.Body)
	}
}

func TestBlockPaginationSnapshot(t *testing.T) {
	b := &backendStub{status: rpcclient.Status{ChainID: "test", Height: 3}}
	h := New(b, time.Second, nil)
	w := request(t, h, "GET", "/api/v1/blocks?limit=2", "")
	var page struct {
		Items  []rpcclient.Block `json:"items"`
		Next   string            `json:"next_cursor"`
		Height string            `json:"snapshot_height"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || len(page.Items) != 2 || page.Items[0].Height != 3 || page.Items[1].Height != 2 || page.Next == "" {
		t.Fatalf("first blocks: %d %s", w.Code, w.Body)
	}
	b.status.Height = 4
	w = request(t, h, "GET", "/api/v1/blocks?limit=2&cursor="+url.QueryEscape(page.Next), "")
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || len(page.Items) != 1 || page.Items[0].Height != 1 || page.Height != "3" || page.Next != "" {
		t.Fatalf("next blocks: %d %s", w.Code, w.Body)
	}
}
