package ledger

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"testing"
)

const (
	vectorSeed    = "9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60"
	vectorMessage = "0100076c6f63616c2d31d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a" +
		"000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f01020304050607080000000000000009"
	vectorSignature = "ffbb6c70b9287b6b7af8b8aa919012a62c8feaa638759aba513a9f3fdb1dd9f9e9304aabf742ccc1b9c6adb097a3af90588298fe1bab16b6fca541ee92ee9508"
)

func TestTransactionV1Vector(t *testing.T) {
	key := ed25519.NewKeyFromSeed(decodeHex(t, vectorSeed))
	recipient := Address(decodeHex(t, "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"))
	tx := Transaction{Version: TransactionVersion, ChainID: "local-1", Recipient: recipient, Amount: 0x0102030405060708, Nonce: 9}
	if err := tx.Sign(key); err != nil {
		t.Fatal(err)
	}
	message, err := tx.SigningBytes()
	if err != nil || !bytes.Equal(message, decodeHex(t, vectorMessage)) {
		t.Fatalf("signing bytes = %x, error = %v", message, err)
	}
	encoded, err := tx.MarshalBinary()
	want := decodeHex(t, vectorMessage+vectorSignature)
	if err != nil || !bytes.Equal(encoded, want) {
		t.Fatalf("encoded = %x, error = %v", encoded, err)
	}
	decoded, err := DecodeTransaction(want)
	if err != nil || decoded != tx {
		t.Fatalf("decoded = %+v, error = %v", decoded, err)
	}
	address := AddressFromPublicKey(decoded.SenderKey)
	if want := Address(decodeHex(t, "21fe31dfa154a261626bf854046fd2271b7bed4b6abe45aa58877ef47f9721b9")); address != want {
		t.Fatalf("sender address = %x, want %x", address, want)
	}
}

func TestDecodeRejectsInvalidEncoding(t *testing.T) {
	valid := decodeHex(t, vectorMessage+vectorSignature)
	for _, test := range []struct {
		name string
		data []byte
	}{
		{"truncated header", valid[:2]},
		{"truncated signature", valid[:len(valid)-1]},
		{"trailing byte", append(bytes.Clone(valid), 0)},
		{"unknown version", append([]byte{2}, valid[1:]...)},
		{"length exceeds data", append([]byte{1, 0xff, 0xff}, valid[3:]...)},
		{"empty chain ID", append([]byte{1, 0, 0}, valid[10:]...)},
		{"invalid UTF-8", append([]byte{1, 0, 7, 0xff}, valid[4:]...)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := DecodeTransaction(test.data); !errors.Is(err, ErrTransactionFormat) {
				t.Fatalf("error = %v, want %v", err, ErrTransactionFormat)
			}
		})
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
