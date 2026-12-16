package pos

import (
	"strings"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/twisted1g/blockchain/internal/ledger"
)

func makeCandidate(t *testing.T, s *State, parent Hash, keys map[ValidatorID]*mldsa65.PrivateKey, transactions ...[]byte) (Block, Execution) {
	t.Helper()
	h, err := s.PrepareHeight()
	if err != nil {
		t.Fatal(err)
	}
	author, err := h.Validators().Proposer(s.NetworkID(), h.Height(), 0)
	if err != nil {
		t.Fatal(err)
	}
	execution, err := h.Execute(author, transactions)
	if err != nil {
		t.Fatal(err)
	}
	root, err := TransactionRoot(transactions)
	if err != nil {
		t.Fatal(err)
	}
	b := Block{Header: Header{Version: 1, NetworkID: s.NetworkID(), Height: h.Height(), ParentID: parent, OriginRound: 0,
		TimeUnixMS: h.Height(), TxCount: uint32(len(transactions)), TxRoot: root, AppHash: execution.State.Hash()}, Transactions: transactions}
	if err := b.Sign(keys[author]); err != nil {
		t.Fatal(err)
	}
	return b, execution
}

func commitEvidence(t *testing.T, s *State, b Block, set *ValidatorSet, keys map[ValidatorID]*mldsa65.PrivateKey) (Proposal, Certificate) {
	t.Helper()
	id, err := b.Header.ID()
	if err != nil {
		t.Fatal(err)
	}
	p := Proposal{NetworkID: s.NetworkID(), Height: b.Header.Height, Round: 0, ValidRound: -1, BlockID: id}
	if err := p.Sign(keys[b.Header.AuthorID]); err != nil {
		t.Fatal(err)
	}
	var votes []Vote
	for _, v := range set.Validators() {
		vote := Vote{NetworkID: s.NetworkID(), Height: b.Header.Height, Round: 0, Step: Precommit, Target: BlockTarget, BlockID: id}
		if err := vote.Sign(keys[v.ID()]); err != nil {
			t.Fatal(err)
		}
		votes = append(votes, vote)
	}
	cert, err := BuildCertificate(s.NetworkID(), set, votes)
	if err != nil {
		t.Fatal(err)
	}
	return p, cert
}

