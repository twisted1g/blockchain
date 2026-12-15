package posnode

import "github.com/twisted1g/blockchain/internal/pos"

type Status struct {
	Version         uint8             `json:"version"`
	ChainID         string            `json:"chain_id"`
	NetworkID       string            `json:"network_id"`
	PeerID          string            `json:"peer_id"`
	Addresses       []string          `json:"addresses"`
	Height          int64             `json:"height,string"`
	Reserve         int64             `json:"reserve,string"`
	Supply          int64             `json:"supply,string"`
	AppHash         string            `json:"app_hash"`
	TipID           string            `json:"tip_id"`
	ConsensusHeight int64             `json:"consensus_height,string"`
	Round           uint32            `json:"round"`
	Step            pos.ConsensusStep `json:"step"`
	Peers           int               `json:"peers"`
	CatchingUp      bool              `json:"catching_up"`
}

type AccountResponse struct {
	Address string `json:"address"`
	Balance int64  `json:"balance,string"`
	Nonce   int64  `json:"nonce,string"`
	Height  int64  `json:"height,string"`
}

type TransactionResponse struct {
	Hash   string `json:"hash"`
	Status string `json:"status"`
	Height int64  `json:"height,string"`
	Index  uint32 `json:"index"`
	Code   uint32 `json:"code"`
	Log    string `json:"log"`
	Bytes  []byte `json:"bytes,omitempty"`
}

type ValidatorInfo struct {
	ID               string `json:"id"`
	PublicKey        string `json:"public_key"`
	Owner            string `json:"owner"`
	ActiveStake      int64  `json:"active_stake,string"`
	VotingPower      int64  `json:"voting_power,string"`
	PendingKind      uint8  `json:"pending_kind"`
	PendingAmount    int64  `json:"pending_amount,string"`
	ActivationHeight int64  `json:"activation_height,string"`
}

type ProofResponse struct {
	Header      []byte `json:"header"`
	Proof       []byte `json:"proof"`
	Transaction []byte `json:"transaction"`
}
