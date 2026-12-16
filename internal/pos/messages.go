package pos

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

const (
	Prevote               uint8 = 1
	Precommit             uint8 = 2
	NilTarget             uint8 = 0
	BlockTarget           uint8 = 1
	proposalBodySize            = 32 + 8 + 4 + 8 + 32 + 20
	voteBodySize                = 32 + 8 + 4 + 1 + 1 + 32 + 20
	certificateHeaderSize       = 32 + 8 + 4 + 1 + 32 + 2
	certificateEntrySize        = 20 + mldsa65.SignatureSize
)

var ErrMessageFormat = errors.New("invalid consensus message format")

type Proposal struct {
	NetworkID  Hash
	Height     int64
	Round      uint32
	ValidRound int64
	BlockID    Hash
	ProposerID ValidatorID
	Signature  Signature
}

func (p Proposal) body() ([]byte, error) {
	if p.Height <= 0 || p.ValidRound < -1 || p.ValidRound >= int64(p.Round) {
		return nil, ErrMessageFormat
	}
	data := append([]byte(nil), p.NetworkID[:]...)
	data = binary.BigEndian.AppendUint64(data, uint64(p.Height))
	data = binary.BigEndian.AppendUint32(data, p.Round)
	data = binary.BigEndian.AppendUint64(data, uint64(p.ValidRound))
	data = append(data, p.BlockID[:]...)
	return append(data, p.ProposerID[:]...), nil
}

func (p Proposal) SigningBytes() ([]byte, error) {
	body, err := p.body()
	if err != nil {
		return nil, err
	}
	return append(domain("proposal"), body...), nil
}

func (p *Proposal) Sign(key *mldsa65.PrivateKey) error {
	if key == nil {
		return errors.New("missing consensus signing key")
	}
	signed := *p
	signed.ProposerID = IDFromPublicKey(publicKey(key))
	data, err := signed.SigningBytes()
	if err != nil {
		return err
	}
	if err := sign(key, data, &signed.Signature); err != nil {
		return err
	}
	*p = signed
	return nil
}

func (p Proposal) MarshalBinary() ([]byte, error) {
	body, err := p.body()
	if err != nil {
		return nil, err
	}
	return append(body, p.Signature[:]...), nil
}

func ParseProposal(data []byte) (Proposal, error) {
	if len(data) != proposalBodySize+mldsa65.SignatureSize {
		return Proposal{}, ErrMessageFormat
	}
	r := wireReader{data: data}
	p := Proposal{}
	copy(p.NetworkID[:], r.take(32))
	p.Height = int64(r.u64())
	p.Round = r.u32()
	p.ValidRound = int64(r.u64())
	copy(p.BlockID[:], r.take(32))
	copy(p.ProposerID[:], r.take(20))
	copy(p.Signature[:], r.take(mldsa65.SignatureSize))
	if _, err := p.body(); err != nil {
		return Proposal{}, err
	}
	return p, nil
}

// Verify authenticates the envelope. Block validity and valid-round evidence
// must additionally be checked with VerifyBlock before acting on a proposal.
func (p Proposal) Verify(network Hash, set *ValidatorSet) error {
	data, err := p.SigningBytes()
	if err != nil {
		return err
	}
	if p.NetworkID != network {
		return errors.New("proposal belongs to another network")
	}
	author, err := set.Proposer(network, p.Height, p.Round)
	if err != nil || author != p.ProposerID {
		return errors.New("unexpected proposal author")
	}
	v, ok := set.Lookup(p.ProposerID)
	if !ok || !verify(v.PublicKey, data, p.Signature) {
		return errors.New("invalid proposal signature")
	}
	return nil
}

type Vote struct {
	NetworkID   Hash
	Height      int64
	Round       uint32
	Step        uint8
	Target      uint8
	BlockID     Hash
	ValidatorID ValidatorID
	Signature   Signature
}

func validStep(step uint8) bool { return step == Prevote || step == Precommit }

