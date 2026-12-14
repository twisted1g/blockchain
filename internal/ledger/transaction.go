package ledger

import (
	"encoding/binary"
	"errors"
	"math"
	"unicode/utf8"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

const (
	TransactionVersion = 2
	txHeaderSize       = 3 // version and uint16 chain ID length
	txFieldsSize       = mldsa65.PublicKeySize + len(Address{}) + 8 + 8
)

var ErrTransactionFormat = errors.New("invalid transaction format")

type Transaction struct {
	Version   uint8
	ChainID   string
	SenderKey [mldsa65.PublicKeySize]byte
	Recipient Address
	Amount    int64
	Nonce     int64
	Signature [mldsa65.SignatureSize]byte
}

// SigningBytes encodes the fields covered by the signature in wire order.
func (tx Transaction) SigningBytes() ([]byte, error) {
	if tx.Version != TransactionVersion || !validChainID(tx.ChainID) {
		return nil, ErrTransactionFormat
	}

	data := make([]byte, 0, txHeaderSize+len(tx.ChainID)+txFieldsSize+mldsa65.SignatureSize)
	data = append(data, tx.Version)
	data = binary.BigEndian.AppendUint16(data, uint16(len(tx.ChainID)))
	data = append(data, tx.ChainID...)
	data = append(data, tx.SenderKey[:]...)
	data = append(data, tx.Recipient[:]...)
	data = binary.BigEndian.AppendUint64(data, uint64(tx.Amount))
	data = binary.BigEndian.AppendUint64(data, uint64(tx.Nonce))
	return data, nil
}

func (tx *Transaction) Sign(privateKey *mldsa65.PrivateKey) error {
	if privateKey == nil {
		return errors.New("missing ML-DSA-65 private key")
	}

	signed := *tx
	privateKey.Public().(*mldsa65.PublicKey).Pack(&signed.SenderKey)
	data, err := signed.SigningBytes()
	if err != nil {
		return err
	}
	if err := mldsa65.SignTo(privateKey, data, nil, true, signed.Signature[:]); err != nil {
		return err
	}
	*tx = signed
	return nil
}

func (tx Transaction) MarshalBinary() ([]byte, error) {
	data, err := tx.SigningBytes()
	if err != nil {
		return nil, err
	}
	return append(data, tx.Signature[:]...), nil
}

func DecodeTransaction(data []byte) (Transaction, error) {
	if len(data) < txHeaderSize || data[0] != TransactionVersion {
		return Transaction{}, ErrTransactionFormat
	}
	chainEnd := txHeaderSize + int(binary.BigEndian.Uint16(data[1:txHeaderSize]))
	if len(data) != chainEnd+txFieldsSize+mldsa65.SignatureSize {
		return Transaction{}, ErrTransactionFormat
	}
	chainID := string(data[txHeaderSize:chainEnd])
	if !validChainID(chainID) {
		return Transaction{}, ErrTransactionFormat
	}

	tx := Transaction{Version: data[0], ChainID: chainID}
	fields := data[chainEnd:]
	copy(tx.SenderKey[:], fields[:mldsa65.PublicKeySize])
	fields = fields[mldsa65.PublicKeySize:]
	copy(tx.Recipient[:], fields[:len(tx.Recipient)])
	fields = fields[len(tx.Recipient):]
	tx.Amount = int64(binary.BigEndian.Uint64(fields[:8]))
	tx.Nonce = int64(binary.BigEndian.Uint64(fields[8:16]))
	copy(tx.Signature[:], fields[16:])
	return tx, nil
}

func validChainID(chainID string) bool {
	return len(chainID) > 0 && len(chainID) <= math.MaxUint16 && utf8.ValidString(chainID)
}
