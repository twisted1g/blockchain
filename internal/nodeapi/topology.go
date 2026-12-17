package nodeapi

import "context"

type TopologyBackend interface {
	Topology(context.Context) (Topology, error)
}

type Topology struct {
	Nodes []TopologyNode `json:"nodes"`
	Links []TopologyLink `json:"links"`
}

type TopologyNode struct {
	Name  string           `json:"name"`
	State *NodeDiagnostics `json:"state"`
}

type TopologyLink struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type NodeDiagnostics struct {
	NetworkID       string   `json:"network_id"`
	PeerID          string   `json:"peer_id"`
	ActivePeers     []string `json:"active_peers"`
	Height          int64    `json:"height,string"`
	TipID           string   `json:"tip_id"`
	AppHash         string   `json:"app_hash"`
	CatchingUp      bool     `json:"catching_up"`
	ConsensusHeight int64    `json:"consensus_height,string"`
	Round           uint32   `json:"round"`
	Step            uint8    `json:"step"`
	ValidatorID     string   `json:"validator_id,omitempty"`
	VotingPower     int64    `json:"voting_power,string"`
	TotalPower      int64    `json:"total_power,string"`
	Quorum          int64    `json:"quorum,string"`
	Proposer        string   `json:"proposer"`
	Proposal        string   `json:"proposal,omitempty"`
	PrevotePower    int64    `json:"prevote_power,string"`
	PrecommitPower  int64    `json:"precommit_power,string"`
}
