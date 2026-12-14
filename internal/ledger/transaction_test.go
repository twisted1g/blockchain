package ledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

type transactionVector struct {
	Seed            string
	ChainID         string
	Recipient       string
	Amount          int64 `json:",string"`
	Nonce           int64 `json:",string"`
	Address         string
	MessageHash     string
	TransactionHash string
}

func readTransactionVector(t *testing.T) transactionVector {
	t.Helper()
	data, err := os.ReadFile("testdata/transaction-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var vector transactionVector
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	return vector
}

func (vector transactionVector) keyPair(t *testing.T) (*mldsa65.PublicKey, *mldsa65.PrivateKey) {
	t.Helper()
	seed := [mldsa65.SeedSize]byte(decodeHex(t, vector.Seed))
	return mldsa65.NewKeyFromSeed(&seed)
}

func TestTransactionV2Vector(t *testing.T) {
	vector := readTransactionVector(t)
	publicKey, privateKey := vector.keyPair(t)
	tx := Transaction{
		Version: TransactionVersion, ChainID: vector.ChainID,
		Recipient: Address(decodeHex(t, vector.Recipient)), Amount: vector.Amount, Nonce: vector.Nonce,
	}
	publicKey.Pack(&tx.SenderKey)
	message, err := tx.SigningBytes()
	if hash := sha256.Sum256(message); err != nil || hex.EncodeToString(hash[:]) != vector.MessageHash {
		t.Fatalf("signing bytes hash = %x, error = %v", hash, err)
	}
	// Use deterministic signing for the shared Go and browser vector.
	if err := mldsa65.SignTo(privateKey, message, nil, false, tx.Signature[:]); err != nil {
		t.Fatal(err)
	}
	encoded, err := tx.MarshalBinary()
	if hash := sha256.Sum256(encoded); err != nil || hex.EncodeToString(hash[:]) != vector.TransactionHash {
		t.Fatalf("transaction hash = %x, error = %v", hash, err)
	}
	decoded, err := DecodeTransaction(encoded)
	if err != nil || decoded != tx {
		t.Fatalf("transaction did not round-trip: %v", err)
	}
	address := AddressFromPublicKey(decoded.SenderKey)
	if address.String() != vector.Address {
		t.Fatalf("sender address = %s, want %s", address, vector.Address)
	}
	if code := CheckTransfer(tx.ChainID, State{address: {Balance: tx.Amount, Nonce: tx.Nonce}}, encoded); code != CodeOK {
		t.Fatalf("shared transfer rejected: %s", code)
	}
}

func TestDecodeRejectsInvalidEncoding(t *testing.T) {
	vector := readTransactionVector(t)
	_, key := vector.keyPair(t)
	valid := signedTransfer(t, key, testChain, Address{1}, 1, 0)
	for _, test := range []struct {
		name string
		data []byte
	}{
		{"truncated header", valid[:2]},
		{"truncated signature", valid[:len(valid)-1]},
		{"trailing byte", append(bytes.Clone(valid), 0)},
		{"old version", append([]byte{1}, valid[1:]...)},
		{"unknown version", append([]byte{3}, valid[1:]...)},
		{"length exceeds data", append([]byte{TransactionVersion, 0xff, 0xff}, valid[3:]...)},
		{"empty chain ID", append([]byte{TransactionVersion, 0, 0}, valid[3+len(testChain):]...)},
		{"invalid UTF-8", append([]byte{TransactionVersion, 0, byte(len(testChain)), 0xff}, valid[4:]...)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := DecodeTransaction(test.data); !errors.Is(err, ErrTransactionFormat) {
				t.Fatalf("error = %v, want %v", err, ErrTransactionFormat)
			}
		})
	}
}

func TestWalletKeyRejectsUntaggedSeed(t *testing.T) {
	seed := [mldsa65.SeedSize]byte{1}
	if _, _, err := DecodeWalletKey(seed[:]); err == nil {
		t.Fatal("accepted a legacy, untagged seed")
	}
	publicKey, privateKey, err := DecodeWalletKey(EncodeWalletKey(seed))
	wantPublic, wantPrivate := mldsa65.NewKeyFromSeed(&seed)
	if err != nil || !wantPublic.Equal(publicKey) || !wantPrivate.Equal(privateKey) {
		t.Fatalf("ML-DSA-65 key did not round-trip: %v", err)
	}
}

func decodeHex(t *testing.T, value string) []byte {
	t.Helper()
	data, err := hex.DecodeString(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