func TestCandidateExecutionAndCommitReplay(t *testing.T) {
	f := fixture(t, 2000, 1000)
	keys := make(map[ValidatorID]*mldsa65.PrivateKey)
	for _, key := range f.validators {
		keys[IDFromPublicKey(publicKey(key))] = key
	}
	withdraw := stakeBytes(t, f.state, Unbond, f.wallets[0], f.validators[0], 2000, 0)
	s := f.state
	parent := Hash{}
	for height := int64(1); height <= 3; height++ {
		var transactions [][]byte
		if height == 1 {
			transactions = [][]byte{withdraw}
		}
		block, expected := makeCandidate(t, s, parent, keys, transactions...)
		h, err := s.PrepareHeight()
		if err != nil {
			t.Fatal(err)
		}
		proposal, certificate := commitEvidence(t, s, block, h.Validators(), keys)
		initialHash := s.Hash()
		checked, err := s.VerifyCommittedBlock(parent, block, proposal, nil, certificate)
		if err != nil || checked.State.Hash() != expected.State.Hash() {
			t.Fatalf("height %d commit replay: %v", height, err)
		}
		if checked.State.Height() != height || s.Hash() != initialHash {
			t.Fatal("replay mutated the input snapshot or lost height")
		}
		candidate, err := s.VerifyBlock(parent, block)
		if err != nil || candidate.State.Hash() != checked.State.Hash() {
			t.Fatal("candidate and commit execution differ", err)
		}
		// A correctly signed but untrue AppHash must fail after execution.
		bad := block
		bad.Header.AppHash[0] ^= 1
		if err := bad.Sign(keys[bad.Header.AuthorID]); err != nil {
			t.Fatal(err)
		}
		if _, err := s.VerifyBlock(parent, bad); err == nil || !strings.Contains(err.Error(), "AppHash") {
			t.Fatal("accepted signed false AppHash", err)
		}
		if _, err := s.VerifyBlock(Hash{99}, block); err == nil {
			t.Fatal("accepted wrong parent")
		}
		wrongRound := certificate
		wrongRound.Round++
		if _, err := s.VerifyCommittedBlock(parent, block, proposal, nil, wrongRound); err == nil {
			t.Fatal("accepted mismatched commit round")
		}
		wrongProposal := proposal
		wrongProposal.Signature[0] ^= 1
		if _, err := s.VerifyCommittedBlock(parent, block, wrongProposal, nil, certificate); err == nil {
			t.Fatal("accepted invalid commit proposal signature")
		}
		if height == 3 {
			if h.Validators().Weight() != 1000 {
				t.Fatal("exit not applied before verifying commit")
			}
			oldSet, err := s.activeSet()
			if err != nil {
				t.Fatal(err)
			}
			_, oldCert := commitEvidence(t, s, block, oldSet, keys)
			if _, err := s.VerifyCommittedBlock(parent, block, proposal, nil, oldCert); err == nil {
				t.Fatal("accepted certificate with departed validator")
			}
			if checked.State.Account(f.owners[0]).Balance != 12_000 {
				t.Fatal("exit payment missing from replay")
			}
		}
		s = checked.State
		parent, err = block.Header.ID()
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestTransferParityAndRewardExhaustion(t *testing.T) {
	f := fixture(t, 1000, 1000)
	s := f.state
	for height := 0; height < 3; height++ {
		nonce := s.Account(f.owners[0]).Nonce
		data := transferBytes(t, s, f.wallets[0], f.owners[1], 5, nonce)
		h, err := s.PrepareHeight()
		if err != nil {
			t.Fatal(err)
		}
		author, _ := h.Validators().Proposer(s.NetworkID(), h.Height(), 0)
		accounts := s.Accounts()
		ledgerResult := ledger.ExecuteBlock(s.ChainID(), accounts, [][]byte{data, data})
		for address, account := range ledgerResult.Changes {
			accounts[address] = account
		}
		if s.Reserve() > 0 {
			owner := s.Registry()[author].Owner
			account := accounts[owner]
			account.Balance++
			accounts[owner] = account
		}
		result := execute(t, s, data, data)
		requireCode(t, result.Results[0], 0)
		requireCode(t, result.Results[1], ResultCode(ledger.CodeInvalidNonce))
		if result.State.accounts.Hash() != accounts.Hash() {
			t.Fatal("PoS transfer differs from common ledger/reward execution")
		}
		wantReserve := int64(1 - height)
		if wantReserve < 0 {
			wantReserve = 0
		}
		if result.State.Reserve() != wantReserve {
			t.Fatal("reward reserve incorrect")
		}
		s = result.State
	}
}

func TestStateHashBindsRegistryAndPendingChanges(t *testing.T) {
	f := fixture(t, 1000, 1000)
	id := IDFromPublicKey(publicKey(f.validators[0]))
	base := f.state.Hash()
	for name, mutate := range map[string]func(*State){
		"reserve":        func(s *State) { s.reserve++ },
		"balance":        func(s *State) { a := s.accounts[f.owners[0]]; a.Balance++; s.accounts[f.owners[0]] = a },
		"nonce":          func(s *State) { a := s.accounts[f.owners[0]]; a.Nonce++; s.accounts[f.owners[0]] = a },
		"stake":          func(s *State) { v := s.validators[id]; v.ActiveStake++; s.validators[id] = v },
		"owner":          func(s *State) { v := s.validators[id]; v.Owner[0] ^= 1; s.validators[id] = v },
		"key":            func(s *State) { v := s.validators[id]; v.PublicKey[0] ^= 1; s.validators[id] = v },
		"pending kind":   func(s *State) { v := s.validators[id]; v.PendingKind = Bond; s.validators[id] = v },
		"pending amount": func(s *State) { v := s.validators[id]; v.PendingAmount = 100; s.validators[id] = v },
		"activation":     func(s *State) { v := s.validators[id]; v.ActivationHeight = 3; s.validators[id] = v },
		"registry count": func(s *State) { delete(s.validators, id) },
	} {
		t.Run(name, func(t *testing.T) {
			s := f.state.clone()
			mutate(s)
			if s.Hash() == base {
				t.Fatal("state hash omitted field")
			}
		})
	}
}
