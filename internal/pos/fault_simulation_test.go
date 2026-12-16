package pos

import (
	"bufio"
	"bytes"
	"container/heap"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"hash"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/twisted1g/blockchain/internal/ledger"
)

var faultSeed = flag.Int64("pos-fault-seed", 1, "first deterministic network fault seed")
var faultRuns = flag.Int("pos-fault-runs", 2, "number of network fault seeds")
var faultDir = flag.String("pos-fault-dir", "", "artifact parent directory (default: repository .cache/pos-faults)")

const faultGoal int64 = 18

type faultEvent struct {
	at, order            int64
	kind                 string
	from, to, generation int
	height               int64
	round                uint32
	proposal             *ProposalEnvelope
	block                *Block
	vote                 *Vote
	certificate          *Certificate
	request              *ConsensusRequest
	committed            *CommittedBlock
	timer                ConsensusTimeout
}

type faultQueue []faultEvent

func (q faultQueue) Len() int { return len(q) }
func (q faultQueue) Less(i, j int) bool {
	return q[i].at < q[j].at || q[i].at == q[j].at && q[i].order < q[j].order
}
func (q faultQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *faultQueue) Push(x any)   { *q = append(*q, x.(faultEvent)) }
func (q *faultQueue) Pop() any {
	old := *q
	last := old[len(old)-1]
	*q = old[:len(old)-1]
	return last
}

type faultTrace struct {
	Tick   int64  `json:"tick"`
	Event  string `json:"event"`
	From   int    `json:"from"`
	To     int    `json:"to"`
	Kind   string `json:"kind,omitempty"`
	Height int64  `json:"height,omitempty"`
	Round  uint32 `json:"round,omitempty"`
	ID     string `json:"id,omitempty"`
	Detail string `json:"detail,omitempty"`
}

type faultStats struct{ Dropped, Duplicated, Reordered, Restarts, Imports, Commits int }
type faultCommit struct{ ID, AppHash Hash }
type faultNode struct {
	core                   *DurableConsensus
	store                  *ChainStore
	journal                *SQLiteJournal
	path                   string
	online                 bool
	generation             int
	lastHeight, actionBase int64
	nonces                 map[ledger.Address]int64
	proposals              map[string]bool
	crashed                bool
}
type faultCrash struct{ node int }
type faultJournal struct {
	ConsensusJournal
	sim  *faultSimulation
	node int
}

func (j *faultJournal) Save(snapshot ConsensusSnapshot) error {
	if err := j.ConsensusJournal.Save(snapshot); err != nil {
		return err
	}
	s := j.sim
	n := s.nodes[j.node]
	s.auditSnapshot(j.node, snapshot)
	if n.crashed {
		return nil
	}
	cut := ""
	for _, data := range snapshot.OwnVotes {
		v, err := ParseVote(data)
		s.must(err)
		if j.node == 3 && v.Height >= 2 && v.Step == Prevote {
			cut = "after durable prevote"
		}
		if j.node == 1 && v.Height >= 5 && v.Step == Precommit {
			cut = "after durable precommit"
		}
		if j.node == 4 && v.Height >= 16 && v.Step == Precommit {
			cut = "new validator after durable precommit"
		}
	}
	if j.node == 2 && n.actionBase >= 8 && snapshot.Height == n.actionBase+2 && snapshot.Step == StepPropose {
		cut = "after application commit and next-height checkpoint"
	}
	if cut != "" {
		n.crashed = true
		s.record(faultTrace{Event: "crash-cut", To: j.node, Height: snapshot.Height, Round: snapshot.Round, Detail: cut})
		panic(faultCrash{j.node})
	}
	return nil
}

type faultSimulation struct {
	t                *testing.T
	ctx              context.Context
	f                stateFixture
	nodes            []*faultNode
	random           *rand.Rand
	queue            faultQueue
	now, sequence    int64
	lastDelivery     [5][5]int64
	partitionCeiling int64
	split, reliable  bool
	halt             []int64
	canonical        map[int64]faultCommit
	signatures       map[string][]byte
	stats            faultStats
	encoder          *json.Encoder
	digest           hash.Hash
	artifact         string
	complete         bool
}

