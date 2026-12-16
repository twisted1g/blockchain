package pos

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/twisted1g/blockchain/internal/ledger"
)

type contextReader struct {
	db  *sql.DB
	ctx context.Context
}

func (r contextReader) QueryRow(query string, args ...any) *sql.Row {
	return r.db.QueryRowContext(r.ctx, query, args...)
}
func (r contextReader) Query(query string, args ...any) (*sql.Rows, error) {
	return r.db.QueryContext(r.ctx, query, args...)
}

type TransactionPosition struct {
	Height int64
	Index  uint32
}

type TransactionRecord struct {
	TransactionPosition
	Hash   Hash
	Bytes  []byte
	Result TransactionResult
}

type HistoryPage struct {
	Items          []TransactionRecord
	SnapshotHeight int64
	Next           *TransactionPosition
}

const MaxSyncBatch = 16

func readTransactions(reader sqlReader, suffix string, args ...any) ([]TransactionRecord, error) {
	rows, err := reader.Query("SELECT height,tx_index,hash,bytes,code,sender,recipient,validator_id FROM pos_transactions "+suffix, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]TransactionRecord, 0)
	for rows.Next() {
		var r TransactionRecord
		var hash, sender, recipient, validator []byte
		if err := rows.Scan(&r.Height, &r.Index, &hash, &r.Bytes, &r.Result.Code, &sender, &recipient, &validator); err != nil {
			return nil, err
		}
		if r.Height <= 0 || r.Index >= MaxBlockTransactions || len(hash) != 32 || len(r.Bytes) == 0 || TransactionHash(r.Bytes) != Hash(hash) {
			return nil, errors.New("invalid transaction index encoding")
		}
		r.Hash = Hash(hash)
		transfer := r.Result.Code == 0 && r.Bytes[0] == ledger.TransactionVersion
		staking := r.Result.Code == 0 && r.Bytes[0] == StakingVersion
		if transfer {
			if len(sender) != 32 || len(recipient) != 32 || validator != nil {
				return nil, errors.New("invalid successful transfer index")
			}
			r.Result.Transfer = &ledger.TransferResult{Code: ledger.CodeOK, Sender: ledger.Address(sender), Recipient: ledger.Address(recipient)}
		} else if sender != nil || recipient != nil {
			return nil, errors.New("unexpected transfer index for unsuccessful or staking transaction")
		}
		if staking {
			if len(validator) != 20 {
				return nil, errors.New("missing successful staking index")
			}
			r.Result.ValidatorID = ValidatorID(validator)
		} else if validator != nil {
			return nil, errors.New("unexpected validator index")
		}
		if r.Result.Code == 0 && !transfer && !staking {
			return nil, errors.New("successful transaction has unsupported version")
		}
		items = append(items, r)
	}
	return items, rows.Err()
}

func (s *ChainStore) block(reader sqlReader, height int64) (CommittedBlock, error) {
	if height <= 0 || height > s.state.Height() {
		return CommittedBlock{}, ErrNotFound
	}
	block, err := readCommittedBlock(reader, height)
	if err != nil {
		return block, err
	}
	transactions, err := readTransactions(reader, "WHERE height=? ORDER BY tx_index", height)
	if err != nil {
		return block, err
	}
	if len(transactions) != len(block.Block.Transactions) {
		return block, errors.New("block transaction index is incomplete")
	}
	block.Results = make([]TransactionResult, len(transactions))
	for i, transaction := range transactions {
		if transaction.Index != uint32(i) || !bytes.Equal(transaction.Bytes, block.Block.Transactions[i]) {
			return block, errors.New("block transaction order differs from index")
		}
		block.Results[i] = transaction.Result
	}
	return block, nil
}

func (s *ChainStore) Block(ctx context.Context, height int64) (CommittedBlock, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.ready(); err != nil {
		return CommittedBlock{}, err
	}
	return s.block(contextReader{s.db, ctx}, height)
}

func (s *ChainStore) Blocks(ctx context.Context, start int64, limit int) ([]CommittedBlock, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.ready(); err != nil {
		return nil, err
	}
	if start <= 0 || limit < 1 || limit > MaxSyncBatch {
		return nil, errors.New("invalid sync block range")
	}
	result := make([]CommittedBlock, 0)
	reader := contextReader{s.db, ctx}
	for height := start; height <= s.state.Height() && len(result) < limit; height++ {
		block, err := s.block(reader, height)
		if err != nil {
			return nil, err
		}
		result = append(result, block)
		if height == s.state.Height() {
			break
		}
	}
	return result, nil
}

