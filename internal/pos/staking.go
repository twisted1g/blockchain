package pos

import (
	"encoding/binary"
	"errors"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/twisted1g/blockchain/internal/ledger"
)

const (
	StakingVersion  uint8 = 3
	Bond            uint8 = 1
	Unbond          uint8 = 2
	MinimumStake    int64 = 100
	StakeDelay      int64 = 2
	stakeFieldsSize       = 1 + 2*mldsa65.PublicKeySize + 16
)

var ErrStakeFormat = errors.New("invalid staking transaction format")

// StakeTransaction shares the owner's account and nonce with v2 transfers.
type StakeTransaction struct {
	ChainID            string
	Kind               uint8
	WalletKey          PublicKey
	ValidatorKey       PublicKey
	Amount             int64
	Nonce              int64
	OwnershipSignature Signature
	WalletSignature    Signature
}

func (tx StakeTransaction) body() ([]byte, error) {
	if !validPoSChainID(tx.ChainID) || (tx.Kind != Bond && tx.Kind != Unbond) ||
		(tx.Kind == Unbond && tx.OwnershipSignature != (Signature{})) {
		return nil, ErrStakeFormat
	}
	data := binary.BigEndian.AppendUint16([]byte{StakingVersion}, uint16(len(tx.ChainID)))
	data = append(data, tx.ChainID...)
	data = append(data, tx.Kind)
	data = append(data, tx.WalletKey[:]...)
	data = append(data, tx.ValidatorKey[:]...)
	data = binary.BigEndian.AppendUint64(data, uint64(tx.Amount))
	data = binary.BigEndian.AppendUint64(data, uint64(tx.Nonce))
	if tx.Kind == Bond {
		data = append(data, tx.OwnershipSignature[:]...)
	}
	return data, nil
}

func (tx StakeTransaction) SigningBytes() ([]byte, error) { return tx.body() }

func (tx StakeTransaction) ownershipBytes(network Hash) []byte {
	owner := ledger.AddressFromPublicKey(tx.WalletKey)
	data := append(domain("ownership"), network[:]...)
	data = append(data, owner[:]...)
	return append(data, tx.ValidatorKey[:]...)
}

// Sign sets the wallet key and, for bond, the validator key and ownership proof.
// Unbond uses tx.ValidatorKey and does not require the validator private key.
func (tx *StakeTransaction) Sign(network Hash, wallet, validator *mldsa65.PrivateKey) error {
	if wallet == nil {
		return errors.New("missing staking wallet key")
	}
	signed := *tx
	signed.WalletKey = publicKey(wallet)
	if signed.Kind == Bond {
		if validator == nil {
			return errors.New("missing validator ownership key")
		}
		signed.ValidatorKey = publicKey(validator)
		if err := mldsa65.SignTo(validator, signed.ownershipBytes(network), nil, true, signed.OwnershipSignature[:]); err != nil {
			return err
		}
	}
	data, err := signed.body()
	if err != nil {
		return err
	}
	if err := mldsa65.SignTo(wallet, data, nil, true, signed.WalletSignature[:]); err != nil {
		return err
	}
	*tx = signed
	return nil
}

func (tx StakeTransaction) MarshalBinary() ([]byte, error) {
	data, err := tx.body()
	if err != nil {
		return nil, err
	}
	return append(data, tx.WalletSignature[:]...), nil
}

func ParseStakeTransaction(data []byte) (StakeTransaction, error) {
	if len(data) < 3 || data[0] != StakingVersion {
		return StakeTransaction{}, ErrStakeFormat
	}
	length := int(binary.BigEndian.Uint16(data[1:3]))
	chainEnd := 3 + length
	if length == 0 || length > 50 || len(data) <= chainEnd {
		return StakeTransaction{}, ErrStakeFormat
	}
	kind := data[chainEnd]
	want := chainEnd + stakeFieldsSize + mldsa65.SignatureSize
	if kind == Bond {
		want += mldsa65.SignatureSize
	} else if kind != Unbond {
		return StakeTransaction{}, ErrStakeFormat
	}
	if len(data) != want {
		return StakeTransaction{}, ErrStakeFormat
	}
	r := wireReader{data: data[chainEnd+1:]}
	tx := StakeTransaction{ChainID: string(data[3:chainEnd]), Kind: kind}
	copy(tx.WalletKey[:], r.take(mldsa65.PublicKeySize))
	copy(tx.ValidatorKey[:], r.take(mldsa65.PublicKeySize))
	tx.Amount = int64(r.u64())
	tx.Nonce = int64(r.u64())
	if kind == Bond {
		copy(tx.OwnershipSignature[:], r.take(mldsa65.SignatureSize))
	}
	copy(tx.WalletSignature[:], r.take(mldsa65.SignatureSize))
	if !validPoSChainID(tx.ChainID) {
		return StakeTransaction{}, ErrStakeFormat
	}
	return tx, nil
}

type ResultCode uint32

const (
	CodeInvalidOwner ResultCode = 9 + iota
	CodeInvalidOwnership
	CodePendingStake
	CodeBelowMinimumStake
	CodeInsufficientStake
	CodeValidatorCount
	CodeUnknownValidator
	CodeValidatorCollision
)

func (c ResultCode) String() string {
	if c <= ResultCode(ledger.CodeOverflow) {
		return ledger.Code(c).String()
	}
	switch c {
	case CodeInvalidOwner:
		return "validator belongs to another wallet"
	case CodeInvalidOwnership:
		return "invalid validator ownership proof"
	case CodePendingStake:
		return "validator already has a pending staking operation"
	case CodeBelowMinimumStake:
		return "stake must retain at least 100 units unless fully withdrawn"
	case CodeInsufficientStake:
		return "withdrawal exceeds active stake"
	case CodeValidatorCount:
		return "scheduled active validator count must be between 1 and 64"
	case CodeUnknownValidator:
		return "unknown validator"
	case CodeValidatorCollision:
		return "validator identifier belongs to another key"
	default:
		return "unknown transaction result"
	}
}