func (s *faultSimulation) must(err error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatalf("tick=%d artifacts=%s: %v", s.now, s.artifact, err)
	}
}
func (s *faultSimulation) record(e faultTrace) { e.Tick = s.now; s.must(s.encoder.Encode(e)) }
func (s *faultSimulation) push(e faultEvent) {
	s.sequence++
	e.order = s.sequence
	heap.Push(&s.queue, e)
}
func (s *faultSimulation) linked(a, b int) bool { return !s.split || (a < 2) == (b < 2) }

func (s *faultSimulation) wire(e faultEvent) {
	if !s.nodes[e.from].online || !s.linked(e.from, e.to) || (!s.reliable && s.random.Intn(100) < 12) {
		s.stats.Dropped++
		s.record(faultTrace{Event: "drop-send", From: e.from, To: e.to, Kind: e.kind, Height: e.height})
		return
	}
	delay := int64(1)
	if !s.reliable {
		delay += int64(s.random.Intn(6))
	}
	e.at = s.now + delay
	s.record(faultTrace{Event: "send", From: e.from, To: e.to, Kind: e.kind, Height: e.height, Detail: fmt.Sprintf("due=%d", e.at)})
	s.push(e)
	if !s.reliable && s.random.Intn(100) < 20 {
		s.stats.Duplicated++
		e.at += int64(s.random.Intn(6))
		s.push(e)
		s.record(faultTrace{Event: "duplicate", From: e.from, To: e.to, Kind: e.kind, Height: e.height, Detail: fmt.Sprintf("due=%d", e.at)})
	}
}

func (s *faultSimulation) auditSignature(node int, slot string, data []byte) {
	key := fmt.Sprintf("%d/%s", node, slot)
	if previous, ok := s.signatures[key]; ok && !bytes.Equal(previous, data) {
		s.t.Fatalf("node%d signed twice at %s; artifacts=%s", node, slot, s.artifact)
	}
	if _, ok := s.signatures[key]; !ok {
		s.signatures[key] = bytes.Clone(data)
		id := sha256.Sum256(data)
		s.record(faultTrace{Event: "signature", To: node, Kind: slot, ID: hex.EncodeToString(id[:])})
	}
}
func (s *faultSimulation) auditSnapshot(node int, snapshot ConsensusSnapshot) {
	for _, data := range snapshot.OwnVotes {
		v, err := ParseVote(data)
		s.must(err)
		s.auditSignature(node, fmt.Sprintf("vote/%d/%d/%d", v.Height, v.Round, v.Step), data)
	}
	for _, data := range snapshot.OwnProposals {
		p, err := ParseProposal(data)
		s.must(err)
		s.auditSignature(node, fmt.Sprintf("proposal/%d/%d", p.Height, p.Round), data)
	}
}

func (s *faultSimulation) open(i int) {
	n := s.nodes[i]
	var err error
	n.store, err = OpenChainStore(filepath.Join(n.path, "chain.sqlite"), s.f.genesis)
	s.must(err)
	n.journal, err = OpenConsensusJournal(filepath.Join(n.path, "votes.sqlite"))
	s.must(err)
	n.core, err = NewDurableConsensus(n.store, s.f.validators[i], &faultJournal{n.journal, s, i}, ConsensusTimeouts{40 * time.Millisecond, 40 * time.Millisecond, 40 * time.Millisecond, 10 * time.Millisecond})
	s.must(err)
	n.online = true
	n.generation++
	n.proposals = make(map[string]bool)
	s.record(faultTrace{Event: "open", To: i})
	s.inspect(i)
	s.apply(i, func() (ConsensusOutput, error) { return n.core.Start(s.ctx) })
}

func (s *faultSimulation) apply(i int, fn func() (ConsensusOutput, error)) {
	n := s.nodes[i]
	state, _, err := n.store.View()
	s.must(err)
	n.actionBase = state.Height()
	defer func() {
		if p := recover(); p != nil {
			cut, ok := p.(faultCrash)
			if !ok || cut.node != i {
				panic(p)
			}
			s.inspect(i)
			s.must(n.journal.Close())
			s.must(n.store.Close())
			n.online = false
			n.generation++
			s.stats.Restarts++
			s.push(faultEvent{at: s.now + 7, kind: "restart", to: i})
		}
	}()
	out, err := fn()
	s.must(err)
	s.inspect(i)
	s.output(i, out)
}

