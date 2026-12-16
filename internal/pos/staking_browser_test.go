package pos

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

// The browser consumes this vector independently through @noble/post-quantum.
func TestBrowserStakingVector(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	wallet, validator := f.wallets[0], seededKey(90)
	hash := func(data []byte) string { h := sha256.Sum256(data); return hex.EncodeToString(h[:]) }
	validatorID := IDFromPublicKey(publicKey(validator))
	values := map[string]any{"chainId": f.state.ChainID(), "networkId": fmtHash(f.state.NetworkID()), "walletSeed": hex.EncodeToString(append([]byte{101}, make([]byte, 31)...)), "validatorSeed": hex.EncodeToString(append([]byte{90}, make([]byte, 31)...)), "owner": f.owners[0].String(), "validatorId": hex.EncodeToString(validatorID[:])}
	for _, kind := range []uint8{Bond, Unbond} {
		name := "bond"
		amount, nonce := int64(125), int64(0)
		if kind == Unbond {
			name = "unbond"
			amount = 25
			nonce = 1
		}
		tx := StakeTransaction{ChainID: f.state.ChainID(), Kind: kind, WalletKey: publicKey(wallet), ValidatorKey: publicKey(validator), Amount: amount, Nonce: nonce}
		if kind == Bond {
			if err := mldsa65.SignTo(validator, tx.ownershipBytes(f.state.NetworkID()), nil, false, tx.OwnershipSignature[:]); err != nil {
				t.Fatal(err)
			}
		}
		body, err := tx.SigningBytes()
		if err != nil {
			t.Fatal(err)
		}
		if err := mldsa65.SignTo(wallet, body, nil, false, tx.WalletSignature[:]); err != nil {
			t.Fatal(err)
		}
		raw, err := tx.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := ParseStakeTransaction(raw)
		if err != nil || parsed != tx {
			t.Fatal("staking round trip", err)
		}
		values[name+"BodyHash"] = hash(body)
		values[name+"Hash"] = hash(raw)
	}
	data, err := json.MarshalIndent(values, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	file := filepath.Join("testdata", "staking-browser-v3.json")
	if os.Getenv("BC_UPDATE_STAKING_VECTOR") == "1" {
		if err := os.WriteFile(file, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n"))) {
		t.Fatal("browser staking vector differs")
	}
}

func fmtHash(hash Hash) string { return hex.EncodeToString(hash[:]) }
