package posnode

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	libcrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/twisted1g/blockchain/internal/pos"
)

type event struct {
	packet  *packet
	from    peer.ID
	reply   chan eventResult
	timer   *pos.ConsensusTimeout
	propose bool
	height  int64
	round   uint32
	pulse   bool
	retry   bool
}
type eventResult struct {
	transaction TransactionResponse
	err         error
}
type outbound struct {
	peer   peer.ID
	packet packet
}
type timerKey struct {
	height         int64
	round          uint32
	step           pos.ConsensusStep
	propose, retry bool
}

type Node struct {
	config     Config
	ctx        context.Context
	cancel     context.CancelFunc
	store      *pos.ChainStore
	journal    *pos.SQLiteJournal
	core       *pos.DurableConsensus
	transport  *transport
	pool       *mempool
	events     chan event
	outbound   chan outbound
	listener   net.Listener
	http       *http.Server
	wg         sync.WaitGroup
	done       chan struct{}
	started    atomic.Bool
	catchingUp atomic.Bool
	errMu      sync.Mutex
	err        error
	closeOnce  sync.Once
	closeErr   error
}

func NewNode(ctx context.Context, c Config) (*Node, error) {
	if c.Home == "" || c.BlockIntervalMS <= 0 || c.BlockIntervalMS >= c.ProposalTimeoutMS || c.ProposalTimeoutMS > 60_000 || c.VoteTimeoutMS <= 0 || c.VoteTimeoutMS > 60_000 || c.TimeoutDeltaMS <= 0 || c.TimeoutDeltaMS > 60_000 {
		return nil, errors.New("invalid node configuration")
	}
	genesisData, err := readLimited(c.path(c.Genesis), pos.MaxGenesisBytes)
	if err != nil {
		return nil, err
	}
	if _, err := pos.DecodeGenesis(genesisData); err != nil {
		return nil, err
	}
	var genesis pos.Genesis
	if err := json.Unmarshal(genesisData, &genesis); err != nil {
		return nil, err
	}
	var key *mldsa65.PrivateKey
	if c.ValidatorKey != "" {
		key, err = ReadValidator(c.path(c.ValidatorKey))
		if err != nil {
			return nil, err
		}
	}
	networkBytes, err := readLimited(c.path(c.NetworkKey), 4096)
	if err != nil {
		return nil, err
	}
	networkKey, err := libcrypto.UnmarshalPrivateKey(networkBytes)
	if err != nil {
		return nil, err
	}
	store, err := pos.OpenChainStore(filepath.Join(c.Home, "chain.sqlite"), genesis)
	if err != nil {
		return nil, err
	}
	journal, err := pos.OpenConsensusJournal(filepath.Join(c.Home, "consensus.sqlite"))
	if err != nil {
		store.Close()
		return nil, err
	}
	core, err := pos.NewDurableConsensus(store, key, journal, c.timeouts())
	if err != nil {
		journal.Close()
		store.Close()
		return nil, err
	}
	child, cancel := context.WithCancel(ctx)
	n := &Node{config: c, ctx: child, cancel: cancel, store: store, journal: journal, core: core, pool: newMempool(), events: make(chan event, 256), outbound: make(chan outbound, 256), done: make(chan struct{})}
	state, _, _ := store.View()
	tr, err := newTransport(networkKey, c.Listen, state.NetworkID(), n.handlePacket)
	if err != nil {
		cancel()
		journal.Close()
		store.Close()
		return nil, err
	}
	n.transport = tr
	listener, err := net.Listen("tcp", c.RPCListen)
	if err != nil {
		tr.host.Close()
		cancel()
		journal.Close()
		store.Close()
		return nil, err
	}
	n.listener = listener
	n.http = &http.Server{Handler: n.rpcHandler(), ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	return n, nil
}

func (n *Node) RPCAddress() string  { return "http://" + n.listener.Addr().String() }
func (n *Node) Addresses() []string { return n.transport.addresses() }
func (n *Node) Connect(ctx context.Context, address string) error {
	return n.transport.connect(ctx, address)
}
func (n *Node) Store() *pos.ChainStore { return n.store }

func (n *Node) Start() error {
	if !n.started.CompareAndSwap(false, true) {
		return errors.New("node already started")
	}
	out, err := n.core.Start(n.ctx)
	if err != nil {
		n.fail(err)
		close(n.done)
		return err
	}
	n.wg.Add(1)
	go func() { defer n.wg.Done(); n.loop(out) }()
	for i := 0; i < 4; i++ {
		n.wg.Add(1)
		go func() { defer n.wg.Done(); n.sender() }()
	}
	n.wg.Add(1)
	go func() { defer n.wg.Done(); n.heartbeat() }()
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		if err := n.http.Serve(n.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			n.fail(err)
		}
	}()
	return nil
}