func (s *faultSimulation) inspect(i int) {
	n := s.nodes[i]
	state, tip, err := n.store.View()
	s.must(err)
	if state.Height() < n.lastHeight {
		s.t.Fatalf("node%d rolled back committed history", i)
	}
	if s.split && state.Height() > s.partitionCeiling {
		s.t.Fatalf("node%d advanced beyond in-flight certificates without quorum: %d > %d", i, state.Height(), s.partitionCeiling)
	}
	for h := n.lastHeight + 1; h <= state.Height(); h++ {
		r, err := n.store.Block(s.ctx, h)
		s.must(err)
		id, err := r.Block.Header.ID()
		s.must(err)
		got := faultCommit{id, r.Block.Header.AppHash}
		if other, ok := s.canonical[h]; ok && got != other {
			s.t.Fatalf("conflicting commit at %d node%d: %x != %x; artifacts=%s", h, i, id, other.ID, s.artifact)
		}
		s.canonical[h] = got
		if len(r.Block.Transactions) != 1 || len(r.Results) != 1 {
			s.t.Fatalf("scenario transaction lost at height %d", h)
		}
		for _, result := range r.Results {
			if result.Code != 0 {
				s.t.Fatalf("scheduled valid transaction failed at %d: %s", h, result.Code)
			}
		}
		s.stats.Commits++
		s.record(faultTrace{Event: "commit", To: i, Height: h, ID: hex.EncodeToString(id[:]), Detail: fmt.Sprintf("app_hash=%x", got.AppHash)})
	}
	n.lastHeight = state.Height()
	if state.Height() > 0 && (s.canonical[state.Height()].ID != tip || s.canonical[state.Height()].AppHash != state.Hash()) {
		s.t.Fatal("published tip differs from committed state")
	}
	total := int64(0)
	add := func(amount int64) {
		if amount < 0 || amount > s.f.state.Supply() || total > s.f.state.Supply()-amount {
			s.t.Fatalf("invalid funds at node%d height%d", i, state.Height())
		}
		total += amount
	}
	add(state.Reserve())
	for _, a := range state.Accounts() {
		add(a.Balance)
	}
	for _, r := range state.Registry() {
		add(r.ActiveStake)
		if r.PendingKind == Bond {
			add(r.PendingAmount)
		}
	}
	if total != s.f.state.Supply() || state.Supply() != total {
		s.t.Fatalf("supply changed at node%d height%d: %d", i, state.Height(), total)
	}
	for _, owner := range s.f.owners {
		nonce := state.Account(owner).Nonce
		if nonce < n.nonces[owner] {
			s.t.Fatal("nonce rolled back")
		}
		n.nonces[owner] = nonce
	}
	for j, key := range s.f.validators {
		want := int64(1000)
		if j == 0 && state.Height() >= 10 && state.Height() < 13 {
			want = 2000
		}
		if j == 4 {
			want = 0
			if state.Height() >= 4 && state.Height() < 7 {
				want = 2000
			}
			if state.Height() >= 16 {
				want = 1000
			}
		}
		if got := state.Registry()[IDFromPublicKey(publicKey(key))].ActiveStake; got != want {
			s.t.Fatalf("node%d validator%d stake at %d = %d, want %d", i, j, state.Height(), got, want)
		}
	}
}

func (s *faultSimulation) output(from int, out ConsensusOutput) {
	n := s.nodes[from]
	v, err := n.core.View()
	s.must(err)
	if out.NeedProposal && v.Height <= faultGoal {
		slot := fmt.Sprintf("%d/%d", v.Height, v.Round)
		if !n.proposals[slot] {
			n.proposals[slot] = true
			s.push(faultEvent{at: s.now + 1, kind: "propose", to: from, height: v.Height, round: v.Round, generation: n.generation})
		}
	}
	for _, timer := range out.Timers {
		s.push(faultEvent{at: s.now + int64(timer.After/time.Millisecond), kind: "timeout", to: from, timer: timer, generation: n.generation})
	}
	for to := range s.nodes {
		if to == from {
			continue
		}
		for _, p := range out.Proposals {
			copy := p
			block := copy.Block
			copy.Block = nil
			s.wire(faultEvent{kind: "proposal", from: from, to: to, height: p.Proposal.Height, proposal: &copy})
			if block != nil {
				s.wire(faultEvent{kind: "block", from: from, to: to, height: block.Header.Height, block: block})
			}
		}
		for _, vote := range out.Votes {
			copy := vote
			s.wire(faultEvent{kind: "vote", from: from, to: to, height: vote.Height, vote: &copy})
		}
		for _, cert := range out.Certificates {
			copy := *cloneCertificate(&cert)
			s.wire(faultEvent{kind: "certificate", from: from, to: to, height: cert.Height, certificate: &copy})
		}
		for _, request := range out.Requests {
			copy := request
			s.wire(faultEvent{kind: "request", from: from, to: to, height: v.Height, request: &copy})
		}
	}
}

