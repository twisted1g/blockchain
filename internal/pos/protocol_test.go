package pos

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

func testValidators(t *testing.T, stakes ...int64) (*ValidatorSet, map[ValidatorID]*mldsa65.PrivateKey) {
	t.Helper()
	keys := make(map[ValidatorID]*mldsa65.PrivateKey)
	validators := make([]Validator, len(stakes))
	for i := range validators {
		seed := [mldsa65.SeedSize]byte{byte(i + 1)}
		_, key := mldsa65.NewKeyFromSeed(&seed)
		validators[i] = Validator{PublicKey: publicKey(key), Stake: 1}
		keys[validators[i].ID()] = key
	}
	set, err := NewValidatorSet(validators)
	if err != nil {
		t.Fatal(err)
	}
	validators = set.Validators()
	for i := range validators {
		validators[i].Stake = stakes[i]
	}
	set, err = NewValidatorSet(validators)
	if err != nil {
		t.Fatal(err)
	}
	return set, keys
}

func testNetwork() Hash {
	var network Hash
	for i := range network {
		network[i] = byte(i)
	}
	return network
}

func TestValidatorSets(t *testing.T) {
	set, _ := testValidators(t, 4, 3, 2, 1)
	if set.Weight() != 10 || set.Quorum() != 7 || set.RoundThreshold() != 4 {
		t.Fatal("incorrect weighted thresholds")
	}
	for _, weight := range []int64{1, 2, 3, 4, math.MaxInt64} {
		one := []Validator{{Stake: weight}}
		set, err := NewValidatorSet(one)
		if err != nil {
			t.Fatal(err)
		}
		// Check strict >2/3 using division to avoid overflowing the boundary.
		want := weight/3*2 + (weight%3*2)/3 + 1
		if set.Quorum() != want {
			t.Fatalf("quorum(%d)=%d, want %d", weight, set.Quorum(), want)
		}
		one[0].Stake = 0
		copy := set.Validators()
		copy[0].Stake = 0
		if set.Weight() != weight || set.Validators()[0].Stake != weight {
			t.Fatal("validator snapshot was mutated")
		}
	}
	v := set.Validators()[0]
	for _, values := range [][]Validator{nil, {v, v}, {{Stake: 0}}, {{Stake: -1}},
		{{Stake: math.MaxInt64}, {PublicKey: PublicKey{1}, Stake: 1}}, make([]Validator, 65)} {
		if _, err := NewValidatorSet(values); err == nil {
			t.Fatal("accepted invalid validator set")
		}
	}
}

func TestProposerReferenceVectors(t *testing.T) {
	set, _ := testValidators(t, 1000, 1000, 1000, 1000, 100)
	for round, index := range []int{2, 2, 1, 3} {
		position, err := proposerPosition(testNetwork(), 102, uint32(round), uint64(set.Weight()))
		if err != nil || position != []uint64{2781, 2757, 1089, 3005}[round] {
			t.Fatalf("round %d sampled position %d: %v", round, position, err)
		}
		id, err := set.Proposer(testNetwork(), 102, uint32(round))
		if err != nil || id != set.validators[index].ID() {
			t.Fatalf("round %d: %x, %v", round, id, err)
		}
	}
	set, _ = testValidators(t, 6_000_000_000_000_000_000, 1_000_000_000_000_000_000)
	position, err := proposerPosition(testNetwork(), 102, 3, uint64(set.Weight()))
	if err != nil || position != 684_778_928_587_897_808 {
		t.Fatalf("rejection sampling position = %d, error = %v", position, err)
	}
	id, err := set.Proposer(testNetwork(), 102, 3)
	if err != nil || id != set.validators[0].ID() {
		t.Fatalf("rejection sampling: %x, %v", id, err)
	}
	if _, err := set.Proposer(testNetwork(), 0, 0); err == nil {
		t.Fatal("accepted genesis as proposal height")
	}
	// Input order must not affect any assignment.
	values := set.Validators()
	slices.Reverse(values)
	reversed, err := NewValidatorSet(values)
	if err != nil {
		t.Fatal(err)
	}
	for round := uint32(0); round < 40; round++ {
		a, _ := set.Proposer(testNetwork(), 1, round)
		b, _ := reversed.Proposer(testNetwork(), 1, round)
		if a != b {
			t.Fatal("assignment depends on input order")
		}
	}
}