func (n *Node) fail(err error) {
	n.errMu.Lock()
	if n.err == nil {
		n.err = err
	}
	n.errMu.Unlock()
	n.cancel()
}
func (n *Node) Wait() error {
	if !n.started.Load() {
		return errors.New("node has not started")
	}
	<-n.done
	n.errMu.Lock()
	defer n.errMu.Unlock()
	return n.err
}
func (n *Node) Close() error {
	n.closeOnce.Do(func() {
		n.cancel()
		n.transport.host.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		n.http.Shutdown(ctx)
		n.listener.Close()
		n.wg.Wait()
		n.closeErr = errors.Join(n.journal.Close(), n.store.Close())
	})
	return n.closeErr
}

func (n *Node) status() (Status, error) {
	view, err := n.core.View()
	if err != nil {
		return Status{}, err
	}
	state, tip := view.State, view.TipID
	height, round, step := view.Height, view.Round, view.Step
	hash := state.Hash()
	networkID := state.NetworkID()
	return Status{Version: 1, ChainID: state.ChainID(), NetworkID: hex.EncodeToString(networkID[:]), PeerID: n.transport.host.ID().String(), Addresses: n.Addresses(), Height: state.Height(), Reserve: state.Reserve(), Supply: state.Supply(), AppHash: hex.EncodeToString(hash[:]), TipID: hex.EncodeToString(tip[:]), ConsensusHeight: height, Round: round, Step: step, Peers: len(n.transport.peers()), CatchingUp: n.catchingUp.Load()}, nil
}

func (n *Node) enqueue(ctx context.Context, e event) (eventResult, error) {
	if !n.started.Load() {
		return eventResult{}, errors.New("node has not started")
	}
	e.reply = make(chan eventResult, 1)
	select {
	case n.events <- e:
	case <-ctx.Done():
		return eventResult{}, ctx.Err()
	case <-n.ctx.Done():
		return eventResult{}, errors.New("node stopped")
	}
	select {
	case result := <-e.reply:
		return result, result.err
	case <-ctx.Done():
		return eventResult{}, ctx.Err()
	case <-n.ctx.Done():
		return eventResult{}, errors.New("node stopped")
	}
}

func (n *Node) Submit(ctx context.Context, data []byte) (TransactionResponse, error) {
	if len(data) == 0 || len(data) > MaxTransactionBytes {
		return TransactionResponse{}, errors.New("invalid transaction size")
	}
	p := packet{Kind: packetTransaction, Transaction: append([]byte(nil), data...)}
	result, err := n.enqueue(ctx, event{packet: &p})
	return result.transaction, err
}

func (n *Node) admit(data []byte) (TransactionResponse, bool, error) {
	hash := pos.TransactionHash(data)
	result := TransactionResponse{Hash: hex.EncodeToString(hash[:]), Status: "pending", Log: "accepted"}
	if len(data) == 0 || len(data) > MaxTransactionBytes {
		return result, false, errors.New("invalid transaction size")
	}
	if record, err := n.store.FindTransaction(n.ctx, hash); err == nil {
		return transactionResponse(record, true), false, nil
	} else if !errors.Is(err, pos.ErrNotFound) {
		return result, false, err
	}
	if n.pool.has(hash) {
		return result, false, nil
	}
	state, _, err := n.store.View()
	if err != nil {
		return result, false, err
	}
	h, err := state.PrepareHeight()
	if err != nil {
		return result, false, err
	}
	code := h.CheckTransaction(data)
	if code != 0 {
		result.Status = "rejected"
		result.Code = uint32(code)
		result.Log = code.String()
		return result, false, nil
	}
	added, err := n.pool.add(data)
	return result, added, err
}