func (s *faultSimulation) transactions(state *State) [][]byte {
	h := state.Height() + 1
	owner := 0
	kind := uint8(0)
	amount := int64(3)
	switch h {
	case 2:
		owner = 4
		kind = Bond
		amount = 2000
	case 5:
		owner = 4
		kind = Unbond
		amount = 2000
	case 8:
		kind = Bond
		amount = 1000
	case 11:
		kind = Unbond
		amount = 1000
	case 14:
		owner = 4
		kind = Bond
		amount = 1000
	}
	nonce := state.Account(s.f.owners[owner]).Nonce
	if kind != 0 {
		tx := StakeTransaction{ChainID: state.ChainID(), Kind: kind, WalletKey: publicKey(s.f.wallets[owner]), ValidatorKey: publicKey(s.f.validators[owner]), Amount: amount, Nonce: nonce}
		if kind == Bond {
			s.must(mldsa65.SignTo(s.f.validators[owner], tx.ownershipBytes(state.NetworkID()), nil, false, tx.OwnershipSignature[:]))
		}
		body, err := tx.body()
		s.must(err)
		s.must(mldsa65.SignTo(s.f.wallets[owner], body, nil, false, tx.WalletSignature[:]))
		raw, err := tx.MarshalBinary()
		s.must(err)
		return [][]byte{raw}
	}
	tx := ledger.Transaction{Version: 2, ChainID: state.ChainID(), SenderKey: publicKey(s.f.wallets[0]), Recipient: s.f.owners[1], Amount: amount, Nonce: nonce}
	body, err := tx.SigningBytes()
	s.must(err)
	s.must(mldsa65.SignTo(s.f.wallets[0], body, nil, false, tx.Signature[:]))
	raw, err := tx.MarshalBinary()
	s.must(err)
	return [][]byte{raw}
}

func (s *faultSimulation) pulse() {
	for from, n := range s.nodes {
		if !n.online {
			continue
		}
		out, err := n.core.Gossip()
		s.must(err)
		s.output(from, out)
		state, _, err := n.store.View()
		s.must(err)
		for to, peer := range s.nodes {
			if to == from || !peer.online {
				continue
			}
			other, _, err := peer.store.View()
			s.must(err)
			if other.Height() < state.Height() {
				record, err := n.store.Block(s.ctx, other.Height()+1)
				s.must(err)
				s.wire(faultEvent{kind: "import", from: from, to: to, height: record.Block.Header.Height, committed: &record})
			}
		}
	}
	s.push(faultEvent{at: s.now + 10, kind: "pulse"})
}