func (v Vote) body() ([]byte, error) {
	if v.Height <= 0 || !validStep(v.Step) || v.Target > BlockTarget ||
		(v.Target == NilTarget && v.BlockID != (Hash{})) {
		return nil, ErrMessageFormat
	}
	data := append([]byte(nil), v.NetworkID[:]...)
	data = binary.BigEndian.AppendUint64(data, uint64(v.Height))
	data = binary.BigEndian.AppendUint32(data, v.Round)
	data = append(data, v.Step, v.Target)
	data = append(data, v.BlockID[:]...)
	return append(data, v.ValidatorID[:]...), nil
}

func (v Vote) SigningBytes() ([]byte, error) {
	body, err := v.body()
	if err != nil {
		return nil, err
	}
	return append(domain("vote"), body...), nil
}

func (v *Vote) Sign(key *mldsa65.PrivateKey) error {
	if key == nil {
		return errors.New("missing consensus signing key")
	}
	signed := *v
	signed.ValidatorID = IDFromPublicKey(publicKey(key))
	data, err := signed.SigningBytes()
	if err != nil {
		return err
	}
	if err := sign(key, data, &signed.Signature); err != nil {
		return err
	}
	*v = signed
	return nil
}

func (v Vote) MarshalBinary() ([]byte, error) {
	body, err := v.body()
	if err != nil {
		return nil, err
	}
	return append(body, v.Signature[:]...), nil
}

func ParseVote(data []byte) (Vote, error) {
	if len(data) != voteBodySize+mldsa65.SignatureSize {
		return Vote{}, ErrMessageFormat
	}
	r := wireReader{data: data}
	v := Vote{}
	copy(v.NetworkID[:], r.take(32))
	v.Height = int64(r.u64())
	v.Round = r.u32()
	v.Step, v.Target = r.take(1)[0], r.take(1)[0]
	copy(v.BlockID[:], r.take(32))
	copy(v.ValidatorID[:], r.take(20))
	copy(v.Signature[:], r.take(mldsa65.SignatureSize))
	if _, err := v.body(); err != nil {
		return Vote{}, err
	}
	return v, nil
}

// Verify authenticates a vote using the active set for v.Height. The event
// dispatcher must independently check the expected height, round and step.
func (v Vote) Verify(network Hash, set *ValidatorSet) error {
	data, err := v.SigningBytes()
	if err != nil {
		return err
	}
	if v.NetworkID != network {
		return errors.New("vote belongs to another network")
	}
	validator, ok := set.Lookup(v.ValidatorID)
	if !ok || !verify(validator.PublicKey, data, v.Signature) {
		return errors.New("invalid vote signature")
	}
	return nil
}

type CertificateEntry struct {
	ValidatorID ValidatorID
	Signature   Signature
}

type Certificate struct {
	NetworkID Hash
	Height    int64
	Round     uint32
	Step      uint8
	BlockID   Hash
	Entries   []CertificateEntry
}

func (c Certificate) valid() bool {
	if c.Height <= 0 || !validStep(c.Step) || len(c.Entries) == 0 || len(c.Entries) > MaxValidators {
		return false
	}
	for i := 1; i < len(c.Entries); i++ {
		if bytes.Compare(c.Entries[i-1].ValidatorID[:], c.Entries[i].ValidatorID[:]) >= 0 {
			return false
		}
	}
	return true
}

func (c Certificate) MarshalBinary() ([]byte, error) {
	if !c.valid() {
		return nil, ErrMessageFormat
	}
	data := append([]byte(nil), c.NetworkID[:]...)
	data = binary.BigEndian.AppendUint64(data, uint64(c.Height))
	data = binary.BigEndian.AppendUint32(data, c.Round)
	data = append(data, c.Step)
	data = append(data, c.BlockID[:]...)
	data = binary.BigEndian.AppendUint16(data, uint16(len(c.Entries)))
	for _, entry := range c.Entries {
		data = append(data, entry.ValidatorID[:]...)
		data = append(data, entry.Signature[:]...)
	}
	return data, nil
}