func (s *ChainStore) TransactionAt(ctx context.Context, height int64, index uint32) (TransactionRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.ready(); err != nil {
		return TransactionRecord{}, err
	}
	if height <= 0 || height > s.state.Height() || index >= MaxBlockTransactions {
		return TransactionRecord{}, ErrNotFound
	}
	rows, err := readTransactions(contextReader{s.db, ctx}, "WHERE height=? AND tx_index=?", height, index)
	if err != nil {
		return TransactionRecord{}, err
	}
	if len(rows) == 0 {
		return TransactionRecord{}, ErrNotFound
	}
	return rows[0], nil
}

// FindTransaction prefers the unique successful execution if the same bytes
// occur again with a replay error. Otherwise it returns the first occurrence.
func (s *ChainStore) FindTransaction(ctx context.Context, hash Hash) (TransactionRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.ready(); err != nil {
		return TransactionRecord{}, err
	}
	rows, err := readTransactions(contextReader{s.db, ctx}, "WHERE hash=? AND height<=? ORDER BY (code=0) DESC,height,tx_index LIMIT 1", hash[:], s.state.Height())
	if err != nil {
		return TransactionRecord{}, err
	}
	if len(rows) == 0 {
		return TransactionRecord{}, ErrNotFound
	}
	return rows[0], nil
}

func (s *ChainStore) History(ctx context.Context, address ledger.Address, limit int, snapshot int64, before *TransactionPosition) (HistoryPage, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.ready(); err != nil {
		return HistoryPage{}, err
	}
	if snapshot == 0 {
		snapshot = s.state.Height()
	}
	if limit < 1 || limit > 100 || snapshot < 0 || snapshot > s.state.Height() {
		return HistoryPage{}, errors.New("invalid history pagination")
	}
	query := "WHERE code=0 AND (sender=? OR recipient=?) AND height<=?"
	args := []any{address[:], address[:], snapshot}
	if before != nil {
		if before.Height <= 0 || before.Height > snapshot || before.Index >= MaxBlockTransactions {
			return HistoryPage{}, errors.New("invalid history position")
		}
		query += " AND (height<? OR (height=? AND tx_index<?))"
		args = append(args, before.Height, before.Height, before.Index)
	}
	query += " ORDER BY height DESC,tx_index DESC LIMIT ?"
	args = append(args, limit+1)
	rows, err := readTransactions(contextReader{s.db, ctx}, query, args...)
	if err != nil {
		return HistoryPage{}, err
	}
	page := HistoryPage{Items: rows, SnapshotHeight: snapshot}
	if len(rows) > limit {
		page.Items = rows[:limit]
		position := page.Items[limit-1].TransactionPosition
		page.Next = &position
	}
	return page, nil
}

func (s *ChainStore) Proof(ctx context.Context, height int64, index uint32) (TransactionProof, error) {
	block, err := s.Block(ctx, height)
	if err != nil {
		return TransactionProof{}, err
	}
	if uint64(index) >= uint64(len(block.Block.Transactions)) {
		return TransactionProof{}, fmt.Errorf("transaction index: %w", ErrNotFound)
	}
	return BuildTransactionProof(block.Block.Transactions, index)
}

// Transfers exposes the two indexed streams used by the wallet's stable
// snapshot pagination. Direction is selected from constants, never raw SQL.
func (s *ChainStore) Transfers(ctx context.Context, address ledger.Address, direction string, snapshot int64, offset, limit int) ([]TransactionRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.ready(); err != nil {
		return nil, err
	}
	if (direction != "sender" && direction != "recipient") || snapshot < 1 || snapshot > s.state.Height() || offset < 0 || limit < 1 || limit > 101 {
		return nil, errors.New("invalid transfer range")
	}
	return readTransactions(contextReader{s.db, ctx}, "WHERE code=0 AND "+direction+"=? AND height<=? ORDER BY height DESC,tx_index DESC LIMIT ? OFFSET ?", address[:], snapshot, limit, offset)
}