func TestProposerIntervals(t *testing.T) {
	set, _ := testValidators(t, 4, 3, 2, 1)
	for position, index := range []int{0, 0, 0, 0, 1, 1, 1, 2, 2, 3} {
		id, err := set.proposerAt(uint64(position))
		if err != nil || id != set.validators[index].ID() {
			t.Fatalf("interval boundary %d: %v", position, err)
		}
	}
	if _, err := set.proposerAt(10); err == nil {
		t.Fatal("accepted position at excluded upper bound")
	}
	if _, err := (&ValidatorSet{}).Proposer(Hash{}, 1, 0); err == nil {
		t.Fatal("accepted uninitialized set")
	}
}

// These complete encodings are pinned for other implementations to consume.
// Seeds are 01/02/03/04 followed by 31 zero bytes; stakes in ID order are 4,3,2,1.
func consensusVector(t *testing.T) map[string]string {
	t.Helper()
	set, keys := testValidators(t, 4, 3, 2, 1)
	block := testBlock(t, set, keys, 0)
	id, err := block.Header.ID()
	if err != nil {
		t.Fatal(err)
	}
	header, err := block.Header.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	proposal := Proposal{NetworkID: testNetwork(), Height: 2, Round: 0, ValidRound: -1, BlockID: id}
	if err := proposal.Sign(keys[block.Header.AuthorID]); err != nil {
		t.Fatal(err)
	}
	proposalBytes, err := proposal.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	votes := signedVotes(t, set, keys, Prevote, 2)
	for i := range votes {
		votes[i].Round = 0
		votes[i].BlockID = id
		if err := votes[i].Sign(keys[votes[i].ValidatorID]); err != nil {
			t.Fatal(err)
		}
	}
	voteBytes, err := votes[0].MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := BuildCertificate(testNetwork(), set, votes)
	if err != nil {
		t.Fatal(err)
	}
	certificateBytes, err := certificate.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"header": hex.EncodeToString(header), "block_id": hex.EncodeToString(id[:]),
		"author_signature": hex.EncodeToString(block.AuthorSignature[:]),
		"proposal":         hex.EncodeToString(proposalBytes), "vote": hex.EncodeToString(voteBytes),
		"prevote_certificate": hex.EncodeToString(certificateBytes),
	}
}

