package rpcclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	ChainID        string `json:"chain_id"`
	Height         int64  `json:"height,string"`
	EarliestHeight int64  `json:"earliest_height,string"`
	CatchingUp     bool   `json:"catching_up"`
}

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

type TxResult struct {
	Hash   string `json:"hash"`
	Height int64  `json:"height,string"`
	Code   uint32 `json:"code"`
	Log    string `json:"log"`
}

func (tx TxResult) Status() string {
	switch {
	case tx.Height == 0:
		return "rejected"
	case tx.Code != 0:
		return "failed"
	default:
		return "confirmed"
	}
}

func ParseTxHash(value string) ([]byte, error) {
	hash := make([]byte, sha256.Size)
	if len(value) != hex.EncodedLen(len(hash)) {
		return nil, errors.New("transaction hash must contain 64 hexadecimal digits")
	}
	if _, err := hex.Decode(hash, []byte(value)); err != nil {
		return nil, errors.New("transaction hash must contain 64 hexadecimal digits")
	}
	return hash, nil
}

func HashTransaction(data []byte) string {
	return hex.EncodeToString(types.Tx(data).Hash())
}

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
