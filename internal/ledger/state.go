package ledger

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"maps"
	"math"
	"slices"
)

type Account struct {
	Balance int64 `json:"balance"`
	Nonce   int64 `json:"nonce"` // nonce required on the next outgoing transfer
}

// State is a snapshot of accounts with nonnegative balances and nonces.
type State map[Address]Account

type Code uint32

const (
	CodeOK Code = iota
	CodeInvalidFormat
	CodeWrongChain
	CodeInvalidSignature
	CodeInvalidAmount
	CodeSelfTransfer
	CodeInvalidNonce
	CodeInsufficientFunds
	CodeOverflow
)

func (code Code) String() string {
	switch code {
	case CodeOK:
		return "ok"
	case CodeInvalidFormat:
		return "invalid transaction format"
	case CodeWrongChain:
		return "wrong chain ID"
	case CodeInvalidSignature:
		return "invalid signature"
	case CodeInvalidAmount:
		return "amount must be positive"
	case CodeSelfTransfer:
		return "sender and recipient must differ"
	case CodeInvalidNonce:
		return "incorrect nonce"
	case CodeInsufficientFunds:
		return "insufficient funds"
	case CodeOverflow:
		return "account balance or nonce would overflow"
	default:
		return "unknown transaction result"
	}
}

// CheckTransfer runs the same validation as block execution against a snapshot.
func CheckTransfer(chainID string, snapshot State, data []byte) Code {
	return executeTransfer(chainID, snapshot, make(State, 2), data)
}

type BlockResult struct {
	Changes State
	Codes   []Code // one code per transaction in block order
	AppHash [sha256.Size]byte
}

// ExecuteBlock applies transactions in order without mutating the input snapshot.
// Changes contains the final values of accounts touched by successful transfers.
func ExecuteBlock(chainID string, snapshot State, transactions [][]byte) BlockResult {
	changes := make(State)
	codes := make([]Code, len(transactions))
	for i, data := range transactions {
		codes[i] = executeTransfer(chainID, snapshot, changes, data)
	}

	state := snapshot
	if len(changes) > 0 {
		state = maps.Clone(snapshot)
		maps.Copy(state, changes)
	}
	return BlockResult{Changes: changes, Codes: codes, AppHash: state.Hash()}
}

func executeTransfer(chainID string, snapshot, changes State, data []byte) Code {
	tx, err := DecodeTransaction(data)
	if err != nil {
		return CodeInvalidFormat
	}
	if tx.ChainID != chainID {
		return CodeWrongChain
	}
	signed := data[:len(data)-ed25519.SignatureSize]
	if !ed25519.Verify(tx.SenderKey[:], signed, tx.Signature[:]) {
		return CodeInvalidSignature
	}
	if tx.Amount <= 0 {
		return CodeInvalidAmount
	}
	senderAddress := AddressFromPublicKey(tx.SenderKey)
	if tx.Recipient == senderAddress {
		return CodeSelfTransfer
	}
	sender := lookupAccount(snapshot, changes, senderAddress)
	if tx.Nonce < 0 || tx.Nonce != sender.Nonce {
		return CodeInvalidNonce
	}
	if sender.Balance < tx.Amount {
		return CodeInsufficientFunds
	}
	recipient := lookupAccount(snapshot, changes, tx.Recipient)
	if sender.Nonce == math.MaxInt64 || recipient.Balance > math.MaxInt64-tx.Amount {
		return CodeOverflow
	}

	sender.Balance -= tx.Amount
	sender.Nonce++
	recipient.Balance += tx.Amount
	changes[senderAddress] = sender
	changes[tx.Recipient] = recipient
	return CodeOK
}

func lookupAccount(snapshot, changes State, address Address) Account {
	if account, ok := changes[address]; ok {
		return account
	}
	return snapshot[address]
}

// Hash computes SHA-256 over fixed-width account records sorted by address.
func (state State) Hash() [sha256.Size]byte {
	addresses := slices.Collect(maps.Keys(state))
	slices.SortFunc(addresses, func(a, b Address) int { return bytes.Compare(a[:], b[:]) })

	digest := sha256.New()
	var values [16]byte
	for _, address := range addresses {
		account := state[address]
		binary.BigEndian.PutUint64(values[:8], uint64(account.Balance))
		binary.BigEndian.PutUint64(values[8:], uint64(account.Nonce))
		digest.Write(address[:])
		digest.Write(values[:])
	}
	var result [sha256.Size]byte
	copy(result[:], digest.Sum(nil))
	return result
}
