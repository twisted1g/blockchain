package posclient_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/twisted1g/blockchain/internal/httpapi"
	"github.com/twisted1g/blockchain/internal/nodeapi"
	"github.com/twisted1g/blockchain/internal/posclient"
	"github.com/twisted1g/blockchain/internal/posnode"
)

func TestTopologyShowsLiveConnectionsConsensusAndOfflineNode(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	home := filepath.Join(t.TempDir(), "network")
	if err := posnode.InitTestnet(home, posnode.TestnetOptions{Count: 4, P2PPort: 27656, RPCPort: 8081}); err != nil {
		t.Fatal(err)
	}
	var nodes []*posnode.Node
	var targets []string
	var restartConfig posnode.Config
	for i := range 4 {
		name := fmt.Sprintf("node%d", i)
		config, err := posnode.LoadConfig(filepath.Join(home, name))
		if err != nil {
			t.Fatal(err)
		}
		config.Listen = "/ip4/127.0.0.1/tcp/0"
		config.RPCListen = "127.0.0.1:0"
		config.Bootstrap = nil
		node, err := posnode.NewNode(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { node.Close() })
		if err := node.Start(); err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, node)
		targets = append(targets, name+"="+node.RPCAddress())
		if i == 0 {
			restartConfig = config
			restartConfig.RPCListen = strings.TrimPrefix(node.RPCAddress(), "http://")
		}
	}
	for i, node := range nodes {
		for _, neighbor := range nodes[i+1:] {
			if err := node.Connect(ctx, neighbor.Addresses()[0]); err != nil {
				t.Fatal(err)
			}
		}
	}
	primary, err := posclient.New(nodes[0].RPCAddress())
	if err != nil {
		t.Fatal(err)
	}
	backend, err := posclient.NewNetwork(primary, targets)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(httpapi.New(backend, 3*time.Second, nil))
	defer api.Close()
	waitForTopology := func(links int) nodeapi.Topology {
		t.Helper()
		for {
			var snapshot nodeapi.Topology
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, api.URL+"/api/v1/topology", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := api.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			err = json.NewDecoder(resp.Body).Decode(&snapshot)
			resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusOK || len(snapshot.Nodes) != 4 {
				t.Fatalf("bad topology: HTTP %d, %+v, error %v", resp.StatusCode, snapshot, err)
			}
			if len(snapshot.Links) == links && snapshot.Nodes[1].State != nil && snapshot.Nodes[1].State.Height > 0 {
				return snapshot
			}
			select {
			case <-ctx.Done():
				t.Fatalf("expected %d links and a confirmed block: %+v", links, snapshot)
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	full := waitForTopology(6)
	for i, node := range full.Nodes {
		state := node.State
		if node.Name != fmt.Sprintf("node%d", i) || state == nil || len(state.ActivePeers) != 3 ||
			state.ConsensusHeight != state.Height+1 || state.Step < 1 || state.Step > 4 ||
			state.VotingPower != 1000 || state.TotalPower != 4000 || state.Quorum != 2667 ||
			len(state.ValidatorID) != 40 || len(state.Proposer) != 40 || len(state.AppHash) != 64 {
			t.Fatalf("invalid diagnostics for %s: %+v", node.Name, state)
		}
	}
	if err := nodes[0].Close(); err != nil {
		t.Fatal(err)
	}
	partial := waitForTopology(3)
	if partial.Nodes[0].State != nil {
		t.Fatal("stopped primary node still reports diagnostics")
	}
	for _, edge := range partial.Links {
		if edge.From == "node0" || edge.To == "node0" {
			t.Fatalf("stale connection to stopped primary node: %+v", edge)
		}
	}
	for _, node := range nodes[1:] {
		restartConfig.Bootstrap = append(restartConfig.Bootstrap, node.Addresses()[0])
	}
	restarted, err := posnode.NewNode(ctx, restartConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if err := restarted.Start(); err != nil {
		t.Fatal(err)
	}
	restored := waitForTopology(6)
	if state := restored.Nodes[0].State; state == nil || state.PeerID != full.Nodes[0].State.PeerID || state.Height < full.Nodes[0].State.Height {
		t.Fatalf("node did not rejoin with its previous identity and chain: %+v", state)
	}
}
