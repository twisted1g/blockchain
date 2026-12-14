package rpcclient

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	rpctypes "github.com/cometbft/cometbft/rpc/jsonrpc/types"
	"github.com/cometbft/cometbft/types"

	"github.com/twisted1g/blockchain/internal/api"
	"github.com/twisted1g/blockchain/internal/ledger"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrIndexNotReady = errors.New("transaction index is not ready")
)

type Transaction struct {
	TxResult
	Index     uint32 `json:"index"`
	Bytes     []byte `json:"bytes"`
	Sender    string `json:"sender,omitempty"`
	Recipient string `json:"recipient,omitempty"`
	Amount    *int64 `json:"amount,omitempty,string"`
	Nonce     *int64 `json:"nonce,omitempty,string"`
}

func transaction(result *ctypes.ResultTx) Transaction {
	data := []byte(result.Tx)
	if data == nil {
		data = []byte{}
	}
	tx := Transaction{
		TxResult: TxResult{Hash: hex.EncodeToString(result.Hash), Height: result.Height, Code: result.TxResult.Code, Log: result.TxResult.Log},
		Index:    result.Index,
		Bytes:    data,
	}
	if decoded, err := ledger.DecodeTransaction(result.Tx); err == nil {
		tx.Sender = ledger.AddressFromPublicKey(decoded.SenderKey).String()
		tx.Recipient = decoded.Recipient.String()
		tx.Amount = &decoded.Amount
		tx.Nonce = &decoded.Nonce
	}
	return tx
}

func (client *Client) Transaction(ctx context.Context, hash []byte) (Transaction, error) {
	result, err := client.rpc.Tx(ctx, hash, false)
	if err != nil {
		var rpcErr *rpctypes.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Data == fmt.Sprintf("tx (%X) not found", hash) {
			return Transaction{}, ErrNotFound
		}
		return Transaction{}, err
	}
	return transaction(result), nil
}

type Block struct {
	Height       int64         `json:"height,string"`
	Hash         string        `json:"hash"`
	Time         time.Time     `json:"time"`
	Proposer     string        `json:"proposer"`
	AppHash      string        `json:"app_hash"`
	Transactions []Transaction `json:"transactions"`
}

func (client *Client) Block(ctx context.Context, height int64) (Block, error) {
	status, err := client.Status(ctx)
	if err != nil {
		return Block{}, err
	}
	if height < max(1, status.EarliestHeight) || height > status.Height {
		return Block{}, ErrNotFound
	}
	result, err := client.rpc.Block(ctx, &height)
	if err != nil {
		return Block{}, err
	}
	if result.Block == nil {
		return Block{}, ErrNotFound
	}
	results, err := client.rpc.BlockResults(ctx, &height)
	if err != nil {
		return Block{}, err
	}
	if len(results.TxsResults) != len(result.Block.Txs) {
		return Block{}, errors.New("inconsistent block results")
	}
	block := Block{
		Height: height, Hash: hex.EncodeToString(result.BlockID.Hash), Time: result.Block.Time,
		Proposer: hex.EncodeToString(result.Block.ProposerAddress), AppHash: hex.EncodeToString(results.AppHash),
		Transactions: make([]Transaction, len(result.Block.Txs)),
	}
	for i, raw := range result.Block.Txs {
		if results.TxsResults[i] == nil {
			return Block{}, errors.New("missing transaction result")
		}
		block.Transactions[i] = transaction(&ctypes.ResultTx{Hash: types.Tx(raw).Hash(), Height: height, Index: uint32(i), Tx: raw, TxResult: *results.TxsResults[i]})
	}
	return block, nil
}

func (client *Client) IndexedHeight(ctx context.Context, maximum int64) (int64, error) {
	page, size := 1, 1
	result, err := client.rpc.BlockSearch(ctx, fmt.Sprintf("block.height <= %d", maximum), &page, &size, "desc")
	if err != nil {
		return 0, err
	}
	if len(result.Blocks) == 0 || result.Blocks[0] == nil || result.Blocks[0].Block == nil {
		return 0, ErrIndexNotReady
	}
	block := result.Blocks[0].Block
	indexed, err := client.rpc.TxSearch(ctx, fmt.Sprintf("tx.height = %d", block.Height), false, &page, &size, "asc")
	if err != nil {
		return 0, err
	}
	if indexed.TotalCount != len(block.Txs) {
		return 0, ErrIndexNotReady
	}
	return block.Height, nil
}

func (client *Client) Transfers(ctx context.Context, address ledger.Address, direction string, height int64, offset, limit int) ([]Transaction, error) {
	if direction != api.TransferSender && direction != api.TransferRecipient {
		return nil, errors.New("invalid transfer direction")
	}
	if height < 1 || offset < 0 || limit < 1 || limit > 101 {
		return nil, errors.New("invalid transfer range")
	}
	query := fmt.Sprintf("%s.%s = '%s' AND tx.height <= %d", api.TransferEvent, direction, address, height)
	items := make([]Transaction, 0, limit)
	size := 100
	for len(items) < limit {
		page := offset/size + 1
		result, err := client.rpc.TxSearch(ctx, query, false, &page, &size, "desc")
		if err != nil {
			return nil, err
		}
		skip := offset % size
		if skip >= len(result.Txs) {
			break
		}
		for _, tx := range result.Txs[skip:] {
			if tx == nil {
				return nil, errors.New("missing indexed transaction")
			}
			items = append(items, transaction(tx))
			offset++
			if len(items) == limit {
				break
			}
		}
		if offset >= result.TotalCount {
			break
		}
	}
	return items, nil
}
