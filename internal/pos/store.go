package pos

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	"github.com/twisted1g/blockchain/internal/ledger"
)

var (
	ErrNotFound         = errors.New("PoS record not found")
	ErrConflictingBlock = errors.New("block conflicts with committed PoS history")
)

// CommittedBlock carries consensus evidence. Results are derived locally and
// never trusted when supplied by another peer or by a caller of Commit.
type CommittedBlock struct {
	Block       Block
	Proposal    Proposal
	ValidRound  *Certificate
	Certificate Certificate
	Results     []TransactionResult
}

func committedDecision(d *CommitDecision) CommittedBlock {
	return CommittedBlock{Block: d.Block, Proposal: d.Proposal, ValidRound: d.ValidRound, Certificate: d.Certificate}
}

type CommitReceipt struct {
	State            *State
	TipID            Hash
	AlreadyCommitted bool
}

// ChainStore publishes immutable snapshots only after an atomic FULL-sync commit.
type ChainStore struct {
	mu     sync.RWMutex
	db     *sql.DB
	state  *State
	tip    Hash
	closed bool
	failed error
}

const chainSchema = `
CREATE TABLE IF NOT EXISTS pos_meta (
 id INTEGER PRIMARY KEY CHECK(id=1), version INTEGER NOT NULL CHECK(version=1),
 genesis BLOB NOT NULL, network_id BLOB NOT NULL CHECK(length(network_id)=32),
 height INTEGER NOT NULL CHECK(height>=0), tip_id BLOB NOT NULL CHECK(length(tip_id)=32),
 app_hash BLOB NOT NULL CHECK(length(app_hash)=32), reserve INTEGER NOT NULL CHECK(reserve>=0)
);
CREATE TABLE IF NOT EXISTS pos_accounts (
 address BLOB PRIMARY KEY CHECK(length(address)=32),
 balance INTEGER NOT NULL CHECK(balance>=0), nonce INTEGER NOT NULL CHECK(nonce>=0)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS pos_validators (
 validator_id BLOB PRIMARY KEY CHECK(length(validator_id)=20),
 public_key BLOB NOT NULL CHECK(length(public_key)=1952), owner BLOB NOT NULL CHECK(length(owner)=32),
 active_stake INTEGER NOT NULL CHECK(active_stake>=0), pending_kind INTEGER NOT NULL CHECK(pending_kind BETWEEN 0 AND 2),
 pending_amount INTEGER NOT NULL CHECK(pending_amount>=0), activation_height INTEGER NOT NULL CHECK(activation_height>=0)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS pos_blocks (
 height INTEGER PRIMARY KEY CHECK(height>0), block_id BLOB NOT NULL UNIQUE CHECK(length(block_id)=32),
 bytes BLOB NOT NULL CHECK(length(bytes)<=1048576), proposal BLOB NOT NULL,
 valid_certificate BLOB, commit_certificate BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS pos_transactions (
 height INTEGER NOT NULL REFERENCES pos_blocks(height), tx_index INTEGER NOT NULL CHECK(tx_index BETWEEN 0 AND 127),
 hash BLOB NOT NULL CHECK(length(hash)=32), bytes BLOB NOT NULL CHECK(length(bytes)>0),
 code INTEGER NOT NULL CHECK(code BETWEEN 0 AND 4294967295),
 sender BLOB CHECK(sender IS NULL OR length(sender)=32), recipient BLOB CHECK(recipient IS NULL OR length(recipient)=32),
 validator_id BLOB CHECK(validator_id IS NULL OR length(validator_id)=20),
 PRIMARY KEY(height,tx_index)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS pos_tx_hash ON pos_transactions(hash,height,tx_index);
CREATE INDEX IF NOT EXISTS pos_tx_sender ON pos_transactions(sender,height DESC,tx_index DESC);
CREATE INDEX IF NOT EXISTS pos_tx_recipient ON pos_transactions(recipient,height DESC,tx_index DESC);
`

