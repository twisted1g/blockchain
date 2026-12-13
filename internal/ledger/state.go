package ledger

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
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

var codeMessages = [...]string{
	CodeOK:                "ok",
	CodeInvalidFormat:     "invalid transaction format",
	CodeWrongChain:        "wrong chain ID",
	CodeInvalidSignature:  "invalid signature",
	CodeInvalidAmount:     "amount must be positive",
	CodeSelfTransfer:      "sender and recipient must differ",
	CodeInvalidNonce:      "incorrect nonce",
	CodeInsufficientFunds: "insufficient funds",
	CodeOverflow:          "account balance or nonce would overflow",
}

func (code Code) String() string {
	if code >= Code(len(codeMessages)) {
		return "unknown transaction result"
	}
	return codeMessages[code]
}

// CheckTransfer runs the same validation as block execution against a snapshot.
func CheckTransfer(chainID string, snapshot State, data []byte) Code {
	return executeTransfer(chainID, snapshot, nil, data)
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

	return BlockResult{
		Changes: changes,
		Codes:   codes,
		AppHash: snapshot.hashWithChanges(changes),
	}
}

// A nil changes map makes this a read-only check.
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
	if changes == nil {
		return CodeOK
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
	return state.hashWithChanges(nil)
}

func (state State) hashWithChanges(changes State) [sha256.Size]byte {
	addresses := make([]Address, 0, len(state))
	for address := range state {
		addresses = append(addresses, address)
	}
	for address := range changes {
		if _, exists := state[address]; !exists {
			addresses = append(addresses, address)
		}
	}
	slices.SortFunc(addresses, func(a, b Address) int {
		return bytes.Compare(a[:], b[:])
	})

	digest := sha256.New()
	var values [16]byte
	for _, address := range addresses {
		account := lookupAccount(state, changes, address)
		binary.BigEndian.PutUint64(values[:8], uint64(account.Balance))
		binary.BigEndian.PutUint64(values[8:], uint64(account.Nonce))
		digest.Write(address[:])
		digest.Write(values[:])
	}
	return [sha256.Size]byte(digest.Sum(nil))
}
