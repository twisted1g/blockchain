package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"

	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/rpcclient"
)

type smokeRecord struct {
	Sender           string `json:"sender"`
	Recipient        string `json:"recipient"`
	Hash             string `json:"hash"`
	Balance          string `json:"balance"`
	Nonce            string `json:"nonce"`
	RecipientBalance string `json:"recipient_balance"`
}

func TestTestnetAPI(t *testing.T) {
	mode := os.Getenv("BC_API_SMOKE_MODE")
	if mode == "" {
		t.Skip("BC_API_SMOKE_MODE is not set")
	}
	if mode != "send" && mode != "verify" {
		t.Fatal("BC_API_SMOKE_MODE must be send or verify")
	}
	endpoint := os.Getenv("BC_API_URL")
	if endpoint == "" {
		t.Fatal("BC_API_URL is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 25 * time.Second}
	call := func(method, path string, body any) (int, []byte, error) {
		var data []byte
		if body != nil {
			var err error
			data, err = json.Marshal(body)
			if err != nil {
				return 0, nil, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint+path, bytes.NewReader(data))
		if err != nil {
			return 0, nil, err
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer res.Body.Close()
		data, err = io.ReadAll(res.Body)
		return res.StatusCode, data, err
	}
	get := func(path string, target any) {
		t.Helper()
		code, data, err := call("GET", path, nil)
		if err != nil || code != 200 {
			t.Fatalf("GET %s: %d %s, error %v", path, code, data, err)
		}
		if err := json.Unmarshal(data, target); err != nil {
			t.Fatal(err)
		}
	}
	var status rpcclient.Status
	get("/api/v1/status", &status)
	if status.Height == 0 || status.CatchingUp {
		t.Fatalf("node not ready: %+v", status)
	}
	recordPath := "/wallet/.smoke/api-transfer.json"
	var record smokeRecord
	if mode == "send" {
		keyData, err := os.ReadFile("/wallet/sender.key")
		if err != nil {
			t.Fatalf("sender key: %v", err)
		}
		publicKey, key, err := ledger.DecodeWalletKey(keyData)
		if err != nil {
			t.Fatalf("sender key: %v", err)
		}
		record.Sender = ledger.AddressFromPublicKey([mldsa65.PublicKeySize]byte(publicKey.Bytes())).String()
		keyData, err = os.ReadFile("/wallet/.smoke/recipient.key")
		if err != nil {
			t.Fatalf("recipient key: %v", err)
		}
		recipientKey, _, err := ledger.DecodeWalletKey(keyData)
		if err != nil {
			t.Fatalf("recipient key: %v", err)
		}
		recipient := ledger.AddressFromPublicKey([mldsa65.PublicKeySize]byte(recipientKey.Bytes()))
		record.Recipient = recipient.String()
		var senderAccount, recipientAccount map[string]string
		get("/api/v1/accounts/"+record.Sender, &senderAccount)
		get("/api/v1/accounts/"+record.Recipient, &recipientAccount)
		parse := func(value string) int64 {
			v, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		nonce := parse(senderAccount["nonce"])
		balance := parse(senderAccount["balance"])
		if balance < 1 {
			t.Fatal("sender is not funded")
		}
		tx := ledger.Transaction{Version: ledger.TransactionVersion, ChainID: status.ChainID, Recipient: recipient, Amount: 1, Nonce: nonce}
		if err := tx.Sign(key); err != nil {
			t.Fatal(err)
		}
		data, err := tx.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(data)
		record.Hash = hex.EncodeToString(hash[:])
		code, response, err := call("POST", "/api/v1/transactions", map[string][]byte{"bytes": data})
		if err != nil || code != 200 && code != 202 {
			t.Fatalf("broadcast: %d %s, error %v", code, response, err)
		}
		var sent map[string]any
		if err := json.Unmarshal(response, &sent); err != nil || sent["hash"] != record.Hash {
			t.Fatalf("broadcast hash: %s, error %v", response, err)
		}
		record.Balance = strconv.FormatInt(balance-1, 10)
		record.Nonce = strconv.FormatInt(nonce+1, 10)
		record.RecipientBalance = strconv.FormatInt(parse(recipientAccount["balance"])+1, 10)
		stored, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(recordPath, stored, 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		data, err := os.ReadFile(recordPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(run func() bool) {
		t.Helper()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			if run() {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal("timed out waiting for API confirmation or history")
			case <-ticker.C:
			}
		}
	}
	var confirmed transactionResponse
	wait(func() bool {
		code, data, err := call("GET", "/api/v1/transactions/"+record.Hash, nil)
		if err != nil {
			t.Fatal(err)
		}
		if code == 404 {
			return false
		}
		if code != 200 {
			t.Fatalf("transaction: %d %s", code, data)
		}
		if err := json.Unmarshal(data, &confirmed); err != nil {
			t.Fatal(err)
		}
		if confirmed.Status != "confirmed" || confirmed.Code != 0 {
			t.Fatalf("transaction failed: %s", data)
		}
		return true
	})
	for _, account := range []struct{ address, balance, nonce string }{{record.Sender, record.Balance, record.Nonce}, {record.Recipient, record.RecipientBalance, "0"}} {
		var result map[string]string
		get("/api/v1/accounts/"+account.address, &result)
		if result["balance"] != account.balance || result["nonce"] != account.nonce {
			t.Fatalf("account %s: %v", account.address, result)
		}
		wait(func() bool {
			path := "/api/v1/accounts/" + account.address + "/transactions?limit=1"
			for page := 0; page < 10; page++ {
				code, data, err := call("GET", path, nil)
				if err != nil {
					t.Fatal(err)
				}
				if code == 503 {
					return false
				}
				if code != 200 {
					t.Fatalf("history: %d %s", code, data)
				}
				var result struct {
					Items []transactionResponse `json:"items"`
					Next  string                `json:"next_cursor"`
				}
				if err := json.Unmarshal(data, &result); err != nil {
					t.Fatal(err)
				}
				for _, tx := range result.Items {
					if tx.Hash == record.Hash {
						return true
					}
				}
				if result.Next == "" {
					return false
				}
				path = "/api/v1/accounts/" + account.address + "/transactions?limit=1&cursor=" + url.QueryEscape(result.Next)
			}
			return false
		})
	}
	var block rpcclient.Block
	get(fmt.Sprintf("/api/v1/blocks/%d", confirmed.Height), &block)
	found := false
	for _, tx := range block.Transactions {
		if tx.Hash == record.Hash {
			found = true
		}
	}
	if !found {
		t.Fatal("transaction is missing from its block")
	}
	t.Logf("API transfer %s verified (%s)", record.Hash, mode)
}