func OpenChainStore(path string, genesis Genesis) (*ChainStore, error) {
	encoded, err := json.Marshal(genesis)
	if err != nil {
		return nil, err
	}
	if len(encoded) > MaxGenesisBytes {
		return nil, errors.New("genesis exceeds size limit")
	}
	initial, err := NewState(genesis)
	if err != nil {
		return nil, err
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
		return nil, err
	}
	uri, err := url.Parse(journalDSN(absolute))
	if err != nil {
		return nil, err
	}
	query := uri.Query()
	for _, pragma := range []string{"foreign_keys(1)", "journal_mode(WAL)", "synchronous(FULL)", "busy_timeout(5000)"} {
		query.Add("_pragma", pragma)
	}
	uri.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	store := &ChainStore{db: db}
	if _, err := db.Exec(chainSchema); err != nil {
		db.Close()
		return nil, err
	}
	if err := store.load(genesis, initial); err != nil {
		db.Close()
		return nil, fmt.Errorf("open PoS chain: %w", err)
	}
	return store, nil
}

func (s *ChainStore) ready() error {
	if s.closed {
		return errors.New("PoS chain store closed")
	}
	return s.failed
}

func (s *ChainStore) View() (*State, Hash, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.ready(); err != nil {
		return nil, Hash{}, err
	}
	return s.state, s.tip, nil
}

func (s *ChainStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.db.Close()
}

func (s *ChainStore) load(genesis Genesis, initial *State) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var storedGenesis, network, tip, appHash []byte
	var height, reserve int64
	var version int
	err = tx.QueryRow("SELECT version,genesis,network_id,height,tip_id,app_hash,reserve FROM pos_meta WHERE id=1").Scan(&version, &storedGenesis, &network, &height, &tip, &appHash, &reserve)
	if errors.Is(err, sql.ErrNoRows) {
		// An empty metadata table alongside other data is not a fresh chain.
		for _, table := range []string{"pos_blocks", "pos_transactions", "pos_accounts", "pos_validators"} {
			var count int64
			if err := tx.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil {
				return err
			}
			if count != 0 {
				return errors.New("chain data exists without genesis metadata")
			}
		}
		data, err := json.Marshal(genesis)
		if err != nil {
			return err
		}
		hash := initial.Hash()
		if _, err := tx.Exec("INSERT INTO pos_meta(id,version,genesis,network_id,height,tip_id,app_hash,reserve) VALUES(1,1,?,?,0,?,?,?)", data, initial.networkID[:], make([]byte, 32), hash[:], initial.reserve); err != nil {
			return err
		}
		if err := writeState(tx, initial); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		s.state = initial
		return nil
	}
	if err != nil {
		return err
	}
	if version != 1 || height < 0 || len(network) != 32 || len(tip) != 32 || len(appHash) != 32 || Hash(network) != initial.networkID {
		return errors.New("chain metadata does not match trusted genesis")
	}
	savedInitial, err := DecodeGenesis(storedGenesis)
	if err != nil {
		return err
	}
	if savedInitial.Hash() != initial.Hash() || savedInitial.NetworkID() != initial.NetworkID() {
		return errors.New("stored genesis does not match trusted genesis")
	}
	state, err := readState(tx, initial, height, reserve)
	if err != nil {
		return err
	}
	var count int64
	if err := tx.QueryRow("SELECT count(*) FROM pos_blocks").Scan(&count); err != nil {
		return err
	}
	if count != height {
		return errors.New("block history is not contiguous")
	}
	replayed := initial
	parent := Hash{}
	var transactionCount int64
	for h := int64(1); h <= height; h++ {
		block, err := readCommittedBlock(tx, h)
		if err != nil {
			return err
		}
		execution, err := replayed.VerifyCommittedBlock(parent, block.Block, block.Proposal, block.ValidRound, block.Certificate)
		if err != nil {
			return fmt.Errorf("replay block %d: %w", h, err)
		}
		if err := verifyStoredTransactions(tx, block, execution.Results); err != nil {
			return err
		}
		transactionCount += int64(len(block.Block.Transactions))
		replayed = execution.State
		parent, _ = block.Block.Header.ID()
		if h == height {
			break
		}
	}
	if err := tx.QueryRow("SELECT count(*) FROM pos_transactions").Scan(&count); err != nil {
		return err
	}
	if count != transactionCount {
		return errors.New("transaction index contains extra or missing records")
	}
	if replayed.Height() != height || replayed.Hash() != Hash(appHash) || state.Hash() != replayed.Hash() || parent != Hash(tip) {
		return errors.New("stored state or tip does not match verified history")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.state = state
	s.tip = parent
	return nil
}

