package pos

import (
	"bytes"
	"crypto/sha3"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/twisted1g/blockchain/internal/ledger"
)

// ValidatorRecord retains the permanent owner even after a complete withdrawal.
type ValidatorRecord struct {
	PublicKey        PublicKey
	Owner            ledger.Address
	ActiveStake      int64
	PendingKind      uint8
	PendingAmount    int64
	ActivationHeight int64
}

// State is an immutable application snapshot after Height. Consensus persistence
// is separate: an evaluated snapshot must not be published before durable commit.
type State struct {
	chainID    string
	networkID  Hash
	height     int64
	accounts   ledger.State
	reserve    int64
	validators map[ValidatorID]ValidatorRecord
	supply     int64
}

func (s *State) ChainID() string                               { return s.chainID }
func (s *State) NetworkID() Hash                               { return s.networkID }
func (s *State) Height() int64                                 { return s.height }
func (s *State) Reserve() int64                                { return s.reserve }
func (s *State) Supply() int64                                 { return s.supply }
func (s *State) Account(address ledger.Address) ledger.Account { return s.accounts[address] }
func (s *State) Accounts() ledger.State                        { return maps.Clone(s.accounts) }
func (s *State) Registry() map[ValidatorID]ValidatorRecord     { return maps.Clone(s.validators) }

func (s *State) clone() *State {
	copy := *s
	copy.accounts = maps.Clone(s.accounts)
	copy.validators = maps.Clone(s.validators)
	return &copy
}

func (s *State) Hash() Hash {
	accounts := s.accounts.Hash()
	data := append(domain("state"), accounts[:]...)
	data = binary.BigEndian.AppendUint64(data, uint64(s.reserve))
	data = binary.BigEndian.AppendUint32(data, uint32(len(s.validators)))
	ids := make([]ValidatorID, 0, len(s.validators))
	for id := range s.validators {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b ValidatorID) int { return bytes.Compare(a[:], b[:]) })
	digest := sha3.New256()
	digest.Write(data)
	for _, id := range ids {
		v := s.validators[id]
		digest.Write(id[:])
		digest.Write(v.PublicKey[:])
		digest.Write(v.Owner[:])
		record := binary.BigEndian.AppendUint64(nil, uint64(v.ActiveStake))
		record = append(record, v.PendingKind)
		record = binary.BigEndian.AppendUint64(record, uint64(v.PendingAmount))
		record = binary.BigEndian.AppendUint64(record, uint64(v.ActivationHeight))
		digest.Write(record)
	}
	return Hash(digest.Sum(nil))
}

func (s *State) activeSet() (*ValidatorSet, error) {
	var active []Validator
	for _, record := range s.validators {
		if record.ActiveStake > 0 {
			active = append(active, Validator{PublicKey: record.PublicKey, Stake: record.ActiveStake})
		}
	}
	return NewValidatorSet(active)
}

// validSchedule considers simultaneous changes together and every later height.
func (s *State) validSchedule(replaceID ValidatorID, replacement *ValidatorRecord) bool {
	count := 0
	deltas := make(map[int64]int)
	add := func(v ValidatorRecord) {
		if v.ActiveStake > 0 {
			count++
		}
		if v.PendingKind == Bond && v.ActiveStake == 0 {
			deltas[v.ActivationHeight]++
		}
		if v.PendingKind == Unbond && v.PendingAmount == v.ActiveStake {
			deltas[v.ActivationHeight]--
		}
	}
	for id, v := range s.validators {
		if replacement != nil && id == replaceID {
			continue
		}
		add(v)
	}
	if replacement != nil {
		add(*replacement)
	}
	if count < 1 || count > MaxValidators {
		return false
	}
	heights := make([]int64, 0, len(deltas))
	for h := range deltas {
		heights = append(heights, h)
	}
	slices.Sort(heights)
	for _, h := range heights {
		count += deltas[h]
		if count < 1 || count > MaxValidators {
			return false
		}
	}
	return true
}

