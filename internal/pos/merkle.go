package pos

import (
	"crypto/sha3"
	"encoding/binary"
	"errors"
	"math/bits"
)

const MaxBlockTransactions = 128

const transactionProofHeaderSize = 9

var errInvalidTransactionProof = errors.New("invalid transaction inclusion proof")

type Hash [32]byte

// TransactionRoot hashes the transaction bytes in block order.
func TransactionRoot(transactions [][]byte) (Hash, error) {
	if len(transactions) > MaxBlockTransactions {
		return Hash{}, errors.New("too many transactions in block")
	}
	return transactionRoot(transactions), nil
}

// TransactionProof lists sibling roots from the leaf toward the block root.
type TransactionProof struct {
	Index    uint32
	Count    uint32
	Siblings []Hash
}

func BuildTransactionProof(transactions [][]byte, index uint32) (TransactionProof, error) {
	if len(transactions) > MaxBlockTransactions || index >= uint32(len(transactions)) {
		return TransactionProof{}, errInvalidTransactionProof
	}
	return TransactionProof{
		Index:    index,
		Count:    uint32(len(transactions)),
		Siblings: transactionSiblings(transactions, int(index)),
	}, nil
}

// Verify checks inclusion against the root and count from a verified block header.
func (proof TransactionProof) Verify(root Hash, transactionCount uint32, transaction []byte) bool {
	if proof.Count != transactionCount || !validProofShape(proof.Index, proof.Count, len(proof.Siblings)) {
		return false
	}
	return rootFromProof(hashLeaf(transaction), int(proof.Index), int(proof.Count), proof.Siblings) == root
}

func (proof TransactionProof) MarshalBinary() ([]byte, error) {
	if !validProofShape(proof.Index, proof.Count, len(proof.Siblings)) {
		return nil, errInvalidTransactionProof
	}
	data := binary.BigEndian.AppendUint32(nil, proof.Index)
	data = binary.BigEndian.AppendUint32(data, proof.Count)
	data = append(data, byte(len(proof.Siblings)))
	for _, sibling := range proof.Siblings {
		data = append(data, sibling[:]...)
	}
	return data, nil
}

func ParseTransactionProof(data []byte) (TransactionProof, error) {
	if len(data) < transactionProofHeaderSize {
		return TransactionProof{}, errInvalidTransactionProof
	}
	index := binary.BigEndian.Uint32(data[:4])
	count := binary.BigEndian.Uint32(data[4:8])
	siblings := int(data[8])
	if !validProofShape(index, count, siblings) || len(data) != transactionProofHeaderSize+siblings*len(Hash{}) {
		return TransactionProof{}, errInvalidTransactionProof
	}
	remaining := data[transactionProofHeaderSize:]
	proof := TransactionProof{Index: index, Count: count}
	for range siblings {
		proof.Siblings = append(proof.Siblings, Hash(remaining[:len(Hash{})]))
		remaining = remaining[len(Hash{}):]
	}
	return proof, nil
}

func transactionRoot(transactions [][]byte) Hash {
	switch len(transactions) {
	case 0:
		return sha3.Sum256(nil)
	case 1:
		return hashLeaf(transactions[0])
	default:
		split := merkleSplit(len(transactions))
		return hashBranch(transactionRoot(transactions[:split]), transactionRoot(transactions[split:]))
	}
}

func transactionSiblings(transactions [][]byte, index int) []Hash {
	if len(transactions) == 1 {
		return nil
	}
	split := merkleSplit(len(transactions))
	if index < split {
		return append(transactionSiblings(transactions[:split], index), transactionRoot(transactions[split:]))
	}
	return append(transactionSiblings(transactions[split:], index-split), transactionRoot(transactions[:split]))
}

func validProofShape(index, count uint32, siblings int) bool {
	if count > MaxBlockTransactions || index >= count {
		return false
	}
	position, subtreeSize := int(index), int(count)
	depth := 0
	for subtreeSize > 1 {
		split := merkleSplit(subtreeSize)
		if position < split {
			subtreeSize = split
		} else {
			position -= split
			subtreeSize -= split
		}
		depth++
	}
	return siblings == depth
}

func rootFromProof(leaf Hash, index, count int, siblings []Hash) Hash {
	if count == 1 {
		return leaf
	}
	split := merkleSplit(count)
	last := len(siblings) - 1
	if index < split {
		return hashBranch(rootFromProof(leaf, index, split, siblings[:last]), siblings[last])
	}
	return hashBranch(siblings[last], rootFromProof(leaf, index-split, count-split, siblings[:last]))
}

// merkleSplit returns the largest power of two strictly smaller than count.
func merkleSplit(count int) int {
	return 1 << (bits.Len(uint(count-1)) - 1)
}

func hashLeaf(transaction []byte) Hash {
	digest := sha3.New256()
	digest.Write([]byte{0})
	digest.Write(transaction)
	var result Hash
	digest.Sum(result[:0])
	return result
}

func hashBranch(left, right Hash) Hash {
	var data [1 + 2*len(Hash{})]byte
	data[0] = 1
	copy(data[1:], left[:])
	copy(data[1+len(Hash{}):], right[:])
	return sha3.Sum256(data[:])
}
