package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/twisted1g/blockchain/internal/ledger"
)

type store struct {
	db *sql.DB
}

func (store *store) close() error {
	return store.db.Close()
}

func openStore(path string) (*store, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uriPath := filepath.ToSlash(path)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	uri := url.URL{Scheme: "file", Path: uriPath}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS accounts (
			address BLOB PRIMARY KEY CHECK (length(address) = 32),
			balance INTEGER NOT NULL CHECK (balance >= 0),
			nonce INTEGER NOT NULL CHECK (nonce >= 0)
		) WITHOUT ROWID;
		CREATE TABLE IF NOT EXISTS committed_block (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			chain_id TEXT NOT NULL CHECK (length(chain_id) > 0),
			height INTEGER NOT NULL CHECK (height > 0),
			app_hash BLOB NOT NULL CHECK (length(app_hash) = 32)
		);
		CREATE TABLE IF NOT EXISTS rewards (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			reserve INTEGER NOT NULL CHECK (reserve >= 0),
			payouts BLOB NOT NULL
		);
	`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize SQLite state: %w", err)
	}
	return &store{db: db}, nil
}

func (store *store) load() (chainState, error) {
	tx, err := store.db.Begin()
	if err != nil {
		return chainState{}, err
	}
	defer tx.Rollback()

	state := chainState{accounts: make(ledger.State)}
	err = tx.QueryRow("SELECT chain_id, height, app_hash FROM committed_block WHERE id = 1").
		Scan(&state.chainID, &state.height, &state.appHash)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return chainState{}, err
	}
	var payouts []byte
	if err := tx.QueryRow("SELECT reserve, payouts FROM rewards WHERE id = 1").
		Scan(&state.rewards.reserve, &payouts); err != nil {
		return chainState{}, fmt.Errorf("load rewards: %w", err)
	}
	if err := json.Unmarshal(payouts, &state.rewards.payouts); err != nil {
		return chainState{}, fmt.Errorf("load validator payouts: %w", err)
	}
	rows, err := tx.Query("SELECT address, balance, nonce FROM accounts")
	if err != nil {
		return chainState{}, err
	}
	defer rows.Close()

	for rows.Next() {
		var address []byte
		var account ledger.Account
		if err := rows.Scan(&address, &account.Balance, &account.Nonce); err != nil {
			return chainState{}, err
		}
		if len(address) != len(ledger.Address{}) {
			return chainState{}, errors.New("invalid stored address")
		}
		state.accounts[ledger.Address(address)] = account
	}
	if err := rows.Err(); err != nil {
		return chainState{}, err
	}
	hash := state.hash(nil)
	if !bytes.Equal(hash[:], state.appHash) {
		return chainState{}, errors.New("stored state does not match the committed AppHash")
	}
	if err := tx.Commit(); err != nil {
		return chainState{}, err
	}
	return state, nil
}

func (store *store) save(ctx context.Context, chainID string, previousHeight int64, block *pendingBlock) error {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := writeBlock(ctx, tx, chainID, previousHeight, block); err != nil {
		return err
	}
	if err := writeRewards(ctx, tx, previousHeight, block.rewards); err != nil {
		return err
	}
	if err := writeAccounts(ctx, tx, block.changes); err != nil {
		return err
	}
	return tx.Commit()
}

func writeRewards(ctx context.Context, tx *sql.Tx, previousHeight int64, rewards rewardState) error {
	if previousHeight == 0 {
		payouts, err := json.Marshal(rewards.payouts)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO rewards (id, reserve, payouts) VALUES (1, ?, ?)", rewards.reserve, payouts)
		return err
	}
	updated, err := tx.ExecContext(ctx, "UPDATE rewards SET reserve = ? WHERE id = 1", rewards.reserve)
	if err != nil {
		return err
	}
	return requireUpdatedRow(updated, "missing rewards row in SQLite")
}

func writeBlock(ctx context.Context, tx *sql.Tx, chainID string, previousHeight int64, block *pendingBlock) error {
	if previousHeight == 0 {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO committed_block (id, chain_id, height, app_hash) VALUES (1, ?, ?, ?)
		`, chainID, block.height, block.appHash)
		return err
	}

	updated, err := tx.ExecContext(ctx, `
		UPDATE committed_block SET height = ?, app_hash = ?
		WHERE id = 1 AND height = ? AND chain_id = ?
	`, block.height, block.appHash, previousHeight, chainID)
	if err != nil {
		return err
	}
	return requireUpdatedRow(updated, "committed block changed in SQLite")
}

func requireUpdatedRow(updated sql.Result, message string) error {
	count, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New(message)
	}
	return nil
}

func writeAccounts(ctx context.Context, tx *sql.Tx, accounts ledger.State) error {
	if len(accounts) == 0 {
		return nil
	}
	upsert, err := tx.PrepareContext(ctx, `
		INSERT INTO accounts (address, balance, nonce) VALUES (?, ?, ?)
		ON CONFLICT(address) DO UPDATE SET balance = excluded.balance, nonce = excluded.nonce
	`)
	if err != nil {
		return err
	}
	defer upsert.Close()

	for address, account := range accounts {
		if _, err := upsert.ExecContext(ctx, address[:], account.Balance, account.Nonce); err != nil {
			return err
		}
	}
	return nil
}
