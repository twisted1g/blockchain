package posnode

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/twisted1g/blockchain/internal/pos"
)

func TestPacketSizeAndStrictEncoding(t *testing.T) {
	for _, size := range []uint32{0, MaxFrameBytes + 1} {
		prefix := binary.BigEndian.AppendUint32(nil, size)
		if _, err := readPacket(bytes.NewReader(prefix)); err == nil {
			t.Fatal("accepted invalid frame length")
		}
	}
	data := []byte(`{"kind":2,"unknown":true}`)
	frame := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	frame = append(frame, data...)
	if _, err := readPacket(bytes.NewReader(frame)); err == nil {
		t.Fatal("accepted unknown packet field")
	}
	// The transport accommodates the largest block plus two 64-signature proofs.
	certificate := pos.Certificate{Height: 1, Step: pos.Precommit}
	for i := 0; i < 64; i++ {
		certificate.Entries = append(certificate.Entries, pos.CertificateEntry{ValidatorID: pos.ValidatorID{byte(i)}})
	}
	encoded, err := certificate.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	p := packet{Kind: packetCommit, Block: make([]byte, pos.MaxBlockBytes), Proposal: make([]byte, 3500), Certificate: encoded, Valid: encoded}
	var buffer bytes.Buffer
	if err := writePacket(&buffer, p); err != nil {
		t.Fatal("maximum legal bundle cannot fit transport", err)
	}
	decoded, err := readPacket(&buffer)
	if err != nil || len(decoded.Block) != pos.MaxBlockBytes {
		t.Fatal("maximum packet did not round trip", err)
	}
	if err := writePacket(&buffer, packet{Kind: packetBlock, Block: make([]byte, MaxFrameBytes)}); err == nil {
		t.Fatal("encoded an excessive packet")
	}
}

func TestTransportStreamBudgets(t *testing.T) {
	tr := &transport{inflight: make(map[peer.ID]int), streams: make(chan struct{}, 32)}
	for i := 0; i < 4; i++ {
		id := peer.ID(string(rune('a' + i)))
		for j := 0; j < 8; j++ {
			if !tr.acquire(id) {
				t.Fatal("stream budget exhausted too early")
			}
		}
		if tr.acquire(id) {
			t.Fatal("one peer consumed another peer's stream budget")
		}
	}
	if tr.acquire(peer.ID("extra")) {
		t.Fatal("global stream budget was exceeded")
	}
	for i := 0; i < 4; i++ {
		for j := 0; j < 8; j++ {
			tr.release(peer.ID(string(rune('a' + i))))
		}
	}
	if len(tr.inflight) != 0 || !tr.acquire(peer.ID("next")) {
		t.Fatal("stream budget was not reclaimed")
	}
	tr.release(peer.ID("next"))
}

func FuzzReadPacket(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0, 0, 0, 0})
	var buffer bytes.Buffer
	if err := writePacket(&buffer, packet{Kind: packetStatus}); err != nil {
		f.Fatal(err)
	}
	f.Add(buffer.Bytes())
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > MaxFrameBytes+4 {
			return
		}
		p, err := readPacket(bytes.NewReader(data))
		if err != nil {
			return
		}
		var out bytes.Buffer
		if err := writePacket(&out, p); err != nil {
			t.Fatal(err)
		}
		if _, err := readPacket(&out); err != nil {
			t.Fatal(err)
		}
	})
}
