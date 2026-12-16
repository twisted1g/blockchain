package pos

import (
	"bytes"
	"crypto/sha3"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"unicode/utf8"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

const MaxValidators = 64

type ValidatorID [20]byte
type PublicKey [mldsa65.PublicKeySize]byte
type Signature [mldsa65.SignatureSize]byte

func domain(name string) []byte { return []byte("blockchain:pos:v1:" + name + "\x00") }

func IDFromPublicKey(key PublicKey) ValidatorID {
	data := append(domain("validator"), key[:]...)
	hash := sha3.Sum256(data)
	return ValidatorID(hash[:20])
}

// NetworkID binds messages to the canonical chain ID and initial application state.
func NetworkID(chainID string, initialAppHash Hash) (Hash, error) {
	if !validPoSChainID(chainID) {
		return Hash{}, errors.New("invalid PoS chain ID")
	}
	data := binary.BigEndian.AppendUint16(domain("genesis"), uint16(len(chainID)))
	data = append(data, chainID...)
	data = append(data, initialAppHash[:]...)
	return sha3.Sum256(data), nil
}

func validPoSChainID(chain string) bool {
	return len(chain) > 0 && len(chain) <= 50 && utf8.ValidString(chain)
}

type Validator struct {
	PublicKey PublicKey
	Stake     int64
}

func (v Validator) ID() ValidatorID { return IDFromPublicKey(v.PublicKey) }

// ValidatorSet is an immutable, sorted snapshot for a single height.
// It contains only active validators; inactive registry entries live in state.
type ValidatorSet struct {
	validators []Validator
	weight     int64
}

func NewValidatorSet(validators []Validator) (*ValidatorSet, error) {
	if len(validators) == 0 || len(validators) > MaxValidators {
		return nil, errors.New("active validator count must be between 1 and 64")
	}
	values := slices.Clone(validators)
	slices.SortFunc(values, func(a, b Validator) int {
		left, right := a.ID(), b.ID()
		return bytes.Compare(left[:], right[:])
	})
	var weight int64
	for i, v := range values {
		if v.Stake <= 0 || weight > math.MaxInt64-v.Stake {
			return nil, errors.New("invalid or overflowing active stake")
		}
		if i > 0 && values[i-1].ID() == v.ID() {
			return nil, errors.New("duplicate validator identifier")
		}
		weight += v.Stake
	}
	return &ValidatorSet{validators: values, weight: weight}, nil
}

func (set *ValidatorSet) Validators() []Validator { return slices.Clone(set.validators) }
func (set *ValidatorSet) Weight() int64           { return set.weight }
func (set *ValidatorSet) Quorum() int64           { return set.weight - (set.weight-1)/3 }
func (set *ValidatorSet) RoundThreshold() int64   { return set.weight/3 + 1 }

func (set *ValidatorSet) Lookup(id ValidatorID) (Validator, bool) {
	if set == nil {
		return Validator{}, false
	}
	index, ok := slices.BinarySearchFunc(set.validators, id, func(v Validator, id ValidatorID) int {
		value := v.ID()
		return bytes.Compare(value[:], id[:])
	})
	if !ok {
		return Validator{}, false
	}
	return set.validators[index], true
}

// Proposer uses rejection sampling to avoid bias from reduction modulo weight.
func (set *ValidatorSet) Proposer(network Hash, height int64, round uint32) (ValidatorID, error) {
	if set == nil || set.weight <= 0 {
		return ValidatorID{}, errors.New("missing active validator set")
	}
	position, err := proposerPosition(network, height, round, uint64(set.weight))
	if err != nil {
		return ValidatorID{}, err
	}
	return set.proposerAt(position)
}

func (set *ValidatorSet) proposerAt(position uint64) (ValidatorID, error) {
	for _, v := range set.validators {
		if position < uint64(v.Stake) {
			return v.ID(), nil
		}
		position -= uint64(v.Stake)
	}
	return ValidatorID{}, errors.New("proposer position outside active stake")
}

func proposerPosition(network Hash, height int64, round uint32, weight uint64) (uint64, error) {
	if height <= 0 {
		return 0, errors.New("proposer height must be positive")
	}
	data := append(domain("proposer"), network[:]...)
	data = binary.BigEndian.AppendUint64(data, uint64(height))
	data = binary.BigEndian.AppendUint32(data, round)
	prefix := len(data)
	data = binary.BigEndian.AppendUint32(data, 0)
	threshold := -weight % weight // 2^64 mod weight, using unsigned wraparound.
	for attempt := uint32(0); ; attempt++ {
		binary.BigEndian.PutUint32(data[prefix:], attempt)
		hash := sha3.Sum256(data)
		x := binary.BigEndian.Uint64(hash[:8])
		if x >= threshold {
			return x % weight, nil
		}
		if attempt == math.MaxUint32 {
			return 0, errors.New("proposer sampling exhausted")
		}
	}
}
