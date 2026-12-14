package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/twisted1g/blockchain/internal/posnode"
)

func TestCLIWalletStakingAndProof(t *testing.T) {
	root := filepath.Join(t.TempDir(), "testnet")
	if err := posnode.InitTestnet(root, posnode.TestnetOptions{Count: 1, P2PPort: 27656, RPCPort: 8081, Reserve: 2}); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "node0")
	config, err := posnode.LoadConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	config.Listen = "/ip4/127.0.0.1/tcp/0"
	config.RPCListen = "127.0.0.1:0"
	config.BlockIntervalMS = 50
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	node, err := posnode.NewNode(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	if err := node.Start(); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := newCLI()
		var buffer bytes.Buffer
		cmd.SetOut(&buffer)
		cmd.SetErr(&buffer)
		cmd.SetArgs(append([]string{"--rpc", node.RPCAddress(), "--timeout", "20s"}, args...))
		if err := cmd.ExecuteContext(ctx); err != nil {
			t.Fatalf("CLI %v: %s %v", args, buffer.String(), err)
		}
		return buffer.String()
	}
	recipient := strings.TrimSpace(run("keygen", "--out", filepath.Join(t.TempDir(), "recipient.key")))
	owner := strings.TrimSpace(run("address", "--key", filepath.Join(home, "wallet.key")))
	if len(recipient) != 64 || len(owner) != 64 {
		t.Fatal("key CLI did not print a wallet address")
	}
	output := run("transfer", "--key", filepath.Join(home, "wallet.key"), "--to", recipient, "--amount", "10")
	if !strings.Contains(output, "status=confirmed") {
		t.Fatal("transfer CLI did not wait for confirmation", output)
	}
	fields := strings.Fields(output)
	hash := strings.TrimPrefix(fields[0], "hash=")
	client := posnode.NewClient(node.RPCAddress())
	transaction, err := client.Transaction(ctx, hash)
	if err != nil {
		t.Fatal(err)
	}
	proof := run("proof", strconv.FormatInt(transaction.Height, 10), strconv.FormatUint(uint64(transaction.Index), 10))
	if !strings.Contains(proof, "verified=true") {
		t.Fatal("CLI did not verify proof")
	}
	var account posnode.AccountResponse
	if err := json.Unmarshal([]byte(run("balance", recipient)), &account); err != nil || account.Balance != 10 {
		t.Fatal("balance CLI returned wrong account", err)
	}
	validatorFile := filepath.Join(t.TempDir(), "validator.key")
	var validator struct {
		ID        string `json:"validator_id"`
		PublicKey string `json:"public_key"`
	}
	if err := json.Unmarshal([]byte(run("validator-keygen", "--out", validatorFile)), &validator); err != nil {
		t.Fatal(err)
	}
	run("bond", "--key", filepath.Join(home, "wallet.key"), "--validator-key", validatorFile, "--amount", "100")
	waitStake := func(active int64) {
		t.Helper()
		ticker := time.NewTicker(30 * time.Millisecond)
		defer ticker.Stop()
		for {
			var response struct {
				Items []posnode.ValidatorInfo `json:"items"`
			}
			if _, err := client.Request(ctx, "GET", "/validators", nil, &response); err != nil {
				t.Fatal(err)
			}
			for _, v := range response.Items {
				if v.ID == validator.ID && v.ActiveStake == active && v.PendingKind == 0 {
					return
				}
			}
			select {
			case <-ctx.Done():
				t.Fatal("staking activation timeout")
			case <-ticker.C:
			}
		}
	}
	waitStake(100)
	run("unbond", "--key", filepath.Join(home, "wallet.key"), "--validator-public", validator.PublicKey, "--amount", "100")
	waitStake(0)
	if !strings.Contains(run("history", owner), hash) {
		t.Fatal("history CLI lost the transfer")
	}
	if !strings.Contains(run("status"), "chain_id") {
		t.Fatal("status CLI failed")
	}
}