// validate checks the conservation invariant and the complete pending schedule.
func (s *State) validate() error {
	if s.height < 0 || !validPoSChainID(s.chainID) || uint64(len(s.validators)) > math.MaxUint32 {
		return errors.New("invalid PoS state metadata")
	}
	var total int64
	add := func(amount int64) bool {
		if amount < 0 || total > math.MaxInt64-amount {
			return false
		}
		total += amount
		return true
	}
	if !add(s.reserve) {
		return errors.New("invalid reward reserve")
	}
	for _, account := range s.accounts {
		if account.Nonce < 0 || !add(account.Balance) {
			return errors.New("invalid account or overflowing supply")
		}
	}
	for id, v := range s.validators {
		if id != IDFromPublicKey(v.PublicKey) || !add(v.ActiveStake) {
			return errors.New("invalid validator record")
		}
		if v.PendingKind == 0 {
			if v.PendingAmount != 0 || v.ActivationHeight != 0 {
				return errors.New("nonzero empty pending operation")
			}
			continue
		}
		if v.PendingAmount <= 0 || v.ActivationHeight <= s.height {
			return errors.New("invalid pending operation")
		}
		switch v.PendingKind {
		case Bond:
			if v.ActiveStake > math.MaxInt64-v.PendingAmount || (v.ActiveStake == 0 && v.PendingAmount < MinimumStake) || !add(v.PendingAmount) {
				return errors.New("invalid pending bond")
			}
		case Unbond:
			if v.PendingAmount > v.ActiveStake || (v.PendingAmount != v.ActiveStake && v.ActiveStake-v.PendingAmount < MinimumStake) {
				return errors.New("invalid pending unbond")
			}
		default:
			return errors.New("unknown pending operation")
		}
	}
	if total != s.supply {
		return fmt.Errorf("supply changed: have %d, expected %d", total, s.supply)
	}
	if !s.validSchedule(ValidatorID{}, nil) {
		return errors.New("invalid scheduled validator count")
	}
	return nil
}

// HeightState has applied height-boundary changes but has not executed a block.
// Every Execute call uses its own copy, allowing independent proposal checks.
type HeightState struct {
	state *State
	set   *ValidatorSet
}

func (h *HeightState) Height() int64                                 { return h.state.height }
func (h *HeightState) Validators() *ValidatorSet                     { return h.set }
func (h *HeightState) Account(address ledger.Address) ledger.Account { return h.state.Account(address) }

// CheckTransaction checks admission at the next height without rewards or mutation.
func (h *HeightState) CheckTransaction(data []byte) ResultCode {
	if len(data) == 0 {
		return ResultCode(ledger.CodeInvalidFormat)
	}
	if data[0] == StakingVersion {
		return h.state.clone().executeStake(data).Code
	}
	return ResultCode(ledger.CheckTransfer(h.state.chainID, h.state.accounts, data))
}

func (s *State) PrepareHeight() (*HeightState, error) {
	if s == nil || s.height == math.MaxInt64 {
		return nil, errors.New("cannot advance PoS height")
	}
	next := s.clone()
	next.height++
	for id, v := range next.validators {
		if v.PendingKind == 0 || v.ActivationHeight != next.height {
			continue
		}
		switch v.PendingKind {
		case Bond:
			v.ActiveStake += v.PendingAmount
		case Unbond:
			v.ActiveStake -= v.PendingAmount
			account := next.accounts[v.Owner]
			if account.Balance > math.MaxInt64-v.PendingAmount {
				return nil, errors.New("unbond payment would overflow")
			}
			account.Balance += v.PendingAmount
			next.accounts[v.Owner] = account
		}
		v.PendingKind = 0
		v.PendingAmount = 0
		v.ActivationHeight = 0
		next.validators[id] = v
	}
	if err := next.validate(); err != nil {
		return nil, err
	}
	set, err := next.activeSet()
	if err != nil {
		return nil, err
	}
	return &HeightState{state: next, set: set}, nil
}

type TransactionResult struct {
	Code        ResultCode
	Transfer    *ledger.TransferResult // populated only for successful v2 transfers
	ValidatorID ValidatorID            // populated only for successful staking operations
}

type Execution struct {
	State   *State
	Results []TransactionResult
}

func (h *HeightState) Execute(author ValidatorID, transactions [][]byte) (Execution, error) {
	if err := checkTransactionList(transactions); err != nil {
		return Execution{}, err
	}
	validator, ok := h.state.validators[author]
	if !ok || validator.ActiveStake <= 0 {
		return Execution{}, errors.New("block author is not active")
	}
	next := h.state.clone()
	results := make([]TransactionResult, len(transactions))
	payReward := false
	for i, tx := range transactions {
		if tx[0] == StakingVersion {
			results[i] = next.executeStake(tx)
		} else {
			block := ledger.ExecuteBlock(next.chainID, next.accounts, [][]byte{tx})
			transfer := block.Transfers[0]
			results[i].Code = ResultCode(transfer.Code)
			if transfer.Code == ledger.CodeOK {
				maps.Copy(next.accounts, block.Changes)
				results[i].Transfer = &transfer
				payReward = true
			}
		}
	}
	if payReward && next.reserve > 0 {
		account := next.accounts[validator.Owner]
		if account.Balance == math.MaxInt64 {
			return Execution{}, errors.New("reward would overflow")
		}
		account.Balance++
		next.accounts[validator.Owner] = account
		next.reserve--
	}
	if err := next.validate(); err != nil {
		return Execution{}, err
	}
	return Execution{State: next, Results: results}, nil
}

