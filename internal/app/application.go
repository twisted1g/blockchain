package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sync"

	abci "github.com/cometbft/cometbft/abci/types"

	"github.com/twisted1g/blockchain/internal/api"
	"github.com/twisted1g/blockchain/internal/ledger"
)

type Application struct {
	abci.BaseApplication
	mu            sync.Mutex
	store         *store
	state         ledger.State
	chainID       string
	initialHeight int64
	height        int64
	appHash       []byte
	pending       *pendingBlock
}

type pendingBlock struct {
	height  int64
	appHash []byte
	changes ledger.State
}

func Open(path string) (*Application, error) {
	store, err := openStore(path)
	if err != nil {
		return nil, err
	}
	app := &Application{store: store}
	if err := store.load(app); err != nil {
		store.db.Close()
		return nil, fmt.Errorf("load application state: %w", err)
	}
	return app, nil
}

func (app *Application) Close() error {
	return app.store.db.Close()
}

func ValidateGenesis(data []byte) error {
	_, _, err := genesisState(data)
	if err != nil {
		return fmt.Errorf("invalid genesis app_state: %w", err)
	}
	return nil
}

func (app *Application) InitChain(_ context.Context, req *abci.RequestInitChain) (*abci.ResponseInitChain, error) {
	app.mu.Lock()
	defer app.mu.Unlock()

	if app.height != 0 {
		return nil, errors.New("cannot initialize a chain with committed blocks")
	}
	state, hash, err := genesisState(req.AppStateBytes)
	if err != nil {
		return nil, fmt.Errorf("invalid genesis app_state: %w", err)
	}
	app.state = state
	app.appHash = hash
	app.chainID = req.ChainId
	app.initialHeight = max(1, req.InitialHeight)
	app.pending = nil
	return &abci.ResponseInitChain{AppHash: app.appHash}, nil
}

func genesisState(data []byte) (ledger.State, []byte, error) {
	state := make(ledger.State)
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		// Genesis files from the empty application have no app_state and use an empty AppHash.
		return state, nil, nil
	}
	var genesis struct {
		Accounts []struct {
			Address string `json:"address"`
			Balance *int64 `json:"balance"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(data, &genesis); err != nil {
		return nil, nil, err
	}
	for _, entry := range genesis.Accounts {
		address, err := ledger.ParseAddress(entry.Address)
		if err != nil {
			return nil, nil, fmt.Errorf("account %q: %w", entry.Address, err)
		}
		if entry.Balance == nil || *entry.Balance < 0 {
			return nil, nil, fmt.Errorf("account %s must have a nonnegative balance", address)
		}
		if _, exists := state[address]; exists {
			return nil, nil, fmt.Errorf("duplicate account %s", address)
		}
		state[address] = ledger.Account{Balance: *entry.Balance}
	}
	hash := state.Hash()
	return state, hash[:], nil
}

func (app *Application) Info(context.Context, *abci.RequestInfo) (*abci.ResponseInfo, error) {
	app.mu.Lock()
	defer app.mu.Unlock()

	return &abci.ResponseInfo{LastBlockHeight: app.height, LastBlockAppHash: app.appHash}, nil
}

func (app *Application) CheckTx(_ context.Context, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	app.mu.Lock()
	defer app.mu.Unlock()

	code := ledger.CheckTransfer(app.chainID, app.state, req.Tx)
	return &abci.ResponseCheckTx{Code: uint32(code), Log: code.String()}, nil
}

func (app *Application) InsertTx(context.Context, *abci.RequestInsertTx) (*abci.ResponseInsertTx, error) {
	// The node uses CometBFT's flood mempool rather than managing a mempool in ABCI.
	return &abci.ResponseInsertTx{Code: uint32(ledger.CodeInvalidFormat)}, nil
}

func (app *Application) Query(_ context.Context, req *abci.RequestQuery) (*abci.ResponseQuery, error) {
	app.mu.Lock()
	defer app.mu.Unlock()

	switch {
	case req.Path != api.BalancePath:
		return &abci.ResponseQuery{Code: 1, Log: "unknown query path"}, nil
	case req.Prove || (req.Height != 0 && req.Height != app.height):
		return &abci.ResponseQuery{Code: 1, Log: "balance queries support the latest state without proofs"}, nil
	case len(req.Data) != len(ledger.Address{}):
		return &abci.ResponseQuery{Code: 1, Log: "address must be 32 bytes"}, nil
	}
	address := ledger.Address(req.Data)
	value, err := json.Marshal(app.state[address])
	if err != nil {
		return nil, err
	}
	return &abci.ResponseQuery{Key: address[:], Value: value, Height: app.height}, nil
}

func (app *Application) FinalizeBlock(_ context.Context, req *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	app.mu.Lock()
	defer app.mu.Unlock()

	want := app.height + 1
	if app.height == 0 {
		want = app.initialHeight
	}
	if app.chainID == "" || req.Height != want {
		return nil, fmt.Errorf("cannot finalize block at height %d (expected %d on an initialized chain)", req.Height, want)
	}
	result := ledger.ExecuteBlock(app.chainID, app.state, req.Txs)
	hash := result.AppHash[:]
	if len(app.appHash) == 0 {
		hash = nil // Preserve the original hash when replaying or extending the unfunded legacy chain.
	}
	txResults := make([]*abci.ExecTxResult, len(result.Codes))
	for i, code := range result.Codes {
		txResults[i] = &abci.ExecTxResult{Code: uint32(code), Log: code.String()}
	}
	app.pending = &pendingBlock{height: req.Height, appHash: hash, changes: result.Changes}
	return &abci.ResponseFinalizeBlock{AppHash: hash, TxResults: txResults}, nil
}

func (app *Application) Commit(ctx context.Context, _ *abci.RequestCommit) (*abci.ResponseCommit, error) {
	app.mu.Lock()
	defer app.mu.Unlock()

	block := app.pending
	if block == nil {
		return nil, errors.New("cannot commit without a finalized block")
	}
	changes := block.changes
	if app.height == 0 {
		changes = maps.Clone(app.state)
		maps.Copy(changes, block.changes)
	}
	if err := app.store.save(ctx, app.chainID, app.height, block, changes); err != nil {
		return nil, fmt.Errorf("commit block at height %d: %w", block.height, err)
	}
	maps.Copy(app.state, block.changes)
	app.height = block.height
	app.appHash = block.appHash
	app.pending = nil
	return &abci.ResponseCommit{}, nil
}