func TestConsensusWireVector(t *testing.T) {
	data, err := os.ReadFile("testdata/consensus-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]string
	if err := json.Unmarshal(data, &expected); err != nil {
		t.Fatal(err)
	}
	actual := consensusVector(t)
	if len(actual) != len(expected) {
		t.Fatal("vector fields differ")
	}
	for name, value := range actual {
		if value != expected[name] {
			t.Errorf("%s differs from PoS v1 wire vector", name)
		}
	}
}

func TestNetworkIdentity(t *testing.T) {
	first, err := NetworkID("test", Hash{})
	if err != nil {
		t.Fatal(err)
	}
	for _, chain := range []string{"", strings.Repeat("a", 51), string([]byte{0xff})} {
		if _, err := NetworkID(chain, Hash{}); err == nil {
			t.Fatal("accepted invalid chain ID")
		}
	}
	other, _ := NetworkID("other", Hash{})
	genesis, _ := NetworkID("test", Hash{1})
	if first == other || first == genesis {
		t.Fatal("network identity does not bind genesis and chain")
	}
}

func signedVotes(t *testing.T, set *ValidatorSet, keys map[ValidatorID]*mldsa65.PrivateKey, step uint8, count int) []Vote {
	t.Helper()
	var votes []Vote
	for _, v := range set.validators[:count] {
		vote := Vote{NetworkID: testNetwork(), Height: 2, Round: 3, Step: step, Target: BlockTarget, BlockID: Hash{9}}
		if err := vote.Sign(keys[v.ID()]); err != nil {
			t.Fatal(err)
		}
		votes = append(votes, vote)
	}
	return votes
}

func TestCertificates(t *testing.T) {
	set, keys := testValidators(t, 4, 3, 2, 1)
	votes := signedVotes(t, set, keys, Precommit, 4)
	certificate, err := BuildCertificate(testNetwork(), set, votes[:2]) // 4+3 is quorum, two heads suffice.
	if err != nil {
		t.Fatal(err)
	}
	data, err := certificate.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseCertificate(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := parsed.Verify(testNetwork(), set); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildCertificate(testNetwork(), set, votes[1:]); err == nil {
		t.Fatal("accepted three heads with only six stake")
	}
	if _, err := BuildCertificate(testNetwork(), set, []Vote{votes[0], votes[0]}); err == nil {
		t.Fatal("counted duplicate signer")
	}
	if err := certificate.Verify(Hash{1}, set); err == nil {
		t.Fatal("accepted foreign network")
	}
	// A valid quorum prefix must not hide an invalid signature later in the certificate.
	extra := slices.Clone(votes)
	extra[3].Signature[0] ^= 1
	if _, err := BuildCertificate(testNetwork(), set, extra); err == nil {
		t.Fatal("skipped signature after reaching quorum")
	}
	for _, mutate := range []func(*Vote){
		func(v *Vote) { v.Height++ }, func(v *Vote) { v.Round++ }, func(v *Vote) { v.Step = Prevote },
		func(v *Vote) { v.BlockID[0]++ }, func(v *Vote) { v.NetworkID[0]++ },
		func(v *Vote) { v.Target = NilTarget; v.BlockID = Hash{} },
	} {
		changed := slices.Clone(votes[:2])
		mutate(&changed[1])
		if _, err := BuildCertificate(testNetwork(), set, changed); err == nil {
			t.Fatal("accepted mixed certificate votes")
		}
	}
	old := set.Validators()
	old[0].Stake, old[1].Stake, old[2].Stake, old[3].Stake = 1, 1, 4, 4
	newSet, err := NewValidatorSet(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := certificate.Verify(testNetwork(), newSet); err == nil {
		t.Fatal("used old weights on new height")
	}
	unsorted := certificate
	unsorted.Entries = slices.Clone(certificate.Entries)
	slices.Reverse(unsorted.Entries)
	if _, err := unsorted.MarshalBinary(); err == nil {
		t.Fatal("encoded unsorted certificate")
	}
	for _, bytes := range [][]byte{data[:len(data)-1], append(slices.Clone(data), 0), make([]byte, certificateHeaderSize)} {
		if _, err := ParseCertificate(bytes); err == nil {
			t.Fatal("accepted malformed certificate")
		}
	}
}

func TestVoteWireAndAuthentication(t *testing.T) {
	set, keys := testValidators(t, 1)
	vote := signedVotes(t, set, keys, Prevote, 1)[0]
	encoded, err := vote.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	// Independent fixed wire prefix: network 00..1f, height 2, round 3,
	// prevote, block target, block ID 09 followed by zeroes.
	want := "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f" +
		"000000000000000200000003010109" + strings.Repeat("00", 31)
	if hex.EncodeToString(encoded[:voteBodySize-20]) != want {
		t.Fatal("vote wire prefix changed")
	}
	decoded, err := ParseVote(encoded)
	if err != nil || decoded != vote {
		t.Fatalf("vote round trip: %v", err)
	}
	if err := decoded.Verify(testNetwork(), set); err != nil {
		t.Fatal(err)
	}
	again := vote
	if err := again.Sign(keys[vote.ValidatorID]); err != nil || again.Signature != vote.Signature {
		t.Fatal("consensus signature must be deterministic")
	}
	changed := vote
	changed.Round++
	if err := changed.Verify(testNetwork(), set); err == nil {
		t.Fatal("signature did not bind round")
	}
	changed = vote
	changed.Target = NilTarget
	if _, err := changed.MarshalBinary(); err == nil {
		t.Fatal("nil vote carries block ID")
	}
	changed.BlockID = Hash{}
	if err := changed.Sign(keys[vote.ValidatorID]); err != nil {
		t.Fatal(err)
	}
	if err := changed.Verify(testNetwork(), set); err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{nil, encoded[:len(encoded)-1], append(slices.Clone(encoded), 0)} {
		if _, err := ParseVote(data); err == nil {
			t.Fatal("accepted invalid vote length")
		}
	}
}

func testBlock(t *testing.T, set *ValidatorSet, keys map[ValidatorID]*mldsa65.PrivateKey, round uint32) Block {
	t.Helper()
	txs := [][]byte{[]byte("alpha"), []byte("beta"), []byte("gamma")}
	root, err := TransactionRoot(txs)
	if err != nil {
		t.Fatal(err)
	}
	author, err := set.Proposer(testNetwork(), 2, round)
	if err != nil {
		t.Fatal(err)
	}
	b := Block{Header: Header{Version: 1, NetworkID: testNetwork(), Height: 2, ParentID: Hash{7},
		OriginRound: round, TimeUnixMS: 1, TxCount: 3, TxRoot: root, AppHash: Hash{8}}, Transactions: txs}
	if err := b.Sign(keys[author]); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBlocksAndProposals(t *testing.T) {
	set, keys := testValidators(t, 1, 1, 1, 1)
	block := testBlock(t, set, keys, 0)
	if err := block.Verify(testNetwork(), 2, Hash{7}, set); err != nil {
		t.Fatal(err)
	}
	data, err := block.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := ParseBlock(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := decoded.Verify(testNetwork(), 2, Hash{7}, set); err != nil {
		t.Fatal(err)
	}
	id, _ := block.Header.ID()
	id2, _ := decoded.Header.ID()
	if id != id2 {
		t.Fatal("block ID changed during decode")
	}
	// Parsed transaction memory must not alias the incoming network buffer.
	data[len(data)-1] ^= 1
	if err := decoded.Verify(testNetwork(), 2, Hash{7}, set); err != nil {
		t.Fatal("decoded block aliases input", err)
	}
	if _, err := ParseBlock(data); err == nil {
		t.Fatal("accepted changed transaction bytes")
	}
	data, _ = block.MarshalBinary()
	for _, invalid := range [][]byte{data[:len(data)-1], append(slices.Clone(data), 0), make([]byte, MaxBlockBytes+1)} {
		if _, err := ParseBlock(invalid); err == nil {
			t.Fatal("accepted malformed block")
		}
	}
	length := slices.Clone(data)
	binary.BigEndian.PutUint32(length[HeaderSize+mldsa65.SignatureSize:], math.MaxUint32)
	if _, err := ParseBlock(length); err == nil {
		t.Fatal("accepted overflowing transaction length")
	}
	for _, mutate := range []func(*Block){
		func(b *Block) { b.Header.NetworkID[0]++ }, func(b *Block) { b.Header.Height++ },
		func(b *Block) { b.Header.ParentID[0]++ }, func(b *Block) { b.Header.AppHash[0]++ },
		func(b *Block) { b.AuthorSignature[0] ^= 1 }, func(b *Block) { b.Header.AuthorID[0]++ },
	} {
		changed := block
		mutate(&changed)
		if err := changed.Verify(testNetwork(), 2, Hash{7}, set); err == nil {
			t.Fatal("accepted changed block")
		}
	}
	p := Proposal{NetworkID: testNetwork(), Height: 2, Round: 0, ValidRound: -1, BlockID: id}
	if err := p.Sign(keys[block.Header.AuthorID]); err != nil {
		t.Fatal(err)
	}
	if err := p.VerifyBlock(testNetwork(), set, block, nil); err != nil {
		t.Fatal(err)
	}
	pdata, err := p.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseProposal(pdata)
	if err != nil || parsed != p {
		t.Fatalf("proposal round trip: %v", err)
	}
	if _, err := ParseProposal(append(slices.Clone(pdata), 0)); err == nil {
		t.Fatal("accepted trailing proposal bytes")
	}
	// Reproposal is signed by the new proposer, but preserves the original block.
	votes := signedVotes(t, set, keys, Prevote, 3)
	for i := range votes {
		votes[i].Round = 0
		votes[i].BlockID = id
		if err := votes[i].Sign(keys[votes[i].ValidatorID]); err != nil {
			t.Fatal(err)
		}
	}
	cert, err := BuildCertificate(testNetwork(), set, votes)
	if err != nil {
		t.Fatal(err)
	}
	proposer, _ := set.Proposer(testNetwork(), 2, 1)
	p.Round = 1
	p.ValidRound = 0
	if err := p.Sign(keys[proposer]); err != nil {
		t.Fatal(err)
	}
	if err := p.VerifyBlock(testNetwork(), set, block, &cert); err != nil {
		t.Fatal(err)
	}
	if err := p.VerifyBlock(testNetwork(), set, block, nil); err == nil {
		t.Fatal("accepted reproposal without evidence")
	}
	cert.Step = Precommit
	if err := p.VerifyBlock(testNetwork(), set, block, &cert); err == nil {
		t.Fatal("used precommit as valid-round evidence")
	}
	p.ValidRound = 1
	if _, err := p.MarshalBinary(); err == nil {
		t.Fatal("accepted validRound >= round")
	}
}

func TestBlockSizeBoundaries(t *testing.T) {
	set, keys := testValidators(t, 1)
	block := testBlock(t, set, keys, 0)
	block.Transactions = [][]byte{make([]byte, MaxBlockBytes-HeaderSize-mldsa65.SignatureSize-4)}
	block.Header.TxCount = 1
	block.Header.TxRoot, _ = TransactionRoot(block.Transactions)
	if err := block.Sign(keys[block.Header.AuthorID]); err != nil {
		t.Fatal(err)
	}
	data, err := block.MarshalBinary()
	if err != nil || len(data) != MaxBlockBytes {
		t.Fatalf("max block: length %d, %v", len(data), err)
	}
	if _, err := ParseBlock(data); err != nil {
		t.Fatal(err)
	}
	block.Transactions[0] = append(block.Transactions[0], 0)
	if _, err := block.MarshalBinary(); err == nil {
		t.Fatal("accepted block above byte limit")
	}
	block.Transactions = nil
	block.Header.TxCount = 0
	block.Header.TxRoot, _ = TransactionRoot(nil)
	if err := block.Sign(keys[block.Header.AuthorID]); err != nil {
		t.Fatal(err)
	}
	data, err = block.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseBlock(data)
	if err != nil || len(parsed.Transactions) != 0 {
		t.Fatal("empty block failed", err)
	}
	encoded, _ := parsed.MarshalBinary()
	if !bytes.Equal(encoded, data) {
		t.Fatal("empty block is not canonical")
	}
}

func FuzzProtocolDecoders(f *testing.F) {
	f.Add([]byte{})
	f.Add(make([]byte, HeaderSize))
	root, _ := TransactionRoot(nil)
	header := Header{Version: 1, Height: 1, TimeUnixMS: 1, TxRoot: root}
	for _, value := range []interface{ MarshalBinary() ([]byte, error) }{
		header, Block{Header: header}, Vote{Height: 1, Step: Prevote},
		Proposal{Height: 1, ValidRound: -1}, Certificate{Height: 1, Step: Precommit, Entries: []CertificateEntry{{}}},
		StakeTransaction{ChainID: "test", Kind: Bond, Amount: 100},
		StakeTransaction{ChainID: "test", Kind: Unbond, Amount: 100},
	} {
		encoded, err := value.MarshalBinary()
		if err != nil {
			f.Fatal(err)
		}
		f.Add(encoded)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		// Accepted input must have a unique wire representation.
		if v, err := ParseHeader(data); err == nil {
			out, err := v.MarshalBinary()
			if err != nil || !bytes.Equal(out, data) {
				t.Fatal("header encoding changed")
			}
		}
		if v, err := ParseBlock(data); err == nil {
			out, err := v.MarshalBinary()
			if err != nil || !bytes.Equal(out, data) {
				t.Fatal("block encoding changed")
			}
		}
		if v, err := ParseVote(data); err == nil {
			out, err := v.MarshalBinary()
			if err != nil || !bytes.Equal(out, data) {
				t.Fatal("vote encoding changed")
			}
		}
		if v, err := ParseProposal(data); err == nil {
			out, err := v.MarshalBinary()
			if err != nil || !bytes.Equal(out, data) {
				t.Fatal("proposal encoding changed")
			}
		}
		if v, err := ParseCertificate(data); err == nil {
			out, err := v.MarshalBinary()
			if err != nil || !bytes.Equal(out, data) {
				t.Fatal("certificate encoding changed")
			}
		}
		if v, err := ParseStakeTransaction(data); err == nil {
			out, err := v.MarshalBinary()
			if err != nil || !bytes.Equal(out, data) {
				t.Fatal("staking encoding changed")
			}
		}
	})
}
