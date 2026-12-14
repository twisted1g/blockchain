package posnode

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"time"

	libp2p "github.com/libp2p/go-libp2p"
	libcrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/p2p/net/connmgr"
	tls "github.com/libp2p/go-libp2p/p2p/security/tls"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"
	ma "github.com/multiformats/go-multiaddr"
	"golang.org/x/time/rate"

	"github.com/twisted1g/blockchain/internal/pos"
)

type peerLimits struct {
	messages *rate.Limiter
	bytes    *rate.Limiter
}

type transport struct {
	host      host.Host
	networkID pos.Hash
	mu        sync.Mutex
	verified  map[peer.ID]*peerLimits
	inflight  map[peer.ID]int
	streams   chan struct{}
	handler   func(context.Context, peer.ID, packet) (packet, error)
}

func newTransport(key libcrypto.PrivKey, listen string, networkID pos.Hash, handler func(context.Context, peer.ID, packet) (packet, error)) (*transport, error) {
	manager, err := connmgr.NewConnManager(8, 32, connmgr.WithGracePeriod(5*time.Second))
	if err != nil {
		return nil, err
	}
	h, err := libp2p.New(libp2p.Identity(key), libp2p.ListenAddrStrings(listen), libp2p.NoTransports, libp2p.Transport(tcp.NewTCPTransport), libp2p.Security(tls.ID, tls.New), libp2p.DisableRelay(), libp2p.ConnectionManager(manager), libp2p.UserAgent("blockchain-pos/1"))
	if err != nil {
		manager.Close()
		return nil, err
	}
	t := &transport{host: h, networkID: networkID, verified: make(map[peer.ID]*peerLimits), inflight: make(map[peer.ID]int), streams: make(chan struct{}, 32), handler: handler}
	h.SetStreamHandler(protocol.ID(protocolName), t.serve)
	return t, nil
}

func (t *transport) remember(id peer.ID) (*peerLimits, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if limits := t.verified[id]; limits != nil {
		return limits, nil
	}
	for old := range t.verified {
		if t.host.Network().Connectedness(old) != network.Connected {
			delete(t.verified, old)
		}
	}
	if len(t.verified) >= 32 {
		return nil, errors.New("PoS peer limit reached")
	}
	limits := &peerLimits{messages: rate.NewLimiter(200, 512), bytes: rate.NewLimiter(8<<20, 4<<20)}
	t.verified[id] = limits
	return limits, nil
}

func (t *transport) peers() []peer.ID {
	t.mu.Lock()
	defer t.mu.Unlock()
	var peers []peer.ID
	for id := range t.verified {
		if t.host.Network().Connectedness(id) == network.Connected {
			peers = append(peers, id)
		} else {
			delete(t.verified, id)
		}
	}
	slices.Sort(peers)
	return peers
}

func (t *transport) addresses() []string {
	var result []string
	for _, addr := range t.host.Addrs() {
		result = append(result, addr.String()+"/p2p/"+t.host.ID().String())
	}
	slices.Sort(result)
	return result
}

func (t *transport) hello(writer io.Writer) error {
	data := append([]byte{1}, t.networkID[:]...)
	_, err := io.Copy(writer, bytes.NewReader(data))
	return err
}

func (t *transport) checkHello(reader io.Reader) error {
	var hello [33]byte
	if _, err := io.ReadFull(reader, hello[:]); err != nil {
		return err
	}
	if hello[0] != 1 || !bytes.Equal(hello[1:], t.networkID[:]) {
		return errors.New("PoS network or protocol version mismatch")
	}
	return nil
}

func (t *transport) serve(stream network.Stream) {
	id := stream.Conn().RemotePeer()
	if !t.acquire(id) {
		stream.Reset()
		return
	}
	defer t.release(id)
	defer stream.Close()
	stream.SetDeadline(time.Now().Add(5 * time.Second))
	if err := t.checkHello(stream); err != nil {
		stream.Reset()
		return
	}
	limits, err := t.remember(stream.Conn().RemotePeer())
	if err != nil {
		stream.Reset()
		return
	}
	if err := t.hello(stream); err != nil {
		stream.Reset()
		return
	}
	p, err := readPacket(stream)
	if err != nil {
		stream.Reset()
		return
	}
	now := time.Now()
	if !limits.messages.AllowN(now, 1) || !limits.bytes.AllowN(now, p.frameBytes) {
		stream.Reset()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	response, err := t.handler(ctx, stream.Conn().RemotePeer(), p)
	if err != nil {
		text := err.Error()
		if len(text) > 256 {
			text = text[:256]
		}
		response = packet{Kind: packetAck, Error: text}
	}
	if err := writePacket(stream, response); err != nil {
		stream.Reset()
	}
}

func (t *transport) acquire(id peer.ID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.inflight[id] >= 8 {
		return false
	}
	select {
	case t.streams <- struct{}{}:
		t.inflight[id]++
		return true
	default:
		return false
	}
}

func (t *transport) release(id peer.ID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	<-t.streams
	t.inflight[id]--
	if t.inflight[id] == 0 {
		delete(t.inflight, id)
	}
}

func (t *transport) request(ctx context.Context, id peer.ID, p packet) (packet, error) {
	stream, err := t.host.NewStream(ctx, id, protocol.ID(protocolName))
	if err != nil {
		return packet{}, err
	}
	defer stream.Close()
	deadline := time.Now().Add(5 * time.Second)
	if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	stream.SetDeadline(deadline)
	if err := t.hello(stream); err != nil {
		stream.Reset()
		return packet{}, err
	}
	if err := t.checkHello(stream); err != nil {
		stream.Reset()
		return packet{}, err
	}
	if _, err := t.remember(id); err != nil {
		stream.Reset()
		return packet{}, err
	}
	if err := writePacket(stream, p); err != nil {
		stream.Reset()
		return packet{}, err
	}
	response, err := readPacket(stream)
	if err != nil {
		stream.Reset()
		return packet{}, err
	}
	if response.Error != "" {
		return packet{}, errors.New(response.Error)
	}
	return response, nil
}

func (t *transport) connect(ctx context.Context, address string) error {
	addr, err := ma.NewMultiaddr(address)
	if err != nil {
		return err
	}
	info, err := peer.AddrInfoFromP2pAddr(addr)
	if err != nil {
		return err
	}
	if info.ID == t.host.ID() {
		return nil
	}
	t.host.Peerstore().AddAddrs(info.ID, info.Addrs, peerstore.PermanentAddrTTL)
	if err := t.host.Connect(ctx, *info); err != nil {
		return err
	}
	_, err = t.request(ctx, info.ID, packet{Kind: packetStatus})
	return err
}
