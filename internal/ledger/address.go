package ledger

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

type Address [sha256.Size]byte

var errAddress = errors.New("address must contain 64 hexadecimal digits")

func ParseAddress(text string) (Address, error) {
	var address Address
	if len(text) != hex.EncodedLen(len(address)) {
		return Address{}, errAddress
	}
	if _, err := hex.Decode(address[:], []byte(text)); err != nil {
		return Address{}, errAddress
	}
	return address, nil
}

func (address Address) String() string {
	return hex.EncodeToString(address[:])
}

func AddressFromPublicKey(publicKey [ed25519.PublicKeySize]byte) Address {
	return sha256.Sum256(publicKey[:])
}
