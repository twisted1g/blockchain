package posnode

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	libcrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"

	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/pos"
)

func testConfigs(t *testing.T, count int) ([]Config, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "network")
	if err := InitTestnet(root, TestnetOptions{Count: count, P2PPort: 27656, RPCPort: 8081, Reserve: 2}); err != nil {
		t.Fatal(err)
	}
	var configs []Config
	for i := 0; i < count; i++ {
		c, err := LoadConfig(filepath.Join(root, "node"+strconv.Itoa(i)))
		if err != nil {
			t.Fatal(err)
		}
		c.Listen = "/ip4/127.0.0.1/tcp/0"
		c.RPCListen = "127.0.0.1:0"
		c.Bootstrap = nil
		c.BlockIntervalMS = 100
		configs = append(configs, c)
	}
	return configs, root
}

func startNode(t *testing.T, c Config) *Node {
	t.Helper()
	node, err := NewNode(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { node.Close() })
	if err := node.Start(); err != nil {
		t.Fatal(err)
	}
	return node
}

func waitHeight(t *testing.T, node *Node, height int64) {
	t.Helper()
	deadline := time.NewTimer(25 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()
	for {
		state, _, err := node.store.View()
		if err != nil {
			t.Fatal(err)
		}
		if state.Height() >= height {
			return
		}
		select {
		case <-deadline.C:
			status, _ := node.status()
			t.Fatalf("height %d not reached; status=%+v", height, status)
		case <-node.done:
			node.errMu.Lock()
			err := node.err
			node.errMu.Unlock()
			t.Fatalf("node stopped: %v", err)
		case <-ticker.C:
		}
	}
}

func signedTransfer(t *testing.T, node *Node, keyPath string, to ledger.Address, amount int64) []byte {
	t.Helper()
	key, err := ReadWallet(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	state, _, err := node.store.View()
	if err != nil {
		t.Fatal(err)
	}
	owner := ledger.AddressFromPublicKey([mldsa65.PublicKeySize]byte(key.Public().(*mldsa65.PublicKey).Bytes()))
	tx := ledger.Transaction{Version: 2, ChainID: state.ChainID(), Recipient: to, Amount: amount, Nonce: state.Account(owner).Nonce}
	if err := tx.Sign(key); err != nil {
		t.Fatal(err)
	}
	data, err := tx.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func submitAndWait(t *testing.T, node *Node, data []byte) TransactionResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := NewClient(node.RPCAddress())
	result, err := client.Submit(ctx, data)
	if err != nil || result.Code != 0 {
		t.Fatalf("submit: %+v %v", result, err)
	}
	if result.Height == 0 {
		result, err = client.WaitTransaction(ctx, result.Hash)
	}
	if err != nil || result.Code != 0 {
		t.Fatalf("confirmation: %+v %v", result, err)
	}
	return result
}

func TestSingleNodeRPCAndProof(t *testing.T) {
	configs, _ := testConfigs(t, 1)
	node := startNode(t, configs[0])
	waitHeight(t, node, 1)
	data := signedTransfer(t, node, filepath.Join(configs[0].Home, "wallet.key"), ledger.Address{7}, 10)
	result := submitAndWait(t, node, data)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := NewClient(node.RPCAddress())
	account, err := client.Account(ctx, ledger.Address{7}.String())
	if err != nil || account.Balance != 10 {
		t.Fatal("wrong recipient balance", account, err)
	}
	var proof ProofResponse
	_, err = client.Request(ctx, "GET", "/blocks/"+strconv.FormatInt(result.Height, 10)+"/proof/"+strconv.FormatUint(uint64(result.Index), 10), nil, &proof)
	if err != nil {
		t.Fatal(err)
	}
	header, err := pos.ParseHeader(proof.Header)
	if err != nil {
		t.Fatal(err)
	}
	inclusion, err := pos.ParseTransactionProof(proof.Proof)
	if err != nil || !inclusion.Verify(header.TxRoot, header.TxCount, proof.Transaction) {
		t.Fatal("invalid RPC inclusion proof", err)
	}
	proof.Transaction[0] ^= 1
	if inclusion.Verify(header.TxRoot, header.TxCount, proof.Transaction) {
		t.Fatal("accepted modified transaction")
	}
	repeated, err := client.Submit(ctx, data)
	if err != nil || repeated.Height != result.Height || repeated.Status != "confirmed" {
		t.Fatal("resubmission was not idempotent", repeated, err)
	}
}

func TestFourNodesGossipJoinStakeAndRestart(t *testing.T) {
	configs, root := testConfigs(t, 4)
	nodes := make([]*Node, 4)
	for i, c := range configs {
		nodes[i] = startNode(t, c)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	for i := range nodes {
		for j := i + 1; j < len(nodes); j++ {
			if err := nodes[i].Connect(ctx, nodes[j].Addresses()[0]); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, node := range nodes {
		waitHeight(t, node, 2)
	}
	data := signedTransfer(t, nodes[0], filepath.Join(configs[0].Home, "wallet.key"), ledger.Address{9}, 10)
	result := submitAndWait(t, nodes[3], data)
	var expected pos.Hash
	for i, node := range nodes {
		waitHeight(t, node, result.Height)
		block, err := node.store.Block(ctx, result.Height)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := block.Block.Header.ID()
		if i == 0 {
			expected = id
		} else if id != expected {
			t.Fatal("nodes committed different blocks")
		}
	}
	joinHome := filepath.Join(t.TempDir(), "join")
	if err := InitNode(joinHome, filepath.Join(root, "genesis.json"), "/ip4/127.0.0.1/tcp/0", "127.0.0.1:0", []string{nodes[0].Addresses()[0]}); err != nil {
		t.Fatal(err)
	}
	joinConfig, err := LoadConfig(joinHome)
	if err != nil {
		t.Fatal(err)
	}
	joinConfig.BlockIntervalMS = 100
	joining := startNode(t, joinConfig)
	waitHeight(t, joining, result.Height+1)
	ownerKey, err := ReadWallet(filepath.Join(joinHome, "wallet.key"))
	if err != nil {
		t.Fatal(err)
	}
	owner := ledger.AddressFromPublicKey([mldsa65.PublicKeySize]byte(ownerKey.Public().(*mldsa65.PublicKey).Bytes()))
	funding := signedTransfer(t, nodes[0], filepath.Join(configs[0].Home, "wallet.key"), owner, 3500)
	funded := submitAndWait(t, nodes[1], funding)
	waitHeight(t, joining, funded.Height)
	validator, err := ReadValidator(filepath.Join(joinHome, "validator.key"))
	if err != nil {
		t.Fatal(err)
	}
	state, _, _ := joining.store.View()
	bond := pos.StakeTransaction{ChainID: state.ChainID(), Kind: pos.Bond, Amount: 3000, Nonce: 0}
	if err := bond.Sign(state.NetworkID(), ownerKey, validator); err != nil {
		t.Fatal(err)
	}
	bondBytes, _ := bond.MarshalBinary()
	bonded := submitAndWait(t, joining, bondBytes)
	for _, node := range append(nodes, joining) {
		waitHeight(t, node, bonded.Height+3)
	}
	public := pos.PublicKey(validator.Public().(*mldsa65.PublicKey).Bytes())
	id := pos.IDFromPublicKey(public)
	activeBlock, err := nodes[1].store.Block(ctx, bonded.Height+2)
	if err != nil {
		t.Fatal(err)
	}
	included := false
	for _, entry := range activeBlock.Certificate.Entries {
		if entry.ValidatorID == id {
			included = true
		}
	}
	if !included {
		t.Fatal("new validator's required vote was not relayed through its only bootstrap peer")
	}
	state, _, _ = joining.store.View()
	unbond := pos.StakeTransaction{ChainID: state.ChainID(), Kind: pos.Unbond, ValidatorKey: public, Amount: 3000, Nonce: 1}
	if err := unbond.Sign(state.NetworkID(), ownerKey, nil); err != nil {
		t.Fatal(err)
	}
	withdrawal, _ := unbond.MarshalBinary()
	withdrawn := submitAndWait(t, nodes[2], withdrawal)
	for _, node := range append(nodes, joining) {
		waitHeight(t, node, withdrawn.Height+2)
	}
	state, _, _ = joining.store.View()
	if state.Registry()[id].ActiveStake != 0 || state.Account(owner).Balance != 3500 {
		t.Fatal("full withdrawal failed", state.Registry()[id], state.Account(owner))
	}
	before, _, _ := nodes[0].store.View()
	oldID := nodes[3].transport.host.ID()
	nodes[3].Close()
	waitHeight(t, nodes[0], before.Height()+1)
	restartConfig := configs[3]
	for _, node := range nodes[:3] {
		restartConfig.Bootstrap = append(restartConfig.Bootstrap, node.Addresses()[0])
	}
	restarted := startNode(t, restartConfig)
	if restarted.transport.host.ID() != oldID {
		t.Fatal("restart changed persistent network identity")
	}
	latest, _, _ := nodes[0].store.View()
	waitHeight(t, restarted, latest.Height())
	reference, err := nodes[0].store.Block(ctx, latest.Height())
	if err != nil {
		t.Fatal(err)
	}
	caught, err := restarted.store.Block(ctx, latest.Height())
	if err != nil {
		t.Fatal(err)
	}
	if reference.Block.Header.AppHash != caught.Block.Header.AppHash {
		t.Fatal("restart did not catch up through composition changes")
	}
}

func TestTransportRejectsNetworkPeerAndVersionMismatch(t *testing.T) {
	configs, _ := testConfigs(t, 2)
	a := startNode(t, configs[0])
	b := startNode(t, configs[1])
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	fake, _, err := libcrypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	fakeID, _ := peer.IDFromPrivateKey(fake)
	address := b.Addresses()[0]
	wrong := address[:strings.LastIndex(address, "/p2p/")+5] + fakeID.String()
	if err := a.Connect(ctx, wrong); err == nil {
		t.Fatal("authenticated a different peer ID")
	}
	if err := a.transport.host.Connect(ctx, peer.AddrInfo{ID: b.transport.host.ID(), Addrs: b.transport.host.Addrs()}); err != nil {
		t.Fatal(err)
	}
	stream, err := a.transport.host.NewStream(ctx, b.transport.host.ID(), protocol.ID(protocolName))
	if err != nil {
		t.Fatal(err)
	}
	state, _, _ := a.store.View()
	networkID := state.NetworkID()
	hello := append([]byte{2}, networkID[:]...)
	stream.SetDeadline(time.Now().Add(time.Second))
	stream.Write(hello)
	var answer [33]byte
	if _, err := io.ReadFull(stream, answer[:]); err == nil {
		t.Fatal("accepted another protocol version")
	}
	stream.Close()
	otherConfigs, _ := testConfigs(t, 1)
	other := startNode(t, otherConfigs[0])
	if err := a.Connect(ctx, other.Addresses()[0]); err == nil {
		t.Fatal("accepted a different genesis network")
	}
	if len(other.transport.peers()) != 0 {
		t.Fatal("foreign network entered the verified peer set")
	}
}

func TestKeyRolesAndFreshInitialization(t *testing.T) {
	configs, root := testConfigs(t, 1)
	if _, err := ReadValidator(filepath.Join(configs[0].Home, "wallet.key")); err == nil {
		t.Fatal("wallet key accepted as a validator key")
	}
	if _, err := ReadWallet(filepath.Join(configs[0].Home, "validator.key")); err == nil {
		t.Fatal("validator key accepted as a wallet key")
	}
	if err := InitTestnet(root, TestnetOptions{Count: 1, P2PPort: 27656, RPCPort: 8081}); err == nil {
		t.Fatal("initializer overwrote existing keys")
	}
	key, err := ReadValidator(filepath.Join(configs[0].Home, "validator.key"))
	if err != nil {
		t.Fatal(err)
	}
	public := pos.PublicKey(key.Public().(*mldsa65.PublicKey).Bytes())
	if len(hex.EncodeToString(public[:])) != 3904 {
		t.Fatal("wrong validator key format")
	}
}