func (n *Node) handlePacket(ctx context.Context, from peer.ID, p packet) (packet, error) {
	if !n.started.Load() {
		return packet{}, errors.New("node has not started")
	}
	switch p.Kind {
	case packetStatus:
		status, err := n.status()
		return packet{Kind: packetStatus, Status: &status}, err
	case packetGetBlock:
		block, err := n.store.Block(ctx, p.Height)
		if err != nil {
			return packet{}, err
		}
		return commitPacket(block)
	case packetRequest:
		state, _, err := n.store.View()
		if err != nil {
			return packet{}, err
		}
		if p.Height <= state.Height() {
			record, err := n.store.Block(ctx, p.Height)
			if err != nil {
				return packet{}, err
			}
			id, _ := record.Block.Header.ID()
			if id != p.ID {
				return packet{}, pos.ErrNotFound
			}
			return commitPacket(record)
		}
		envelope, err := n.core.Cached(p.Height, p.Round, p.ID)
		if err != nil {
			return packet{}, err
		}
		if envelope.Proposal.Height != 0 {
			return proposalPacket(envelope)
		}
		if p.WantProposal {
			return packet{}, pos.ErrNotFound
		}
		data, err := envelope.Block.MarshalBinary()
		return packet{Kind: packetBlock, Block: data}, err
	case packetProposal, packetVote, packetCertificate, packetBlock, packetTransaction, packetCommit:
		_, err := n.enqueue(ctx, event{packet: &p, from: from})
		return packet{Kind: packetAck}, err
	default:
		return packet{}, errors.New("unexpected request kind")
	}
}

func (n *Node) send(id peer.ID, p packet) {
	select {
	case n.outbound <- outbound{peer: id, packet: p}:
	default:
	}
}
func (n *Node) broadcast(p packet, except peer.ID) {
	for _, id := range n.transport.peers() {
		if id != except {
			n.send(id, p)
		}
	}
}

func (n *Node) sender() {
	for {
		select {
		case <-n.ctx.Done():
			return
		case job := <-n.outbound:
			ctx, cancel := context.WithTimeout(n.ctx, 3*time.Second)
			reply, err := n.transport.request(ctx, job.peer, job.packet)
			if err == nil && reply.Kind != packetAck && reply.Kind != packetStatus {
				_, _ = n.handlePacket(ctx, job.peer, reply)
			}
			cancel()
		}
	}
}

func (n *Node) heartbeat() {
	connect := func() {
		var wg sync.WaitGroup
		for _, address := range n.config.Bootstrap {
			wg.Add(1)
			go func(address string) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(n.ctx, 2*time.Second)
				defer cancel()
				_ = n.Connect(ctx, address)
			}(address)
		}
		wg.Wait()
	}
	connect()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-ticker.C:
			select {
			case n.events <- event{pulse: true}:
			case <-n.ctx.Done():
				return
			}
			for _, id := range n.transport.peers() {
				ctx, cancel := context.WithTimeout(n.ctx, 2*time.Second)
				response, err := n.transport.request(ctx, id, packet{Kind: packetStatus})
				cancel()
				if err != nil || response.Status == nil {
					continue
				}
				state, _, err := n.store.View()
				if err != nil {
					n.fail(err)
					return
				}
				if response.Status.Height <= state.Height() {
					continue
				}
				n.catchingUp.Store(true)
				for count := 0; count < pos.MaxSyncBatch; count++ {
					state, _, err = n.store.View()
					if err != nil {
						n.fail(err)
						return
					}
					if state.Height() >= response.Status.Height {
						break
					}
					ctx, cancel := context.WithTimeout(n.ctx, 4*time.Second)
					block, err := n.transport.request(ctx, id, packet{Kind: packetGetBlock, Height: state.Height() + 1})
					if err == nil {
						_, err = n.handlePacket(ctx, id, block)
					}
					cancel()
					if err != nil {
						break
					}
				}
				n.catchingUp.Store(false)
			}
			connect()
		}
	}
}

