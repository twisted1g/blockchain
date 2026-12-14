package rpcclient

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	rpctypes "github.com/cometbft/cometbft/rpc/jsonrpc/types"
	"github.com/cometbft/cometbft/types"

	"github.com/twisted1g/blockchain/internal/ledger"
)

func rpcServer(t *testing.T, run func(rpctypes.RPCRequest) (any, *rpctypes.RPCError)) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpctypes.RPCRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		result, rpcErr := run(req)
		response := rpctypes.NewRPCSuccessResponse(req.ID, result)
		if rpcErr != nil {
			response = rpctypes.NewRPCErrorResponse(req.ID, rpcErr.Code, rpcErr.Message, rpcErr.Data)
		}
		data, err := json.Marshal(response)
		if err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(data)
	}))
	t.Cleanup(server.Close)
	client, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func testTransaction(t *testing.T) []byte {
	t.Helper()
	tx := ledger.Transaction{Version: ledger.TransactionVersion, ChainID: "test", Recipient: ledger.Address{1}, Amount: math.MaxInt64, Nonce: 2}
	_, key := mldsa65.NewKeyFromSeed(new([mldsa65.SeedSize]byte))
	if err := tx.Sign(key); err != nil {
		t.Fatal(err)
	}
	data, err := tx.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRPCTransactionAndAccount(t *testing.T) {
	data := testTransaction(t)
	hash := types.Tx(data).Hash()
	client := rpcServer(t, func(req rpctypes.RPCRequest) (any, *rpctypes.RPCError) {
		switch req.Method {
		case "tx":
			return ctypes.ResultTx{Hash: hash, Height: 7, Index: 3, Tx: data, TxResult: abci.ExecTxResult{Code: 0}}, nil
		case "abci_query":
			return ctypes.ResultABCIQuery{Response: abci.ResponseQuery{Height: 8, Value: []byte(`{"balance":9223372036854775807,"nonce":2}`)}}, nil
		default:
			t.Errorf("unexpected method %s", req.Method)
			return nil, nil
		}
	})
	tx, err := client.Transaction(context.Background(), hash)
	if err != nil || tx.Height != 7 || tx.Index != 3 || tx.Hash != hex.EncodeToString(hash) || tx.Amount == nil || *tx.Amount != math.MaxInt64 || !slices.Equal(tx.Bytes, data) {
		t.Fatalf("tx = %+v, error %v", tx, err)
	}
	account, height, err := client.Account(context.Background(), ledger.Address{})
	if err != nil || height != 8 || account.Balance != math.MaxInt64 || account.Nonce != 2 {
		t.Fatalf("account = %+v, height %d, error %v", account, height, err)
	}
}

func TestRPCNotFoundClassification(t *testing.T) {
	hash := make([]byte, 32)
	for _, test := range []struct {
		data    string
		missing bool
	}{
		{fmt.Sprintf("tx (%X) not found", hash), true},
		{"transaction indexing is disabled", false},
		{"database not found", false},
	} {
		client := rpcServer(t, func(rpctypes.RPCRequest) (any, *rpctypes.RPCError) {
			return nil, &rpctypes.RPCError{Code: -32603, Message: "Internal error", Data: test.data}
		})
		_, err := client.Tx(context.Background(), hash)
		if err == nil || errors.Is(err, ErrNotFound) != test.missing {
			t.Fatalf("%q: %v", test.data, err)
		}
	}
}

func TestEmptyTransactionBytesEncodeAsBase64(t *testing.T) {
	client := rpcServer(t, func(req rpctypes.RPCRequest) (any, *rpctypes.RPCError) {
		if req.Method != "tx" {
			t.Errorf("unexpected method %s", req.Method)
		}
		return ctypes.ResultTx{Height: 7, TxResult: abci.ExecTxResult{Code: 1}}, nil
	})
	tx, err := client.Transaction(context.Background(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(tx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"bytes":""`) {
		t.Fatalf("empty transaction bytes should be a base64 string: %s", data)
	}
}

func TestRPCBroadcast(t *testing.T) {
	data := testTransaction(t)
	for _, test := range []struct {
		check, execute uint32
		height         int64
		want           uint32
	}{{0, 0, 9, 0}, {7, 0, 0, 7}, {0, 6, 9, 6}} {
		client := rpcServer(t, func(req rpctypes.RPCRequest) (any, *rpctypes.RPCError) {
			if req.Method != "broadcast_tx_commit" {
				t.Fatalf("method %s", req.Method)
			}
			var params struct {
				Tx []byte `json:"tx"`
			}
			if err := cmtjson.Unmarshal(req.Params, &params); err != nil || !slices.Equal(params.Tx, data) {
				t.Fatalf("signed payload changed: %s, %v", req.Params, err)
			}
			return ctypes.ResultBroadcastTxCommit{CheckTx: abci.ResponseCheckTx{Code: test.check}, TxResult: abci.ExecTxResult{Code: test.execute}, Height: test.height}, nil
		})
		result, err := client.Broadcast(context.Background(), data)
		if err != nil || result.Code != test.want || result.Height != test.height || result.Hash != hex.EncodeToString(types.Tx(data).Hash()) {
			t.Fatalf("broadcast = %+v, error %v", result, err)
		}
	}
}

func TestRPCIndexReadiness(t *testing.T) {
	for _, count := range []int{0, 1} {
		client := rpcServer(t, func(req rpctypes.RPCRequest) (any, *rpctypes.RPCError) {
			switch req.Method {
			case "block_search":
				return ctypes.ResultBlockSearch{Blocks: []*ctypes.ResultBlock{{Block: &types.Block{Header: types.Header{Height: 9}, Data: types.Data{Txs: types.Txs{[]byte{1}}}}}}, TotalCount: 1}, nil
			case "tx_search":
				return ctypes.ResultTxSearch{TotalCount: count, Txs: []*ctypes.ResultTx{}}, nil
			default:
				t.Errorf("unexpected %s", req.Method)
				return nil, nil
			}
		})
		height, err := client.IndexedHeight(context.Background(), 10)
		if count == 0 && !errors.Is(err, ErrIndexNotReady) || count == 1 && (err != nil || height != 9) {
			t.Fatalf("count %d: height %d, error %v", count, height, err)
		}
	}
}

func TestRPCTransferPageBoundary(t *testing.T) {
	client := rpcServer(t, func(req rpctypes.RPCRequest) (any, *rpctypes.RPCError) {
		var params struct {
			Page    int    `json:"page"`
			PerPage int    `json:"per_page"`
			Query   string `json:"query"`
			Order   string `json:"order_by"`
		}
		if err := cmtjson.Unmarshal(req.Params, &params); err != nil {
			t.Fatal(err)
		}
		if req.Method != "tx_search" || params.PerPage != 100 || params.Order != "desc" || !strings.Contains(params.Query, "tx.height <= 9") || !strings.Contains(params.Query, "transfer.sender") {
			t.Errorf("unexpected request: %s", req.Params)
		}
		items := make([]*ctypes.ResultTx, 0)
		for i := (params.Page - 1) * 100; i < min(params.Page*100, 103); i++ {
			items = append(items, &ctypes.ResultTx{Height: 9, Index: uint32(102 - i), Tx: []byte{1}})
		}
		return ctypes.ResultTxSearch{Txs: items, TotalCount: 103}, nil
	})
	items, err := client.Transfers(context.Background(), ledger.Address{1}, "sender", 9, 99, 4)
	if err != nil || len(items) != 4 {
		t.Fatalf("items %v, error %v", items, err)
	}
	for i, item := range items {
		if item.Index != uint32(3-i) {
			t.Fatalf("item %d: %+v", i, item)
		}
	}
}