func (s *State) executeStake(data []byte) TransactionResult {
	fail := func(code ResultCode) TransactionResult { return TransactionResult{Code: code} }
	tx, err := ParseStakeTransaction(data)
	if err != nil {
		return fail(ResultCode(ledger.CodeInvalidFormat))
	}
	if tx.ChainID != s.chainID {
		return fail(ResultCode(ledger.CodeWrongChain))
	}
	if !verify(tx.WalletKey, data[:len(data)-len(Signature{})], tx.WalletSignature) {
		return fail(ResultCode(ledger.CodeInvalidSignature))
	}
	if tx.Kind == Bond && !verify(tx.ValidatorKey, tx.ownershipBytes(s.networkID), tx.OwnershipSignature) {
		return fail(CodeInvalidOwnership)
	}
	if tx.Amount <= 0 {
		return fail(ResultCode(ledger.CodeInvalidAmount))
	}
	id := IDFromPublicKey(tx.ValidatorKey)
	v, exists := s.validators[id]
	if tx.Kind == Unbond && !exists {
		return fail(CodeUnknownValidator)
	}
	owner := ledger.AddressFromPublicKey(tx.WalletKey)
	if exists {
		if v.PublicKey != tx.ValidatorKey {
			return fail(CodeValidatorCollision)
		}
		if v.Owner != owner {
			return fail(CodeInvalidOwner)
		}
	} else {
		v = ValidatorRecord{PublicKey: tx.ValidatorKey, Owner: owner}
	}
	if v.PendingKind != 0 {
		return fail(CodePendingStake)
	}
	account := s.accounts[owner]
	if tx.Nonce < 0 || tx.Nonce != account.Nonce {
		return fail(ResultCode(ledger.CodeInvalidNonce))
	}
	if account.Nonce == math.MaxInt64 || s.height > math.MaxInt64-StakeDelay || (tx.Kind == Bond && v.ActiveStake > math.MaxInt64-tx.Amount) {
		return fail(ResultCode(ledger.CodeOverflow))
	}
	if tx.Kind == Bond {
		if account.Balance < tx.Amount {
			return fail(ResultCode(ledger.CodeInsufficientFunds))
		}
		if v.ActiveStake == 0 && tx.Amount < MinimumStake {
			return fail(CodeBelowMinimumStake)
		}
		if !exists && uint64(len(s.validators)) == math.MaxUint32 {
			return fail(ResultCode(ledger.CodeOverflow))
		}
	} else {
		if tx.Amount > v.ActiveStake {
			return fail(CodeInsufficientStake)
		}
		if tx.Amount != v.ActiveStake && v.ActiveStake-tx.Amount < MinimumStake {
			return fail(CodeBelowMinimumStake)
		}
	}
	v.PendingKind = tx.Kind
	v.PendingAmount = tx.Amount
	v.ActivationHeight = s.height + StakeDelay
	if !s.validSchedule(id, &v) {
		return fail(CodeValidatorCount)
	}
	if tx.Kind == Bond {
		account.Balance -= tx.Amount
	}
	account.Nonce++
	s.accounts[owner] = account
	s.validators[id] = v
	return TransactionResult{Code: ResultCode(ledger.CodeOK), ValidatorID: id}
}

// VerifyBlock authenticates and reexecutes a candidate against this snapshot.
func (s *State) VerifyBlock(parent Hash, block Block) (Execution, error) {
	h, err := s.PrepareHeight()
	if err != nil {
		return Execution{}, err
	}
	return h.verifyBlock(parent, block)
}

func (h *HeightState) verifyBlock(parent Hash, block Block) (Execution, error) {
	if err := block.Verify(h.state.networkID, h.Height(), parent, h.set); err != nil {
		return Execution{}, err
	}
	execution, err := h.Execute(block.Header.AuthorID, block.Transactions)
	if err != nil {
		return Execution{}, err
	}
	if execution.State.Hash() != block.Header.AppHash {
		return Execution{}, errors.New("block AppHash does not match execution")
	}
	return execution, nil
}

// VerifyCommittedBlock validates the full evidence needed for historical replay.
// The returned state still needs an atomic durable commit before publication.
func (s *State) VerifyCommittedBlock(parent Hash, block Block, proposal Proposal, validRound *Certificate, commit Certificate) (Execution, error) {
	h, err := s.PrepareHeight()
	if err != nil {
		return Execution{}, err
	}
	id, err := block.Header.ID()
	if err != nil {
		return Execution{}, err
	}
	if proposal.Height != h.Height() || commit.Height != h.Height() || commit.Round != proposal.Round || commit.Step != Precommit || commit.BlockID != id {
		return Execution{}, errors.New("commit evidence context mismatch")
	}
	if err := proposal.VerifyBlock(s.networkID, h.set, block, validRound); err != nil {
		return Execution{}, err
	}
	if err := commit.Verify(s.networkID, h.set); err != nil {
		return Execution{}, err
	}
	return h.verifyBlock(parent, block)
}