func (s *faultSimulation) deliver(e faultEvent) {
	n := s.nodes[e.to]
	if e.kind == "restart" {
		s.open(e.to)
		return
	}
	if !n.online {
		return
	}
	if e.kind == "timeout" || e.kind == "propose" {
		if e.generation != n.generation {
			return
		}
		if e.kind == "timeout" {
			s.record(faultTrace{Event: "timeout", To: e.to, Height: e.timer.Height, Round: e.timer.Round, Detail: fmt.Sprint(e.timer.Step)})
			s.apply(e.to, func() (ConsensusOutput, error) { return n.core.Timeout(s.ctx, e.timer) })
			return
		}
		v, err := n.core.View()
		s.must(err)
		if v.Height != e.height || v.Round != e.round || v.Step != StepPropose {
			return
		}
		s.record(faultTrace{Event: "propose", To: e.to, Height: v.Height, Round: v.Round})
		s.apply(e.to, func() (ConsensusOutput, error) { return n.core.Propose(s.ctx, s.transactions(v.State), s.now+1) })
		return
	}
	if !s.linked(e.from, e.to) {
		s.stats.Dropped++
		s.record(faultTrace{Event: "drop-delivery", From: e.from, To: e.to, Kind: e.kind, Height: e.height})
		return
	}
	if e.order < s.lastDelivery[e.from][e.to] {
		s.stats.Reordered++
	}
	s.lastDelivery[e.from][e.to] = e.order
	s.record(faultTrace{Event: "deliver", From: e.from, To: e.to, Kind: e.kind, Height: e.height, Detail: fmt.Sprintf("packet=%d", e.order)})
	v, err := n.core.View()
	s.must(err)
	if e.kind == "import" {
		if e.height != v.Height {
			return
		}
		s.stats.Imports++
		s.apply(e.to, func() (ConsensusOutput, error) { return n.core.Import(s.ctx, *e.committed) })
		return
	}
	if e.height != v.Height {
		return
	}
	switch e.kind {
	case "proposal":
		s.apply(e.to, func() (ConsensusOutput, error) { return n.core.ReceiveProposal(s.ctx, *e.proposal) })
	case "block":
		s.apply(e.to, func() (ConsensusOutput, error) { return n.core.ReceiveBlock(s.ctx, *e.block) })
	case "vote":
		s.apply(e.to, func() (ConsensusOutput, error) { return n.core.ReceiveVote(s.ctx, *e.vote) })
	case "certificate":
		s.apply(e.to, func() (ConsensusOutput, error) { return n.core.ReceiveCertificate(s.ctx, *e.certificate) })
	case "request":
		p, err := n.core.Cached(e.height, e.request.Round, e.request.BlockID)
		if err == ErrNotFound {
			return
		}
		s.must(err)
		if e.request.Proposal && p.Proposal.Height != 0 {
			s.wire(faultEvent{kind: "proposal", from: e.to, to: e.from, height: e.height, proposal: &p})
		} else if p.Block != nil {
			s.wire(faultEvent{kind: "block", from: e.to, to: e.from, height: e.height, block: p.Block})
		}
	default:
		s.t.Fatalf("unknown fault event %s", e.kind)
	}
}

