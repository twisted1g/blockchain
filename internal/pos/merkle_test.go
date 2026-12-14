package pos

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func TestTransactionRootVectors(t *testing.T) {
	transactions := [][]byte{[]byte("alpha"), []byte("beta"), []byte("gamma")}
	vectors := []struct {
		name  string
		count int
		root  string
	}{
		{"empty", 0, "a7ffc6f8bf1ed76651c14756a061d662f580ff4de43b49fa82d80a4b80f8434a"},
		{"singleton", 1, "1690eca9d8711860382277cdb75aacabf8261d8a952f49d3d134a3907af5783f"},
		{"two leaves", 2, "2e639f6bac8c73bb059803fc8852aea8300154fd32132cfe8d9c4268d7ac9e8c"},
		{"uneven tree", 3, "c8aab52a03c44f1b62cf0157b0c2862a67cb6ba0ba5413f9cf43513c77142657"},
	}
	for _, vector := range vectors {
		t.Run(vector.name, func(t *testing.T) {
			root, err := TransactionRoot(transactions[:vector.count])
			if err != nil {
				t.Fatal(err)
			}
			if got := hex.EncodeToString(root[:]); got != vector.root {
				t.Fatalf("root = %s, want %s", got, vector.root)
			}
		})
	}
}

func TestTransactionProofVectors(t *testing.T) {
	transactions := [][]byte{[]byte("alpha"), []byte("beta"), []byte("gamma")}
	vectors := []struct {
		count uint32
		index uint32
		proof string
	}{
		{1, 0, "000000000000000100"},
		{3, 0, "000000000000000302" +
			"231a9bc422b03c82fe8e12e9fec2ffb5234563eb7ed3a09d739f4ae707da6f44" +
			"eaf9a3950d4f4da4b90639c5fa5cc85172de3f5617be6632b13220ea67f5f303"},
		{3, 2, "000000020000000301" +
			"2e639f6bac8c73bb059803fc8852aea8300154fd32132cfe8d9c4268d7ac9e8c"},
	}
	for _, vector := range vectors {
		block := transactions[:vector.count]
		proof, err := BuildTransactionProof(block, vector.index)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := proof.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		if got := hex.EncodeToString(encoded); got != vector.proof {
			t.Fatalf("proof for index %d of %d = %s, want %s", vector.index, vector.count, got, vector.proof)
		}
		parsed, err := ParseTransactionProof(encoded)
		if err != nil {
			t.Fatal(err)
		}
		root, err := TransactionRoot(block)
		if err != nil {
			t.Fatal(err)
		}
		if !parsed.Verify(root, vector.count, block[vector.index]) {
			t.Fatalf("proof for index %d of %d failed verification", vector.index, vector.count)
		}
	}
}

func TestTransactionProofRejectsChanges(t *testing.T) {
	transactions := [][]byte{[]byte("alpha"), []byte("beta"), []byte("gamma")}
	root, err := TransactionRoot(transactions)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := BuildTransactionProof(transactions, 0)
	if err != nil {
		t.Fatal(err)
	}
	if proof.Verify(root, 3, transactions[1]) || proof.Verify(root, 4, transactions[0]) {
		t.Fatal("accepted changed transaction bytes or header count")
	}
	changedOrder, err := TransactionRoot([][]byte{transactions[1], transactions[0], transactions[2]})
	if err != nil {
		t.Fatal(err)
	}
	if proof.Verify(changedOrder, 3, transactions[0]) {
		t.Fatal("accepted a reordered block")
	}
	changed := proof
	changed.Index = 1
	if changed.Verify(root, 3, transactions[0]) {
		t.Fatal("accepted a changed index")
	}
	changed = proof
	changed.Count = 4
	if changed.Verify(root, 3, transactions[0]) {
		t.Fatal("accepted a changed count with the same proof depth")
	}
	proof.Siblings[0][0] ^= 1
	if proof.Verify(root, 3, transactions[0]) {
		t.Fatal("accepted a changed sibling hash")
	}
}

func TestTransactionProofBounds(t *testing.T) {
	block := make([][]byte, MaxBlockTransactions+1)
	if _, err := TransactionRoot(block); err == nil {
		t.Fatal("accepted too many transactions")
	}
	if _, err := BuildTransactionProof(block, 0); err == nil {
		t.Fatal("built a proof for a block over the transaction limit")
	}
	if _, err := BuildTransactionProof(nil, 0); err == nil {
		t.Fatal("built a proof for an empty block")
	}
	block = block[:MaxBlockTransactions]
	for i := range block {
		block[i] = []byte{byte(i)}
	}
	root, err := TransactionRoot(block)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := BuildTransactionProof(block, MaxBlockTransactions-1)
	if err != nil {
		t.Fatal(err)
	}
	if len(proof.Siblings) != 7 || !proof.Verify(root, MaxBlockTransactions, block[proof.Index]) {
		t.Fatal("failed to verify the last leaf at the transaction limit")
	}
	encoded, err := proof.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	wrongLength := bytes.Clone(encoded)
	wrongLength[8]--
	for _, malformed := range [][]byte{encoded[:8], encoded[:len(encoded)-1], append(encoded, 0), wrongLength, make([]byte, 9)} {
		if _, err := ParseTransactionProof(malformed); err == nil {
			t.Fatalf("accepted malformed proof %x", malformed)
		}
	}
}
