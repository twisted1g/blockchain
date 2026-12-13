package rpcclient

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"

	rpchttp "github.com/cometbft/cometbft/rpc/client/http"
	"github.com/cometbft/cometbft/types"

	"github.com/twisted1g/blockchain/internal/api"
	"github.com/twisted1g/blockchain/internal/ledger"
)

type Client struct {
	rpc *rpchttp.HTTP
}

func New(endpoint string) (*Client, error) {
	rpc, err := rpchttp.New(endpoint, "/websocket")
	if err != nil {
		return nil, err
	}
	return &Client{rpc: rpc}, nil
}

type Status struct {
	ChainID    string
	Height     int64
	CatchingUp bool
}

func (client *Client) Status(ctx context.Context) (Status, error) {
	result, err := client.rpc.Status(ctx)
	if err != nil {
		return Status{}, err
	}
	return Status{
		ChainID:    result.NodeInfo.Network,
		Height:     result.SyncInfo.LatestBlockHeight,
		CatchingUp: result.SyncInfo.CatchingUp,
	}, nil
}

func (client *Client) Balance(ctx context.Context, address ledger.Address) (ledger.Account, error) {
	result, err := client.rpc.ABCIQuery(ctx, api.BalancePath, address[:])
	if err != nil {
		return ledger.Account{}, err
	}
	response := result.Response
	if response.Code != 0 {
		return ledger.Account{}, fmt.Errorf("balance query failed (code %d): %s", response.Code, response.Log)
	}
	var account ledger.Account
	if err := json.Unmarshal(response.Value, &account); err != nil {
		return ledger.Account{}, fmt.Errorf("decode balance: %w", err)
	}
	return account, nil
}

type TxResult struct {
	Hash   string
	Height int64
	Code   uint32
	Log    string
}

// Broadcast returns the hash even if the node's reply is lost or times out.
func (client *Client) Broadcast(ctx context.Context, data []byte) (TxResult, error) {
	tx := types.Tx(data)
	hash := hex.EncodeToString(tx.Hash())
	response, err := client.rpc.BroadcastTxCommit(ctx, tx)
	if err != nil {
		return TxResult{Hash: hash}, err
	}
	if response.CheckTx.Code != 0 {
		return TxResult{
			Hash: hash,
			Code: response.CheckTx.Code,
			Log:  response.CheckTx.Log,
		}, nil
	}
	return TxResult{
		Hash:   hash,
		Height: response.Height,
		Code:   response.TxResult.Code,
		Log:    response.TxResult.Log,
	}, nil
}

func (client *Client) Tx(ctx context.Context, hash []byte) (TxResult, error) {
	response, err := client.rpc.Tx(ctx, hash, false)
	if err != nil {
		return TxResult{}, err
	}
	return TxResult{
		Hash:   hex.EncodeToString(response.Hash),
		Height: response.Height,
		Code:   response.TxResult.Code,
		Log:    response.TxResult.Log,
	}, nil
}
