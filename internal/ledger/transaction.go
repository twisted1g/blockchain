package ledger

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"unicode/utf8"
)

const (
	TransactionVersion = 1
	txHeaderSize       = 3 // version and uint16 chain ID length
	txFieldsSize       = ed25519.PublicKeySize + sha256.Size + 8 + 8
)

var ErrTransactionFormat = errors.New("invalid transaction format")

type Address [sha256.Size]byte

func ParseAddress(text string) (Address, error) {
	var address Address
	if len(text) != hex.EncodedLen(len(address)) {
		return address, errors.New("address must contain 64 hexadecimal digits")
	}
	if _, err := hex.Decode(address[:], []byte(text)); err != nil {
		return Address{}, errors.New("address must contain 64 hexadecimal digits")
	}
	return address, nil
}

func (address Address) String() string {
	return hex.EncodeToString(address[:])
}

func AddressFromPublicKey(publicKey [ed25519.PublicKeySize]byte) Address {
	return sha256.Sum256(publicKey[:])
}

type Transaction struct {
	Version   uint8
	ChainID   string
	SenderKey [ed25519.PublicKeySize]byte
	Recipient Address
	Amount    int64
	Nonce     int64
	Signature [ed25519.SignatureSize]byte
}

// SigningBytes encodes the fields covered by the signature in wire order.
func (tx Transaction) SigningBytes() ([]byte, error) {
	if tx.Version != TransactionVersion || !validChainID(tx.ChainID) {
		return nil, ErrTransactionFormat
	}

	data := make([]byte, 0, txHeaderSize+len(tx.ChainID)+txFieldsSize+ed25519.SignatureSize)
	data = append(data, tx.Version)
	data = binary.BigEndian.AppendUint16(data, uint16(len(tx.ChainID)))
	data = append(data, tx.ChainID...)
	data = append(data, tx.SenderKey[:]...)
	data = append(data, tx.Recipient[:]...)
	data = binary.BigEndian.AppendUint64(data, uint64(tx.Amount))
	data = binary.BigEndian.AppendUint64(data, uint64(tx.Nonce))
	return data, nil
}

func (tx *Transaction) Sign(privateKey ed25519.PrivateKey) error {
	if len(privateKey) != ed25519.PrivateKeySize {
		return errors.New("invalid Ed25519 private key length")
	}

	signed := *tx
	copy(signed.SenderKey[:], privateKey.Public().(ed25519.PublicKey))
	data, err := signed.SigningBytes()
	if err != nil {
		return err
	}
	copy(signed.Signature[:], ed25519.Sign(privateKey, data))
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
	if len(data) != chainEnd+txFieldsSize+ed25519.SignatureSize {
		return Transaction{}, ErrTransactionFormat
	}
	chainID := string(data[txHeaderSize:chainEnd])
	if !validChainID(chainID) {
		return Transaction{}, ErrTransactionFormat
	}

	tx := Transaction{Version: data[0], ChainID: chainID}
	fields := data[chainEnd:]
	copy(tx.SenderKey[:], fields[:ed25519.PublicKeySize])
	fields = fields[ed25519.PublicKeySize:]
	copy(tx.Recipient[:], fields[:sha256.Size])
	fields = fields[sha256.Size:]
	tx.Amount = int64(binary.BigEndian.Uint64(fields[:8]))
	tx.Nonce = int64(binary.BigEndian.Uint64(fields[8:16]))
	copy(tx.Signature[:], fields[16:])
	return tx, nil
}

func validChainID(chainID string) bool {
	return len(chainID) > 0 && len(chainID) <= math.MaxUint16 && utf8.ValidString(chainID)
}
