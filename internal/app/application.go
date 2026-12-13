package app

import (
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
	committed     chainState
	initialHeight int64
	pending       *pendingBlock
}

type chainState struct {
	accounts ledger.State
	chainID  string
	height   int64
	appHash  []byte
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
	committed, err := store.load()
	if err != nil {
		store.db.Close()
		return nil, fmt.Errorf("load application state: %w", err)
	}
	return &Application{store: store, committed: committed}, nil
}

func (app *Application) Close() error {
	return app.store.db.Close()
}

func (app *Application) InitChain(_ context.Context, req *abci.RequestInitChain) (*abci.ResponseInitChain, error) {
	app.mu.Lock()
	defer app.mu.Unlock()

	if app.committed.height != 0 {
		return nil, errors.New("cannot initialize a chain with committed blocks")
	}
	state, err := decodeGenesis(req.AppStateBytes)
	if err != nil {
		return nil, fmt.Errorf("invalid genesis app_state: %w", err)
	}
	state.chainID = req.ChainId
	app.committed = state
	app.initialHeight = max(1, req.InitialHeight)
	app.pending = nil
	return &abci.ResponseInitChain{AppHash: state.appHash}, nil
}

func (app *Application) Info(context.Context, *abci.RequestInfo) (*abci.ResponseInfo, error) {
	app.mu.Lock()
	defer app.mu.Unlock()

	return &abci.ResponseInfo{LastBlockHeight: app.committed.height, LastBlockAppHash: app.committed.appHash}, nil
}

func (app *Application) CheckTx(_ context.Context, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	app.mu.Lock()
	defer app.mu.Unlock()

	code := ledger.CheckTransfer(app.committed.chainID, app.committed.accounts, req.Tx)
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
	case req.Prove || (req.Height != 0 && req.Height != app.committed.height):
		return &abci.ResponseQuery{Code: 1, Log: "balance queries support the latest state without proofs"}, nil
	case len(req.Data) != len(ledger.Address{}):
		return &abci.ResponseQuery{Code: 1, Log: "address must be 32 bytes"}, nil
	}
	address := ledger.Address(req.Data)
	value, err := json.Marshal(app.committed.accounts[address])
	if err != nil {
		return nil, err
	}
	return &abci.ResponseQuery{Key: address[:], Value: value, Height: app.committed.height}, nil
}

func (app *Application) FinalizeBlock(_ context.Context, req *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	app.mu.Lock()
	defer app.mu.Unlock()

	want := app.committed.height + 1
	if app.committed.height == 0 {
		want = app.initialHeight
	}
	if app.committed.chainID == "" || req.Height != want {
		return nil, fmt.Errorf("cannot finalize block at height %d (expected %d on an initialized chain)", req.Height, want)
	}
	result := ledger.ExecuteBlock(app.committed.chainID, app.committed.accounts, req.Txs)
	hash := result.AppHash[:]
	if len(app.committed.appHash) == 0 {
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
	if app.committed.height == 0 {
		changes = maps.Clone(app.committed.accounts)
		maps.Copy(changes, block.changes)
	}
	if err := app.store.save(ctx, app.committed.chainID, app.committed.height, block, changes); err != nil {
		return nil, fmt.Errorf("commit block at height %d: %w", block.height, err)
	}
	maps.Copy(app.committed.accounts, block.changes)
	app.committed.height = block.height
	app.committed.appHash = block.appHash
	app.pending = nil
	return &abci.ResponseCommit{}, nil
}
