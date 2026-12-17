package posclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/twisted1g/blockchain/internal/nodeapi"
	"github.com/twisted1g/blockchain/internal/posnode"
)

type topologyTarget struct {
	name string
	rpc  *posnode.Client
}

type NetworkClient struct {
	*Client
	targets []topologyTarget
}

// NewNetwork adds read-only topology monitoring to the primary wallet backend.
func NewNetwork(primary *Client, endpoints []string) (*NetworkClient, error) {
	client := &NetworkClient{Client: primary}
	if len(endpoints) == 0 {
		client.targets = []topologyTarget{{name: "local", rpc: primary.rpc}}
		return client, nil
	}
	if len(endpoints) > 32 {
		return nil, errors.New("topology supports up to 32 monitored nodes")
	}
	names := make(map[string]bool)
	for _, endpoint := range endpoints {
		name, address, ok := strings.Cut(endpoint, "=")
		name, address = strings.TrimSpace(name), strings.TrimSpace(address)
		if !ok || name == "" || len(name) > 48 || names[name] {
			return nil, fmt.Errorf("expected a unique topology node name (up to 48 bytes) in %q", endpoint)
		}
		target, err := New(address)
		if err != nil {
			return nil, fmt.Errorf("topology node %s: %w", name, err)
		}
		names[name] = true
		client.targets = append(client.targets, topologyTarget{name: name, rpc: target.rpc})
	}
	return client, nil
}

func (c *NetworkClient) Topology(ctx context.Context) (nodeapi.Topology, error) {
	poll, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	result := nodeapi.Topology{
		Nodes: make([]nodeapi.TopologyNode, len(c.targets)),
		Links: []nodeapi.TopologyLink{},
	}
	var wg sync.WaitGroup
	for i, target := range c.targets {
		result.Nodes[i].Name = target.name
		wg.Go(func() {
			var state nodeapi.NodeDiagnostics
			code, err := target.rpc.Request(poll, http.MethodGet, "/diagnostics", nil, &state)
			if _, hashErr := nodeapi.ParseTxHash(state.NetworkID); err == nil && code == http.StatusOK && hashErr == nil && state.PeerID != "" {
				result.Nodes[i].State = &state
			}
		})
	}
	wg.Wait()
	for i, from := range result.Nodes {
		if from.State == nil {
			continue
		}
		for _, to := range result.Nodes[i+1:] {
			if to.State != nil && from.State.NetworkID == to.State.NetworkID &&
				from.State.PeerID != to.State.PeerID &&
				slices.Contains(from.State.ActivePeers, to.State.PeerID) &&
				slices.Contains(to.State.ActivePeers, from.State.PeerID) {
				result.Links = append(result.Links, nodeapi.TopologyLink{From: from.Name, To: to.Name})
			}
		}
	}
	return result, ctx.Err()
}