func runFaultSimulation(t *testing.T, seed int64) (faultStats, []byte) {
	t.Helper()
	base := *faultDir
	if base == "" {
		root, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		for {
			if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
				break
			}
			parent := filepath.Dir(root)
			if parent == root {
				t.Fatal("cannot find repository root")
			}
			root = parent
		}
		base = filepath.Join(root, ".cache", "pos-faults")
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	artifact, err := os.MkdirTemp(base, fmt.Sprintf("seed-%d-", seed))
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(artifact, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	buffer := bufio.NewWriter(file)
	digest := sha256.New()
	f := fixture(t, 1000, 1000, 1000, 1000, 1000)
	f.genesis.Validators = f.genesis.Validators[:4]
	f.state, err = NewState(f.genesis)
	if err != nil {
		t.Fatal(err)
	}
	s := &faultSimulation{t: t, ctx: context.Background(), f: f, random: rand.New(rand.NewSource(seed)), canonical: make(map[int64]faultCommit), signatures: make(map[string][]byte), encoder: json.NewEncoder(io.MultiWriter(buffer, digest)), digest: digest, artifact: artifact}
	defer func() {
		for _, n := range s.nodes {
			if n.online {
				if err := n.journal.Close(); err != nil {
					t.Error(err)
				}
				if err := n.store.Close(); err != nil {
					t.Error(err)
				}
			}
		}
		if err := buffer.Flush(); err != nil {
			t.Error(err)
		}
		if err := file.Close(); err != nil {
			t.Error(err)
		}
		result, err := json.MarshalIndent(struct {
			Complete bool       `json:"complete"`
			Tick     int64      `json:"last_tick"`
			Stats    faultStats `json:"stats"`
			Digest   string     `json:"trace_sha256"`
		}{s.complete && !t.Failed(), s.now, s.stats, hex.EncodeToString(s.digest.Sum(nil))}, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(artifact, "result.json"), result, 0600)
		}
		if err != nil {
			t.Error(err)
		}
		t.Logf("seed=%d artifacts=%s stats=%+v", seed, artifact, s.stats)
	}()
	manifest, err := json.MarshalIndent(struct {
		Version int     `json:"scenario_version"`
		Seed    int64   `json:"seed"`
		Goal    int64   `json:"goal_height"`
		Go      string  `json:"go_version"`
		Genesis Genesis `json:"genesis"`
	}{1, seed, faultGoal, runtime.Version(), f.genesis}, "", "  ")
	s.must(err)
	s.must(os.WriteFile(filepath.Join(artifact, "scenario.json"), manifest, 0600))
	s.record(faultTrace{Event: "scenario", Detail: fmt.Sprintf("version=1 seed=%d goal=%d", seed, faultGoal)})
	for i := 0; i < 5; i++ {
		p := filepath.Join(artifact, fmt.Sprintf("node%d", i))
		s.must(os.Mkdir(p, 0700))
		s.nodes = append(s.nodes, &faultNode{path: p, nonces: make(map[ledger.Address]int64)})
	}
	for i := range s.nodes {
		s.open(i)
	}
	s.push(faultEvent{at: 10, kind: "pulse"})
	s.push(faultEvent{at: 60, kind: "split"})
	s.push(faultEvent{at: 90, kind: "halt-sample"})
	s.push(faultEvent{at: 120, kind: "heal"})
	s.push(faultEvent{at: 200, kind: "reliable"})
	finished := false
	for count := 0; count < 50000 && s.queue.Len() > 0; count++ {
		e := heap.Pop(&s.queue).(faultEvent)
		s.now = e.at
		if s.now > 6000 {
			break
		}
		switch e.kind {
		case "pulse":
			s.pulse()
		case "split":
			// A quorum formed before disconnection may still finish its current
			// height. Catch-up to such a certificate is not a new quorum.
			for _, n := range s.nodes {
				s.partitionCeiling = max(s.partitionCeiling, n.lastHeight+1)
				if !n.online {
					continue
				}
				state, _, err := n.store.View()
				s.must(err)
				h, err := state.PrepareHeight()
				s.must(err)
				var weights [2]int64
				for i, key := range s.f.validators {
					v, _ := h.Validators().Lookup(IDFromPublicKey(publicKey(key)))
					group := 0
					if i >= 2 {
						group = 1
					}
					weights[group] += v.Stake
				}
				if weights[0] >= h.Validators().Quorum() || weights[1] >= h.Validators().Quorum() {
					t.Fatal("scenario partition contains a quorum")
				}
			}
			s.split = true
			s.record(faultTrace{Event: "split", Detail: fmt.Sprintf("{0,1} | {2,3,4}; in-flight ceiling=%d", s.partitionCeiling)})
		case "halt-sample":
			s.halt = make([]int64, len(s.nodes))
			for i, n := range s.nodes {
				s.halt[i] = n.lastHeight
			}
			s.record(faultTrace{Event: "halt-sample", Detail: fmt.Sprint(s.halt)})
		case "heal":
			s.split = false
			s.record(faultTrace{Event: "heal"})
		case "reliable":
			s.reliable = true
			s.record(faultTrace{Event: "reliable"})
		default:
			s.deliver(e)
		}
		if s.reliable {
			finished = true
			for i, n := range s.nodes {
				if !n.online || n.lastHeight < faultGoal || (i > 0 && !n.crashed) {
					finished = false
				}
			}
			if finished {
				break
			}
		}
	}
	if !finished {
		for i, n := range s.nodes {
			if n.online {
				v, err := n.core.View()
				s.must(err)
				s.record(faultTrace{Event: "stalled", To: i, Height: v.Height, Round: v.Round, Detail: fmt.Sprintf("step=%d", v.Step)})
			}
		}
		t.Fatalf("liveness deadline exceeded; artifacts=%s", artifact)
	}
	if s.stats.Dropped == 0 || s.stats.Duplicated == 0 || s.stats.Reordered == 0 || s.stats.Imports == 0 || s.stats.Restarts != 4 {
		t.Fatalf("incomplete fault coverage: %+v", s.stats)
	}
	for i, n := range s.nodes {
		state, _, err := n.store.View()
		s.must(err)
		if state.Account(s.f.owners[0]).Nonce != 15 || state.Account(s.f.owners[4]).Nonce != 3 || state.Reserve() != 0 {
			t.Fatalf("node%d lost or repeated scenario operations", i)
		}
	}
	s.record(faultTrace{Event: "complete", Height: faultGoal, Detail: fmt.Sprintf("%+v", s.stats)})
	s.complete = true
	return s.stats, digest.Sum(nil)
}

func TestConsensusFaultSimulation(t *testing.T) {
	if *faultRuns < 1 || *faultRuns > 1000 {
		t.Fatal("pos-fault-runs must be between 1 and 1000")
	}
	for i := 0; i < *faultRuns; i++ {
		seed := *faultSeed + int64(i)
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			stats, digest := runFaultSimulation(t, seed)
			if i == 0 {
				again, replay := runFaultSimulation(t, seed)
				if stats != again || !bytes.Equal(digest, replay) {
					t.Fatal("same seed produced a different event trace")
				}
			}
		})
	}
}
