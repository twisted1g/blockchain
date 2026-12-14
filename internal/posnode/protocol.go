package posnode

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"

	"github.com/twisted1g/blockchain/internal/pos"
)

const protocolName = "/blockchain/pos/1"
const MaxFrameBytes = 2 << 20

const (
	packetAck uint8 = 1 + iota
	packetStatus
	packetProposal
	packetVote
	packetCertificate
	packetBlock
	packetTransaction
	packetRequest
	packetGetBlock
	packetCommit
)

type packet struct {
	frameBytes   int
	Kind         uint8    `json:"kind"`
	Height       int64    `json:"height,string,omitempty"`
	Round        uint32   `json:"round,omitempty"`
	ID           pos.Hash `json:"id,omitempty"`
	WantProposal bool     `json:"want_proposal,omitempty"`
	Proposal     []byte   `json:"proposal,omitempty"`
	Valid        []byte   `json:"valid,omitempty"`
	Block        []byte   `json:"block,omitempty"`
	Vote         []byte   `json:"vote,omitempty"`
	Certificate  []byte   `json:"certificate,omitempty"`
	Transaction  []byte   `json:"transaction,omitempty"`
	Status       *Status  `json:"status,omitempty"`
	Error        string   `json:"error,omitempty"`
}

func readPacket(reader io.Reader) (packet, error) {
	var prefix [4]byte
	if _, err := io.ReadFull(reader, prefix[:]); err != nil {
		return packet{}, err
	}
	length := binary.BigEndian.Uint32(prefix[:])
	if length == 0 || length > MaxFrameBytes {
		return packet{}, errors.New("invalid PoS frame length")
	}
	data := make([]byte, int(length))
	if _, err := io.ReadFull(reader, data); err != nil {
		return packet{}, err
	}
	var p packet
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&p); err != nil {
		return p, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return p, errors.New("trailing packet JSON")
	}
	if p.Kind < packetAck || p.Kind > packetCommit || len(p.Error) > 256 {
		return p, errors.New("invalid PoS packet")
	}
	p.frameBytes = len(data)
	return p, nil
}

func writePacket(writer io.Writer, p packet) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if len(data) > MaxFrameBytes {
		return errors.New("PoS frame too large")
	}
	prefix := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	if _, err := io.Copy(writer, bytes.NewReader(prefix)); err != nil {
		return err
	}
	_, err = io.Copy(writer, bytes.NewReader(data))
	return err
}

func proposalPacket(envelope pos.ProposalEnvelope) (packet, error) {
	data, err := envelope.Proposal.MarshalBinary()
	if err != nil {
		return packet{}, err
	}
	p := packet{Kind: packetProposal, Proposal: data}
	if envelope.ValidRound != nil {
		p.Valid, err = envelope.ValidRound.MarshalBinary()
		if err != nil {
			return p, err
		}
	}
	if envelope.Block != nil {
		p.Block, err = envelope.Block.MarshalBinary()
	}
	return p, err
}

func decodeProposal(p packet) (pos.ProposalEnvelope, error) {
	proposal, err := pos.ParseProposal(p.Proposal)
	if err != nil {
		return pos.ProposalEnvelope{}, err
	}
	e := pos.ProposalEnvelope{Proposal: proposal}
	if len(p.Valid) > 0 {
		c, err := pos.ParseCertificate(p.Valid)
		if err != nil {
			return e, err
		}
		e.ValidRound = &c
	}
	if len(p.Block) > 0 {
		b, err := pos.ParseBlock(p.Block)
		if err != nil {
			return e, err
		}
		e.Block = &b
	}
	return e, nil
}

func commitPacket(record pos.CommittedBlock) (packet, error) {
	p, err := proposalPacket(pos.ProposalEnvelope{Proposal: record.Proposal, ValidRound: record.ValidRound, Block: &record.Block})
	if err != nil {
		return p, err
	}
	p.Kind = packetCommit
	p.Certificate, err = record.Certificate.MarshalBinary()
	return p, err
}

func decodeCommit(p packet) (pos.CommittedBlock, error) {
	e, err := decodeProposal(p)
	if err != nil {
		return pos.CommittedBlock{}, err
	}
	if e.Block == nil {
		return pos.CommittedBlock{}, errors.New("commit packet has no block")
	}
	c, err := pos.ParseCertificate(p.Certificate)
	if err != nil {
		return pos.CommittedBlock{}, err
	}
	return pos.CommittedBlock{Block: *e.Block, Proposal: e.Proposal, ValidRound: e.ValidRound, Certificate: c}, nil
}

func packetID(p packet) (pos.Hash, error) {
	data := []byte{p.Kind}
	switch p.Kind {
	case packetProposal:
		v, err := pos.ParseProposal(p.Proposal)
		if err != nil {
			return pos.Hash{}, err
		}
		body, err := v.SigningBytes()
		if err != nil {
			return pos.Hash{}, err
		}
		data = append(data, body...)
	case packetVote:
		v, err := pos.ParseVote(p.Vote)
		if err != nil {
			return pos.Hash{}, err
		}
		body, err := v.SigningBytes()
		if err != nil {
			return pos.Hash{}, err
		}
		data = append(data, body...)
	case packetCertificate:
		c, err := pos.ParseCertificate(p.Certificate)
		if err != nil {
			return pos.Hash{}, err
		}
		data = append(data, c.NetworkID[:]...)
		data = binary.BigEndian.AppendUint64(data, uint64(c.Height))
		data = binary.BigEndian.AppendUint32(data, c.Round)
		data = append(data, c.Step)
		data = append(data, c.BlockID[:]...)
	case packetBlock, packetCommit:
		if len(p.Block) < pos.HeaderSize {
			return pos.Hash{}, errors.New("short block packet")
		}
		h, err := pos.ParseHeader(p.Block[:pos.HeaderSize])
		if err != nil {
			return pos.Hash{}, err
		}
		id, err := h.ID()
		if err != nil {
			return pos.Hash{}, err
		}
		data = append(data, id[:]...)
	case packetTransaction:
		data = append(data, p.Transaction...)
	default:
		return pos.Hash{}, errors.New("packet is not gossip")
	}
	return sha256.Sum256(data), nil
}