func writeState(tx *sql.Tx, state *State) error {
	// This first version replaces the small testnet snapshot in the same commit.
	if _, err := tx.Exec("DELETE FROM pos_accounts; DELETE FROM pos_validators"); err != nil {
		return err
	}
	accountStatement, err := tx.Prepare("INSERT INTO pos_accounts(address,balance,nonce) VALUES(?,?,?)")
	if err != nil {
		return err
	}
	defer accountStatement.Close()
	for address, account := range state.accounts {
		if _, err := accountStatement.Exec(address[:], account.Balance, account.Nonce); err != nil {
			return err
		}
	}
	validatorStatement, err := tx.Prepare("INSERT INTO pos_validators(validator_id,public_key,owner,active_stake,pending_kind,pending_amount,activation_height) VALUES(?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer validatorStatement.Close()
	for id, v := range state.validators {
		if _, err := validatorStatement.Exec(id[:], v.PublicKey[:], v.Owner[:], v.ActiveStake, v.PendingKind, v.PendingAmount, v.ActivationHeight); err != nil {
			return err
		}
	}
	return nil
}

func readState(tx *sql.Tx, initial *State, height, reserve int64) (*State, error) {
	state := &State{chainID: initial.chainID, networkID: initial.networkID, height: height, reserve: reserve, supply: initial.supply, accounts: make(ledger.State), validators: make(map[ValidatorID]ValidatorRecord)}
	rows, err := tx.Query("SELECT address,balance,nonce FROM pos_accounts")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var address []byte
		var account ledger.Account
		if err := rows.Scan(&address, &account.Balance, &account.Nonce); err != nil {
			rows.Close()
			return nil, err
		}
		if len(address) != 32 {
			rows.Close()
			return nil, errors.New("invalid stored account address")
		}
		state.accounts[ledger.Address(address)] = account
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	rows, err = tx.Query("SELECT validator_id,public_key,owner,active_stake,pending_kind,pending_amount,activation_height FROM pos_validators")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, key, owner []byte
		var v ValidatorRecord
		if err := rows.Scan(&id, &key, &owner, &v.ActiveStake, &v.PendingKind, &v.PendingAmount, &v.ActivationHeight); err != nil {
			return nil, err
		}
		if len(id) != 20 || len(key) != len(PublicKey{}) || len(owner) != 32 {
			return nil, errors.New("invalid stored validator encoding")
		}
		copy(v.PublicKey[:], key)
		copy(v.Owner[:], owner)
		state.validators[ValidatorID(id)] = v
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := state.validate(); err != nil {
		return nil, err
	}
	return state, nil
}

type sqlReader interface {
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
}

func readCommittedBlock(reader sqlReader, height int64) (CommittedBlock, error) {
	var id, data, proposal, valid, commit []byte
	err := reader.QueryRow("SELECT block_id,bytes,proposal,valid_certificate,commit_certificate FROM pos_blocks WHERE height=?", height).Scan(&id, &data, &proposal, &valid, &commit)
	if errors.Is(err, sql.ErrNoRows) {
		return CommittedBlock{}, ErrNotFound
	}
	if err != nil {
		return CommittedBlock{}, err
	}
	block, err := ParseBlock(data)
	if err != nil {
		return CommittedBlock{}, err
	}
	actualID, _ := block.Header.ID()
	if block.Header.Height != height || len(id) != 32 || actualID != Hash(id) {
		return CommittedBlock{}, errors.New("stored block identifier mismatch")
	}
	p, err := ParseProposal(proposal)
	if err != nil {
		return CommittedBlock{}, err
	}
	c, err := ParseCertificate(commit)
	if err != nil {
		return CommittedBlock{}, err
	}
	stored := CommittedBlock{Block: block, Proposal: p, Certificate: c}
	if len(valid) > 0 {
		v, err := ParseCertificate(valid)
		if err != nil {
			return stored, err
		}
		stored.ValidRound = &v
	}
	return stored, nil
}

func (s *ChainStore) Commit(ctx context.Context, block CommittedBlock) (CommitReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return CommitReceipt{}, err
	}
	if err := ctx.Err(); err != nil {
		return CommitReceipt{}, err
	}
	block.Block = cloneBlock(block.Block)
	block.ValidRound = cloneCertificate(block.ValidRound)
	block.Certificate = *cloneCertificate(&block.Certificate)
	id, err := block.Block.Header.ID()
	if err != nil {
		return CommitReceipt{}, err
	}
	if block.Block.Header.Height <= s.state.Height() {
		saved, err := readCommittedBlock(s.db, block.Block.Header.Height)
		if err != nil {
			return CommitReceipt{}, err
		}
		savedID, _ := saved.Block.Header.ID()
		if savedID != id {
			return CommitReceipt{}, ErrConflictingBlock
		}
		return CommitReceipt{State: s.state, TipID: s.tip, AlreadyCommitted: true}, nil
	}
	execution, err := s.state.VerifyCommittedBlock(s.tip, block.Block, block.Proposal, block.ValidRound, block.Certificate)
	if err != nil {
		return CommitReceipt{}, err
	}
	data, err := block.Block.MarshalBinary()
	if err != nil {
		return CommitReceipt{}, err
	}
	proposal, err := block.Proposal.MarshalBinary()
	if err != nil {
		return CommitReceipt{}, err
	}
	certificate, err := block.Certificate.MarshalBinary()
	if err != nil {
		return CommitReceipt{}, err
	}
	var valid []byte
	if block.ValidRound != nil {
		valid, err = block.ValidRound.MarshalBinary()
		if err != nil {
			return CommitReceipt{}, err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CommitReceipt{}, err
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			s.failed = fmt.Errorf("PoS rollback failed; reopen chain store: %w", rollbackErr)
		}
	}()
	hash := execution.State.Hash()
	result, err := tx.ExecContext(ctx, "UPDATE pos_meta SET height=?,tip_id=?,app_hash=?,reserve=? WHERE id=1 AND height=? AND tip_id=? AND app_hash=?", execution.State.Height(), id[:], hash[:], execution.State.reserve, s.state.Height(), s.tip[:], hashBytes(s.state.Hash()))
	if err != nil {
		return CommitReceipt{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return CommitReceipt{}, err
	}
	if count != 1 {
		return CommitReceipt{}, errors.New("PoS chain head changed in another writer")
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO pos_blocks(height,block_id,bytes,proposal,valid_certificate,commit_certificate) VALUES(?,?,?,?,?,?)", block.Block.Header.Height, id[:], data, proposal, valid, certificate); err != nil {
		return CommitReceipt{}, err
	}
	if err := writeTransactions(tx, block.Block, execution.Results); err != nil {
		return CommitReceipt{}, err
	}
	if err := writeState(tx, execution.State); err != nil {
		return CommitReceipt{}, err
	}
	if err := tx.Commit(); err != nil {
		s.failed = fmt.Errorf("PoS commit outcome is uncertain; reopen chain store: %w", err)
		return CommitReceipt{}, s.failed
	}
	s.state = execution.State
	s.tip = id
	return CommitReceipt{State: s.state, TipID: id}, nil
}

func hashBytes(hash Hash) []byte { return hash[:] }

func TransactionHash(data []byte) Hash { return sha256.Sum256(data) }

func writeTransactions(tx *sql.Tx, block Block, results []TransactionResult) error {
	statement, err := tx.Prepare("INSERT INTO pos_transactions(height,tx_index,hash,bytes,code,sender,recipient,validator_id) VALUES(?,?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer statement.Close()
	for index, data := range block.Transactions {
		hash := TransactionHash(data)
		result := results[index]
		var sender, recipient, validator []byte
		if result.Transfer != nil {
			sender = result.Transfer.Sender[:]
			recipient = result.Transfer.Recipient[:]
		}
		if result.Code == 0 && data[0] == StakingVersion {
			validator = result.ValidatorID[:]
		}
		if _, err := statement.Exec(block.Header.Height, index, hash[:], data, uint32(result.Code), sender, recipient, validator); err != nil {
			return err
		}
	}
	return nil
}

func sameResult(a, b TransactionResult) bool {
	if a.Code != b.Code || a.ValidatorID != b.ValidatorID || (a.Transfer == nil) != (b.Transfer == nil) {
		return false
	}
	return a.Transfer == nil || *a.Transfer == *b.Transfer
}

func verifyStoredTransactions(reader sqlReader, block CommittedBlock, expected []TransactionResult) error {
	records, err := readTransactions(reader, "WHERE height=? ORDER BY tx_index", block.Block.Header.Height)
	if err != nil {
		return err
	}
	if len(records) != len(expected) {
		return errors.New("stored transaction count mismatch")
	}
	for i, record := range records {
		if record.Index != uint32(i) || record.Hash != TransactionHash(block.Block.Transactions[i]) || !bytes.Equal(record.Bytes, block.Block.Transactions[i]) || !sameResult(record.Result, expected[i]) {
			return errors.New("stored transaction result or index does not match execution")
		}
	}
	return nil
}
