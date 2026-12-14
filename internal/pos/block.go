package pos

import (
	"crypto/sha3"
	"encoding/binary"
	"errors"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

const (
	BlockVersion  uint8 = 1
	MaxBlockBytes       = 1 << 20
	HeaderSize          = 1 + 32 + 8 + 32 + 4 + 20 + 8 + 4 + 32 + 32
	MaxBlockTime  int64 = 253402300799999
)

var ErrBlockFormat = errors.New("invalid block format")

type Header struct {
	Version     uint8
	NetworkID   Hash
	Height      int64
	ParentID    Hash
	OriginRound uint32
	AuthorID    ValidatorID
	TimeUnixMS  int64
	TxCount     uint32
	TxRoot      Hash
	AppHash     Hash
}

func (h Header) MarshalBinary() ([]byte, error) {
	if h.Version != BlockVersion || h.Height <= 0 || h.TimeUnixMS < 1 || h.TimeUnixMS > MaxBlockTime ||
		h.TxCount > MaxBlockTransactions || (h.Height == 1 && h.ParentID != (Hash{})) {
		return nil, ErrBlockFormat
	}
	data := []byte{h.Version}
	data = append(data, h.NetworkID[:]...)
	data = binary.BigEndian.AppendUint64(data, uint64(h.Height))
	data = append(data, h.ParentID[:]...)
	data = binary.BigEndian.AppendUint32(data, h.OriginRound)
	data = append(data, h.AuthorID[:]...)
	data = binary.BigEndian.AppendUint64(data, uint64(h.TimeUnixMS))
	data = binary.BigEndian.AppendUint32(data, h.TxCount)
	data = append(data, h.TxRoot[:]...)
	return append(data, h.AppHash[:]...), nil
}

func ParseHeader(data []byte) (Header, error) {
	if len(data) != HeaderSize {
		return Header{}, ErrBlockFormat
	}
	r := wireReader{data: data}
	h := Header{Version: r.take(1)[0]}
	copy(h.NetworkID[:], r.take(32))
	h.Height = int64(r.u64())
	copy(h.ParentID[:], r.take(32))
	h.OriginRound = r.u32()
	copy(h.AuthorID[:], r.take(20))
	h.TimeUnixMS = int64(r.u64())
	h.TxCount = r.u32()
	copy(h.TxRoot[:], r.take(32))
	copy(h.AppHash[:], r.take(32))
	if _, err := h.MarshalBinary(); err != nil {
		return Header{}, err
	}
	return h, nil
}

func (h Header) ID() (Hash, error) {
	data, err := h.MarshalBinary()
	if err != nil {
		return Hash{}, err
	}
	return sha3.Sum256(append(domain("block"), data...)), nil
}

type Block struct {
	Header          Header
	AuthorSignature Signature
	Transactions    [][]byte
}

func (b Block) checkTransactions() error {
	if len(b.Transactions) > MaxBlockTransactions || uint32(len(b.Transactions)) != b.Header.TxCount {
		return ErrBlockFormat
	}
	if err := checkTransactionList(b.Transactions); err != nil {
		return err
	}
	root, err := TransactionRoot(b.Transactions)
	if err != nil || root != b.Header.TxRoot {
		return errors.New("block transaction root mismatch")
	}
	return nil
}

func checkTransactionList(transactions [][]byte) error {
	if len(transactions) > MaxBlockTransactions {
		return ErrBlockFormat
	}
	size := HeaderSize + mldsa65.SignatureSize
	for _, tx := range transactions {
		if len(tx) == 0 || len(tx) > MaxBlockBytes-size-4 {
			return ErrBlockFormat
		}
		size += 4 + len(tx)
	}
	return nil
}

func (b *Block) Sign(key *mldsa65.PrivateKey) error {
	if key == nil {
		return errors.New("missing block signing key")
	}
	signed := *b
	signed.Header.AuthorID = IDFromPublicKey(publicKey(key))
	if err := signed.checkTransactions(); err != nil {
		return err
	}
	id, err := signed.Header.ID()
	if err != nil {
		return err
	}
	if err := sign(key, append(domain("author"), id[:]...), &signed.AuthorSignature); err != nil {
		return err
	}
	*b = signed
	return nil
}

func (b Block) MarshalBinary() ([]byte, error) {
	data, err := b.Header.MarshalBinary()
	if err != nil {
		return nil, err
	}
	if err := b.checkTransactions(); err != nil {
		return nil, err
	}
	data = append(data, b.AuthorSignature[:]...)
	for _, tx := range b.Transactions {
		data = binary.BigEndian.AppendUint32(data, uint32(len(tx)))
		data = append(data, tx...)
	}
	return data, nil
}

func ParseBlock(data []byte) (Block, error) {
	if len(data) < HeaderSize+mldsa65.SignatureSize || len(data) > MaxBlockBytes {
		return Block{}, ErrBlockFormat
	}
	header, err := ParseHeader(data[:HeaderSize])
	if err != nil {
		return Block{}, err
	}
	b := Block{Header: header}
	copy(b.AuthorSignature[:], data[HeaderSize:HeaderSize+mldsa65.SignatureSize])
	remaining := data[HeaderSize+mldsa65.SignatureSize:]
	for i := uint32(0); i < header.TxCount; i++ {
		if len(remaining) < 4 {
			return Block{}, ErrBlockFormat
		}
		length := binary.BigEndian.Uint32(remaining[:4])
		remaining = remaining[4:]
		if length == 0 || uint64(length) > uint64(len(remaining)) {
			return Block{}, ErrBlockFormat
		}
		// Own the bytes so a reused network buffer cannot change a verified block.
		b.Transactions = append(b.Transactions, append([]byte(nil), remaining[:int(length)]...))
		remaining = remaining[int(length):]
	}
	if len(remaining) != 0 {
		return Block{}, ErrBlockFormat
	}
	if err := b.checkTransactions(); err != nil {
		return Block{}, err
	}
	return b, nil
}

// Verify authenticates the block and its transaction root against height context.
// The caller must execute it and compare AppHash before voting or committing.
func (b Block) Verify(network Hash, height int64, parent Hash, set *ValidatorSet) error {
	id, err := b.Header.ID()
	if err != nil {
		return err
	}
	if b.Header.NetworkID != network || b.Header.Height != height || b.Header.ParentID != parent {
		return errors.New("block context mismatch")
	}
	author, err := set.Proposer(network, height, b.Header.OriginRound)
	if err != nil || author != b.Header.AuthorID {
		return errors.New("unexpected block author")
	}
	v, ok := set.Lookup(author)
	if !ok || !verify(v.PublicKey, append(domain("author"), id[:]...), b.AuthorSignature) {
		return errors.New("invalid block signature")
	}
	return b.checkTransactions()
}

// VerifyBlock checks proposal-to-block binding and any required prevote evidence.
// Block.Verify and execution/AppHash verification remain separate requirements.
func (p Proposal) VerifyBlock(network Hash, set *ValidatorSet, block Block, certificate *Certificate) error {
	if err := p.Verify(network, set); err != nil {
		return err
	}
	id, err := block.Header.ID()
	if err != nil {
		return err
	}
	if id != p.BlockID || block.Header.NetworkID != network || block.Header.Height != p.Height {
		return errors.New("proposal block mismatch")
	}
	if p.ValidRound == -1 {
		if block.Header.OriginRound != p.Round || certificate != nil {
			return errors.New("invalid fresh proposal")
		}
		return nil
	}
	if int64(block.Header.OriginRound) > p.ValidRound || certificate == nil {
		return errors.New("missing valid-round evidence")
	}
	c := *certificate
	if c.Height != p.Height || int64(c.Round) != p.ValidRound || c.Step != Prevote || c.BlockID != p.BlockID {
		return errors.New("invalid valid-round evidence")
	}
	return c.Verify(network, set)
}