func (n *Node) loop(initial pos.ConsensusOutput) {
	defer close(n.done)
	timers := make(map[timerKey]*time.Timer)
	defer func() {
		for _, timer := range timers {
			timer.Stop()
		}
	}()
	pending := make(map[pos.ConsensusRequest]int64)
	seen := make(map[pos.Hash]bool)
	var seenOrder []pos.Hash
	remember := func(p packet) {
		id, err := packetID(p)
		if err != nil || seen[id] {
			return
		}
		if len(seenOrder) >= 4096 {
			delete(seen, seenOrder[0])
			seenOrder = seenOrder[1:]
		}
		seen[id] = true
		seenOrder = append(seenOrder, id)
	}
	schedule := func(key timerKey, after time.Duration, e event) {
		if timers[key] != nil {
			return
		}
		timers[key] = time.AfterFunc(after, func() {
			select {
			case n.events <- e:
			case <-n.ctx.Done():
			}
		})
	}
	emit := func(out pos.ConsensusOutput) error {
		height, round, _, err := n.core.Position()
		if err != nil {
			return err
		}
		if out.Commit != nil {
			state, _, err := n.store.View()
			if err != nil {
				return err
			}
			if err := n.pool.recheck(state, out.Commit.Block.Transactions); err != nil {
				return err
			}
			for key, timer := range timers {
				if key.height < height {
					timer.Stop()
					delete(timers, key)
				}
			}
			for req, h := range pending {
				if h < height {
					delete(pending, req)
				}
			}
			record := pos.CommittedBlock{Block: out.Commit.Block, Proposal: out.Commit.Proposal, ValidRound: out.Commit.ValidRound, Certificate: out.Commit.Certificate}
			p, err := commitPacket(record)
			if err != nil {
				return err
			}
			remember(p)
			n.broadcast(p, "")
		}
		for _, envelope := range out.Proposals {
			p, err := proposalPacket(envelope)
			if err != nil {
				return err
			}
			remember(p)
			n.broadcast(p, "")
		}
		for _, vote := range out.Votes {
			data, err := vote.MarshalBinary()
			if err != nil {
				return err
			}
			p := packet{Kind: packetVote, Vote: data}
			remember(p)
			n.broadcast(p, "")
		}
		for _, c := range out.Certificates {
			data, err := c.MarshalBinary()
			if err != nil {
				return err
			}
			p := packet{Kind: packetCertificate, Certificate: data}
			remember(p)
			n.broadcast(p, "")
		}
		for _, timer := range out.Timers {
			copy := timer
			schedule(timerKey{height: timer.Height, round: timer.Round, step: timer.Step}, timer.After, event{timer: &copy})
		}
		for _, req := range out.Requests {
			requestHeight := height
			if out.Commit != nil {
				requestHeight = out.Commit.Block.Header.Height
			}
			pending[req] = requestHeight
			n.broadcast(packet{Kind: packetRequest, Height: requestHeight, Round: req.Round, ID: req.BlockID, WantProposal: req.Proposal}, "")
		}
		if out.NeedProposal {
			schedule(timerKey{height: height, round: round, propose: true}, time.Duration(n.config.BlockIntervalMS)*time.Millisecond, event{propose: true, height: height, round: round})
		}
		return nil
	}
	if err := emit(initial); err != nil {
		n.fail(err)
		return
	}
	for {
		select {
		case <-n.ctx.Done():
			return
		case ev := <-n.events:
			var out pos.ConsensusOutput
			var err error
			result := eventResult{}
			if ev.packet != nil {
				p := *ev.packet
				id, idErr := packetID(p)
				if idErr != nil {
					err = idErr
				} else if seen[id] {
					if p.Kind == packetTransaction {
						result.transaction, _, err = n.admit(p.Transaction)
					}
					if (p.Kind == packetProposal || p.Kind == packetBlock) && len(p.Block) > 0 {
						var block pos.Block
						block, err = pos.ParseBlock(p.Block)
						if err == nil {
							out, err = n.core.ReceiveBlock(n.ctx, block)
						}
					}
				} else {
					switch p.Kind {
					case packetTransaction:
						var added bool
						result.transaction, added, err = n.admit(p.Transaction)
						if err == nil && result.transaction.Code != 0 {
							err = fmt.Errorf("transaction rejected: %s", result.transaction.Log)
						}
						if err == nil && !added {
							remember(p)
						}
					case packetProposal:
						var envelope pos.ProposalEnvelope
						envelope, err = decodeProposal(p)
						if err == nil {
							out, err = n.core.ReceiveProposal(n.ctx, envelope)
							if err == nil {
								pid := envelope.Proposal.BlockID
								for req := range pending {
									if req.BlockID == pid && (envelope.Block != nil || req.Proposal) {
										delete(pending, req)
									}
								}
							}
						}
					case packetVote:
						var vote pos.Vote
						vote, err = pos.ParseVote(p.Vote)
						if err == nil {
							out, err = n.core.ReceiveVote(n.ctx, vote)
						}
					case packetCertificate:
						var c pos.Certificate
						c, err = pos.ParseCertificate(p.Certificate)
						if err == nil {
							out, err = n.core.ReceiveCertificate(n.ctx, c)
						}
					case packetBlock:
						var block pos.Block
						block, err = pos.ParseBlock(p.Block)
						if err == nil {
							out, err = n.core.ReceiveBlock(n.ctx, block)
							if err == nil {
								bid, _ := block.Header.ID()
								for req := range pending {
									if req.BlockID == bid && !req.Proposal {
										delete(pending, req)
									}
								}
							}
						}
					case packetCommit:
						var record pos.CommittedBlock
						record, err = decodeCommit(p)
						if err == nil {
							out, err = n.core.Import(n.ctx, record)
						}
					}
					if err == nil {
						remember(p)
						n.broadcast(p, ev.from)
					}
				}
			} else if ev.timer != nil {
				key := timerKey{height: ev.timer.Height, round: ev.timer.Round, step: ev.timer.Step}
				delete(timers, key)
				out, err = n.core.Timeout(n.ctx, *ev.timer)
			} else if ev.propose {
				delete(timers, timerKey{height: ev.height, round: ev.round, propose: true})
				height, round, step, positionErr := n.core.Position()
				err = positionErr
				if err == nil && height == ev.height && round == ev.round && step == pos.StepPropose {
					out, err = n.core.Propose(n.ctx, n.pool.selectTransactions(), time.Now().UnixMilli())
				}
			} else if ev.retry {
				height, _, _, _ := n.core.Position()
				delete(timers, timerKey{height: height, retry: true})
				out, err = n.core.RetryCommit(n.ctx)
			} else if ev.pulse {
				out, err = n.core.Gossip()
				for i, data := range n.pool.selectTransactions() {
					if i == 32 {
						break
					}
					n.broadcast(packet{Kind: packetTransaction, Transaction: data}, "")
				}
				for req, height := range pending {
					n.broadcast(packet{Kind: packetRequest, Height: height, Round: req.Round, ID: req.BlockID, WantProposal: req.Proposal}, "")
				}
			}
			if err == nil {
				err = emit(out)
			}
			result.err = err
			if ev.reply != nil {
				ev.reply <- result
			}
			if err != nil {
				height, _, step, health := n.core.Position()
				if health != nil {
					n.fail(err)
					return
				}
				if step == pos.StepCommit {
					schedule(timerKey{height: height, retry: true}, 500*time.Millisecond, event{retry: true})
				}
			}
		}
	}
}
