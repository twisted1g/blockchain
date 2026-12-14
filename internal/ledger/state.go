package ledger

import (
	"bytes"
	"crypto/sha3"
	"encoding/binary"
	"math"
	"slices"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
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
	return executeTransfer(chainID, snapshot, nil, data).Code
}

// TransferResult includes the participants only when the transfer succeeds.
type TransferResult struct {
	Code      Code
	Sender    Address
	Recipient Address
}

type BlockResult struct {
	Changes   State
	Transfers []TransferResult // one result per transaction in block order
}

// ExecuteBlock applies transactions in order without mutating the input snapshot.
// Changes contains the final values of accounts touched by successful transfers.
func ExecuteBlock(chainID string, snapshot State, transactions [][]byte) BlockResult {
	result := BlockResult{
		Changes:   make(State),
		Transfers: make([]TransferResult, len(transactions)),
	}
	for i, data := range transactions {
		result.Transfers[i] = executeTransfer(chainID, snapshot, result.Changes, data)
	}
	return result
}

// A nil changes map makes this a read-only check.
func executeTransfer(chainID string, snapshot, changes State, data []byte) TransferResult {
	tx, err := DecodeTransaction(data)
	if err != nil {
		return TransferResult{Code: CodeInvalidFormat}
	}
	if tx.ChainID != chainID {
		return TransferResult{Code: CodeWrongChain}
	}
	signed := data[:len(data)-mldsa65.SignatureSize]
	var publicKey mldsa65.PublicKey
	publicKey.Unpack(&tx.SenderKey)
	if !mldsa65.Verify(&publicKey, signed, nil, tx.Signature[:]) {
		return TransferResult{Code: CodeInvalidSignature}
	}
	if tx.Amount <= 0 {
		return TransferResult{Code: CodeInvalidAmount}
	}
	senderAddress := AddressFromPublicKey(tx.SenderKey)
	if tx.Recipient == senderAddress {
		return TransferResult{Code: CodeSelfTransfer}
	}
	sender := snapshot.AccountWithChanges(senderAddress, changes)
	if tx.Nonce < 0 || tx.Nonce != sender.Nonce {
		return TransferResult{Code: CodeInvalidNonce}
	}
	if sender.Balance < tx.Amount {
		return TransferResult{Code: CodeInsufficientFunds}
	}
	recipient := snapshot.AccountWithChanges(tx.Recipient, changes)
	if sender.Nonce == math.MaxInt64 || recipient.Balance > math.MaxInt64-tx.Amount {
		return TransferResult{Code: CodeOverflow}
	}
	if changes != nil {
		sender.Balance -= tx.Amount
		sender.Nonce++
		recipient.Balance += tx.Amount
		changes[senderAddress] = sender
		changes[tx.Recipient] = recipient
	}
	return TransferResult{Code: CodeOK, Sender: senderAddress, Recipient: tx.Recipient}
}

// AccountWithChanges reads an account from the overlay before consulting the snapshot.
func (state State) AccountWithChanges(address Address, changes State) Account {
	if account, ok := changes[address]; ok {
		return account
	}
	return state[address]
}

// Hash computes SHA3-256 over fixed-width account records sorted by address.
func (state State) Hash() [32]byte {
	return state.HashWithChanges(nil)
}

// HashWithChanges hashes the account state after overlaying changes.
func (state State) HashWithChanges(changes State) [32]byte {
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

	digest := sha3.New256()
	var values [16]byte
	for _, address := range addresses {
		account := state.AccountWithChanges(address, changes)
		binary.BigEndian.PutUint64(values[:8], uint64(account.Balance))
		binary.BigEndian.PutUint64(values[8:], uint64(account.Nonce))
		digest.Write(address[:])
		digest.Write(values[:])
	}
	return [32]byte(digest.Sum(nil))
}
