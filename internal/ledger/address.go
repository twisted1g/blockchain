package ledger

import (
	"crypto/sha3"
	"encoding/hex"
	"errors"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

type Address [32]byte

const addressDomain = "blockchain:address:v2\x00"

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

func AddressFromPublicKey(publicKey [mldsa65.PublicKeySize]byte) Address {
	digest := sha3.New256()
	digest.Write([]byte(addressDomain))
	digest.Write(publicKey[:])
	return Address(digest.Sum(nil))
}
