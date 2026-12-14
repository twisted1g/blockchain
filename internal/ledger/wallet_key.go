package ledger

import (
	"bytes"
	"errors"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

const walletKeyHeader = "blockchain:ml-dsa-65:v2\x00"

func EncodeWalletKey(seed [mldsa65.SeedSize]byte) []byte {
	return append([]byte(walletKeyHeader), seed[:]...)
}

func DecodeWalletKey(data []byte) (*mldsa65.PublicKey, *mldsa65.PrivateKey, error) {
	seed, ok := bytes.CutPrefix(data, []byte(walletKeyHeader))
	if !ok || len(seed) != mldsa65.SeedSize {
		return nil, nil, errors.New("invalid ML-DSA-65 wallet key file")
	}
	seedArray := [mldsa65.SeedSize]byte(seed)
	publicKey, privateKey := mldsa65.NewKeyFromSeed(&seedArray)
	return publicKey, privateKey, nil
}
