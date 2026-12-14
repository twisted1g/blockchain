package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	abci "github.com/cometbft/cometbft/abci/types"

	"github.com/twisted1g/blockchain/internal/api"
	"github.com/twisted1g/blockchain/internal/ledger"
)

type Application struct {
	abci.BaseApplication
	mu            sync.RWMutex
	store         *store
	committed     chainState
	initialHeight int64
	pending       *pendingBlock
}

type chainState struct {
	accounts ledger.State
	rewards  rewardState
	chainID  string
	height   int64
	appHash  []byte
}

func (state chainState) hash(changes ledger.State) [32]byte {
	return state.rewards.hash(state.accounts.HashWithChanges(changes))
}

type pendingBlock struct {
	height  int64
	appHash []byte
	changes ledger.State
	rewards rewardState
}

func Open(path string) (*Application, error) {
	stateStore, err := openStore(path)
	if err != nil {
		return nil, err
	}
	committed, err := stateStore.load()
	if err != nil {
		stateStore.close()
		return nil, fmt.Errorf("load application state: %w", err)
	}
	return &Application{store: stateStore, committed: committed}, nil
}

func (app *Application) Close() error {
	return app.store.close()
}

func (app *Application) InitChain(_ context.Context, req *abci.RequestInitChain) (*abci.ResponseInitChain, error) {
	app.mu.Lock()
	defer app.mu.Unlock()

	if app.committed.height != 0 {
		return nil, errors.New("cannot initialize a chain with committed blocks")
	}
	if req.ChainId == "" {
		return nil, errors.New("cannot initialize a chain without a chain ID")
	}
	state, err := decodeGenesis(req.AppStateBytes)
	if err != nil {
		return nil, fmt.Errorf("invalid genesis app_state: %w", err)
	}
	state.chainID = req.ChainId
	app.committed = state
	app.initialHeight = max(1, req.InitialHeight)
	app.pending = nil
	return &abci.ResponseInitChain{AppHash: slices.Clone(state.appHash)}, nil
}

func (app *Application) Info(context.Context, *abci.RequestInfo) (*abci.ResponseInfo, error) {
	app.mu.RLock()
	defer app.mu.RUnlock()

	return &abci.ResponseInfo{
		AppVersion:       ledger.TransactionVersion,
		LastBlockHeight:  app.committed.height,
		LastBlockAppHash: slices.Clone(app.committed.appHash),
	}, nil
}

func (app *Application) CheckTx(_ context.Context, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	app.mu.RLock()
	defer app.mu.RUnlock()

	code := ledger.CheckTransfer(app.committed.chainID, app.committed.accounts, req.Tx)
	return &abci.ResponseCheckTx{Code: uint32(code), Log: code.String()}, nil
}

func (app *Application) InsertTx(context.Context, *abci.RequestInsertTx) (*abci.ResponseInsertTx, error) {
	// The flood mempool submits transactions through CheckTx.
	return &abci.ResponseInsertTx{Code: uint32(ledger.CodeInvalidFormat)}, nil
}

func (app *Application) Query(_ context.Context, req *abci.RequestQuery) (*abci.ResponseQuery, error) {
	app.mu.RLock()
	defer app.mu.RUnlock()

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
	state := app.committed
	result := ledger.ExecuteBlock(state.chainID, state.accounts, req.Txs)
	changes := result.Changes
	// Only successful transfers write accounts.
	if len(changes) != 0 {
		if err := state.rewards.pay(req.ProposerAddress, state.accounts, changes); err != nil {
			return nil, err
		}
	}
	hash := state.hash(changes)
	if state.height == 0 {
		// The first commit also persists the accounts funded in genesis.
		accounts := maps.Clone(state.accounts)
		maps.Copy(accounts, changes)
		changes = accounts
	}

	txResults := make([]*abci.ExecTxResult, len(result.Transfers))
	for i, transfer := range result.Transfers {
		txResults[i] = transferResponse(transfer)
	}
	app.pending = &pendingBlock{height: req.Height, appHash: hash[:], changes: changes, rewards: state.rewards}
	return &abci.ResponseFinalizeBlock{AppHash: slices.Clone(hash[:]), TxResults: txResults}, nil
}

func transferResponse(transfer ledger.TransferResult) *abci.ExecTxResult {
	response := &abci.ExecTxResult{Code: uint32(transfer.Code), Log: transfer.Code.String()}
	if transfer.Code == ledger.CodeOK {
		response.Events = []abci.Event{{
			Type: api.TransferEvent,
			Attributes: []abci.EventAttribute{
				{Key: api.TransferSender, Value: transfer.Sender.String(), Index: true},
				{Key: api.TransferRecipient, Value: transfer.Recipient.String(), Index: true},
			},
		}}
	}
	return response
}

func (app *Application) Commit(ctx context.Context, _ *abci.RequestCommit) (*abci.ResponseCommit, error) {
	app.mu.Lock()
	defer app.mu.Unlock()

	block := app.pending
	if block == nil {
		return nil, errors.New("cannot commit without a finalized block")
	}
	if err := app.store.save(ctx, app.committed.chainID, app.committed.height, block); err != nil {
		return nil, fmt.Errorf("commit block at height %d: %w", block.height, err)
	}
	maps.Copy(app.committed.accounts, block.changes)
	app.committed.rewards = block.rewards
	app.committed.height = block.height
	app.committed.appHash = block.appHash
	app.pending = nil
	return &abci.ResponseCommit{}, nil
}
