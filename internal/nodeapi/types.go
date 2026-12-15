// Package nodeapi defines the wallet's node contract independently of consensus.
package nodeapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/twisted1g/blockchain/internal/ledger"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrIndexNotReady = errors.New("transaction index is not ready")
)

type Backend interface {
	Status(context.Context) (Status, error)
	Account(context.Context, ledger.Address) (ledger.Account, int64, error)
	Broadcast(context.Context, []byte) (TxResult, error)
	Transaction(context.Context, []byte) (Transaction, error)
	Block(context.Context, int64) (Block, error)
	IndexedHeight(context.Context, int64) (int64, error)
	Transfers(context.Context, ledger.Address, string, int64, int, int) ([]Transaction, error)
}

type Status struct {
	ChainID        string `json:"chain_id"`
	Height         int64  `json:"height,string"`
	EarliestHeight int64  `json:"earliest_height,string"`
	CatchingUp     bool   `json:"catching_up"`
}

type StakingBackend interface {
	Staking(context.Context) (StakingState, error)
}
type StakingState struct {
	ChainID         string           `json:"chain_id"`
	NetworkID       string           `json:"network_id"`
	Height          int64            `json:"height,string"`
	EffectiveHeight int64            `json:"effective_height,string"`
	MinimumStake    int64            `json:"minimum_stake,string"`
	ActivationDelay int64            `json:"activation_delay,string"`
	Validators      []StakeValidator `json:"validators"`
}
type StakeValidator struct {
	ID               string `json:"id"`
	PublicKey        string `json:"public_key"`
	Owner            string `json:"owner"`
	ActiveStake      int64  `json:"active_stake,string"`
	VotingPower      int64  `json:"voting_power,string"`
	PendingKind      uint8  `json:"pending_kind"`
	PendingAmount    int64  `json:"pending_amount,string"`
	ActivationHeight int64  `json:"activation_height,string"`
}

type TxResult struct {
	Hash   string `json:"hash"`
	Height int64  `json:"height,string"`
	Code   uint32 `json:"code"`
	Log    string `json:"log"`
}

func (tx TxResult) Status() string {
	switch {
	case tx.Height == 0:
		return "rejected"
	case tx.Code != 0:
		return "failed"
	default:
		return "confirmed"
	}
}

type Transaction struct {
	TxResult
	Kind        string `json:"kind,omitempty"`
	ValidatorID string `json:"validator_id,omitempty"`
	Index       uint32 `json:"index"`
	Bytes       []byte `json:"bytes"`
	Sender      string `json:"sender,omitempty"`
	Recipient   string `json:"recipient,omitempty"`
	Amount      *int64 `json:"amount,omitempty,string"`
	Nonce       *int64 `json:"nonce,omitempty,string"`
}

type Block struct {
	Height       int64         `json:"height,string"`
	Hash         string        `json:"hash"`
	Time         time.Time     `json:"time"`
	Proposer     string        `json:"proposer"`
	AppHash      string        `json:"app_hash"`
	Transactions []Transaction `json:"transactions"`
}

func ParseTxHash(value string) ([]byte, error) {
	hash := make([]byte, sha256.Size)
	if len(value) != hex.EncodedLen(len(hash)) {
		return nil, errors.New("transaction hash must contain 64 hexadecimal digits")
	}
	if _, err := hex.Decode(hash, []byte(value)); err != nil {
		return nil, errors.New("transaction hash must contain 64 hexadecimal digits")
	}
	return hash, nil
}

func HashTransaction(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func DecodeTransfer(tx *Transaction) {
	if decoded, err := ledger.DecodeTransaction(tx.Bytes); err == nil {
		tx.Sender = ledger.AddressFromPublicKey(decoded.SenderKey).String()
		tx.Recipient = decoded.Recipient.String()
		tx.Amount = &decoded.Amount
		tx.Nonce = &decoded.Nonce
	}
}
