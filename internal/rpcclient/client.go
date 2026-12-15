package rpcclient

import (
	"context"
	"encoding/json"
	"fmt"

	rpchttp "github.com/cometbft/cometbft/rpc/client/http"
	"github.com/cometbft/cometbft/types"

	"github.com/twisted1g/blockchain/internal/api"
	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/nodeapi"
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

type Status = nodeapi.Status

func (client *Client) Status(ctx context.Context) (Status, error) {
	result, err := client.rpc.Status(ctx)
	if err != nil {
		return Status{}, err
	}
	return Status{
		ChainID:        result.NodeInfo.Network,
		Height:         result.SyncInfo.LatestBlockHeight,
		EarliestHeight: result.SyncInfo.EarliestBlockHeight,
		CatchingUp:     result.SyncInfo.CatchingUp,
	}, nil
}

func (client *Client) Balance(ctx context.Context, address ledger.Address) (ledger.Account, error) {
	account, _, err := client.Account(ctx, address)
	return account, err
}

func (client *Client) Account(ctx context.Context, address ledger.Address) (ledger.Account, int64, error) {
	result, err := client.rpc.ABCIQuery(ctx, api.BalancePath, address[:])
	if err != nil {
		return ledger.Account{}, 0, err
	}
	response := result.Response
	if response.Code != 0 {
		return ledger.Account{}, 0, fmt.Errorf("balance query failed (code %d): %s", response.Code, response.Log)
	}
	var account ledger.Account
	if err := json.Unmarshal(response.Value, &account); err != nil {
		return ledger.Account{}, 0, fmt.Errorf("decode balance: %w", err)
	}
	return account, response.Height, nil
}

type TxResult = nodeapi.TxResult

func ParseTxHash(value string) ([]byte, error) { return nodeapi.ParseTxHash(value) }
func HashTransaction(data []byte) string       { return nodeapi.HashTransaction(data) }

// Broadcast returns the hash even if the node's reply is lost or times out.
func (client *Client) Broadcast(ctx context.Context, data []byte) (TxResult, error) {
	hash := HashTransaction(data)
	response, err := client.rpc.BroadcastTxCommit(ctx, types.Tx(data))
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
	result, err := client.Transaction(ctx, hash)
	return result.TxResult, err
}
