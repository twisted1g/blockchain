package app

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"

	"github.com/twisted1g/blockchain/internal/ledger"
)

type rewardState struct {
	reserve int64
	payouts map[string]ledger.Address // lowercase hexadecimal validator address to wallet address
}

func (rewards *rewardState) pay(proposer []byte, accounts, changes ledger.State) error {
	if rewards.reserve == 0 {
		return nil
	}
	address, ok := rewards.payouts[hex.EncodeToString(proposer)]
	if !ok {
		return fmt.Errorf("no payout address for proposer %X", proposer)
	}
	account, changed := changes[address]
	if !changed {
		account = accounts[address]
	}
	// Genesis caps total supply, so a positive reserve leaves room for this credit.
	account.Balance++
	changes[address] = account
	rewards.reserve--
	return nil
}

func (rewards rewardState) hash(accounts [sha256.Size]byte) [sha256.Size]byte {
	digest := sha256.New()
	digest.Write([]byte("blockchain:rewards:v1\x00"))
	digest.Write(accounts[:])
	var reserve [8]byte
	binary.BigEndian.PutUint64(reserve[:], uint64(rewards.reserve))
	digest.Write(reserve[:])
	for _, validator := range slices.Sorted(maps.Keys(rewards.payouts)) {
		address := rewards.payouts[validator]
		digest.Write([]byte(validator))
		digest.Write(address[:])
	}
	return [sha256.Size]byte(digest.Sum(nil))
}