func ParseCertificate(data []byte) (Certificate, error) {
	if len(data) < certificateHeaderSize {
		return Certificate{}, ErrMessageFormat
	}
	count := int(binary.BigEndian.Uint16(data[certificateHeaderSize-2 : certificateHeaderSize]))
	if count == 0 || count > MaxValidators || len(data) != certificateHeaderSize+count*certificateEntrySize {
		return Certificate{}, ErrMessageFormat
	}
	r := wireReader{data: data}
	c := Certificate{}
	copy(c.NetworkID[:], r.take(32))
	c.Height = int64(r.u64())
	c.Round = r.u32()
	c.Step = r.take(1)[0]
	copy(c.BlockID[:], r.take(32))
	r.take(2)
	c.Entries = make([]CertificateEntry, count)
	for i := range c.Entries {
		copy(c.Entries[i].ValidatorID[:], r.take(20))
		copy(c.Entries[i].Signature[:], r.take(mldsa65.SignatureSize))
	}
	if !c.valid() {
		return Certificate{}, ErrMessageFormat
	}
	return c, nil
}

// Verify checks all signatures and weighted quorum using the set for c.Height.
// Callers must also bind height, round, step and block ID to the intended use.
func (c Certificate) Verify(network Hash, set *ValidatorSet) error {
	if !c.valid() {
		return ErrMessageFormat
	}
	if c.NetworkID != network {
		return errors.New("certificate belongs to another network")
	}
	var weight int64
	for _, entry := range c.Entries {
		vote := Vote{NetworkID: c.NetworkID, Height: c.Height, Round: c.Round,
			Step: c.Step, Target: BlockTarget, BlockID: c.BlockID,
			ValidatorID: entry.ValidatorID, Signature: entry.Signature}
		if err := vote.Verify(network, set); err != nil {
			return err
		}
		validator, _ := set.Lookup(entry.ValidatorID)
		weight += validator.Stake // Unique entries in the validated set cannot overflow.
	}
	if weight < set.Quorum() {
		return errors.New("certificate does not reach quorum")
	}
	return nil
}

// BuildCertificate requires matching block votes and validates every signature.
func BuildCertificate(network Hash, set *ValidatorSet, votes []Vote) (Certificate, error) {
	if len(votes) == 0 || len(votes) > MaxValidators {
		return Certificate{}, ErrMessageFormat
	}
	first := votes[0]
	c := Certificate{NetworkID: first.NetworkID, Height: first.Height, Round: first.Round, Step: first.Step, BlockID: first.BlockID}
	for _, vote := range votes {
		if vote.NetworkID != c.NetworkID || vote.Height != c.Height || vote.Round != c.Round ||
			vote.Step != c.Step || vote.Target != BlockTarget || vote.BlockID != c.BlockID {
			return Certificate{}, errors.New("certificate votes do not match")
		}
		c.Entries = append(c.Entries, CertificateEntry{ValidatorID: vote.ValidatorID, Signature: vote.Signature})
	}
	slices.SortFunc(c.Entries, func(a, b CertificateEntry) int { return bytes.Compare(a.ValidatorID[:], b.ValidatorID[:]) })
	if err := c.Verify(network, set); err != nil {
		return Certificate{}, err
	}
	return c, nil
}

func publicKey(key *mldsa65.PrivateKey) PublicKey {
	var result PublicKey
	key.Public().(*mldsa65.PublicKey).Pack((*[mldsa65.PublicKeySize]byte)(&result))
	return result
}

func sign(key *mldsa65.PrivateKey, data []byte, signature *Signature) error {
	return mldsa65.SignTo(key, data, nil, false, signature[:])
}

func verify(key PublicKey, data []byte, signature Signature) bool {
	var public mldsa65.PublicKey
	public.Unpack((*[mldsa65.PublicKeySize]byte)(&key))
	return mldsa65.Verify(&public, data, nil, signature[:])
}

// wireReader is used only after exact length validation by the outer decoder.
type wireReader struct{ data []byte }

func (r *wireReader) take(n int) []byte { data := r.data[:n]; r.data = r.data[n:]; return data }
func (r *wireReader) u64() uint64       { return binary.BigEndian.Uint64(r.take(8)) }
func (r *wireReader) u32() uint32       { return binary.BigEndian.Uint32(r.take(4)) }
