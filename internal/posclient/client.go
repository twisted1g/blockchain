// Package posclient adapts the operator RPC to the wallet's node contract.
package posclient

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/twisted1g/blockchain/internal/api"
	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/nodeapi"
	"github.com/twisted1g/blockchain/internal/pos"
	"github.com/twisted1g/blockchain/internal/posnode"
)

type Client struct{ rpc *posnode.Client }

var _ nodeapi.Backend = (*Client)(nil)

func (c *Client) Staking(ctx context.Context) (nodeapi.StakingState, error) {
	var response struct {
		ChainID         string                   `json:"chain_id"`
		NetworkID       string                   `json:"network_id"`
		Height          int64                    `json:"height,string"`
		EffectiveHeight int64                    `json:"effective_height,string"`
		Items           []nodeapi.StakeValidator `json:"items"`
	}
	_, err := c.rpc.Request(ctx, "GET", "/validators", nil, &response)
	if err != nil {
		return nodeapi.StakingState{}, err
	}
	if _, err := nodeapi.ParseTxHash(response.NetworkID); err != nil || response.ChainID == "" || response.Height < 0 || response.EffectiveHeight != response.Height+1 {
		return nodeapi.StakingState{}, errors.New("inconsistent PoS staking state")
	}
	if response.Items == nil {
		response.Items = []nodeapi.StakeValidator{}
	}
	return nodeapi.StakingState{ChainID: response.ChainID, NetworkID: response.NetworkID, Height: response.Height, EffectiveHeight: response.EffectiveHeight, MinimumStake: pos.MinimumStake, ActivationDelay: pos.StakeDelay, Validators: response.Items}, nil
}

func New(endpoint string) (*Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("PoS RPC URL must be an absolute HTTP(S) URL without query or fragment")
	}
	rpc := posnode.NewClient(endpoint)
	rpc.HTTP.Timeout = 0 // The API request context bounds submission and polling.
	return &Client{rpc: rpc}, nil
}

func (c *Client) Status(ctx context.Context) (nodeapi.Status, error) {
	s, err := c.rpc.Status(ctx)
	if err != nil {
		return nodeapi.Status{}, err
	}
	earliest := int64(0)
	if s.Height > 0 {
		earliest = 1
	}
	return nodeapi.Status{ChainID: s.ChainID, Height: s.Height, EarliestHeight: earliest, CatchingUp: s.CatchingUp}, nil
}

func (c *Client) Account(ctx context.Context, address ledger.Address) (ledger.Account, int64, error) {
	a, err := c.rpc.Account(ctx, address.String())
	return ledger.Account{Balance: a.Balance, Nonce: a.Nonce}, a.Height, err
}

func (c *Client) Broadcast(ctx context.Context, data []byte) (nodeapi.TxResult, error) {
	hash := nodeapi.HashTransaction(data)
	x, err := c.rpc.Submit(ctx, data)
	unknown := nodeapi.TxResult{Hash: hash}
	if err != nil {
		return unknown, err
	}
	if x.Hash != hash {
		return unknown, errors.New("PoS RPC returned another transaction hash")
	}
	if x.Height == 0 && x.Code == 0 {
		x, err = c.rpc.WaitTransaction(ctx, hash)
		if err != nil {
			return unknown, err
		}
	}
	if x.Hash != hash || x.Height < 0 || (x.Height == 0 && x.Code == 0) {
		return unknown, errors.New("ambiguous PoS submission result")
	}
	return result(x), nil
}

func result(x posnode.TransactionResponse) nodeapi.TxResult {
	return nodeapi.TxResult{Hash: x.Hash, Height: x.Height, Code: x.Code, Log: x.Log}
}

func transaction(x posnode.TransactionResponse) (nodeapi.Transaction, error) {
	if x.Height < 1 || x.Hash != nodeapi.HashTransaction(x.Bytes) {
		return nodeapi.Transaction{}, errors.New("inconsistent PoS transaction")
	}
	tx := nodeapi.Transaction{TxResult: result(x), Index: x.Index, Bytes: append([]byte{}, x.Bytes...)}
	nodeapi.DecodeTransfer(&tx)
	if stake, err := pos.ParseStakeTransaction(x.Bytes); err == nil {
		tx.Kind = "bond"
		if stake.Kind == pos.Unbond {
			tx.Kind = "unbond"
		}
		id := pos.IDFromPublicKey(stake.ValidatorKey)
		tx.ValidatorID = hex.EncodeToString(id[:])
		tx.Sender = ledger.AddressFromPublicKey(stake.WalletKey).String()
		tx.Amount = &stake.Amount
		tx.Nonce = &stake.Nonce
	}
	return tx, nil
}

func (c *Client) Transaction(ctx context.Context, hash []byte) (nodeapi.Transaction, error) {
	if len(hash) != 32 {
		return nodeapi.Transaction{}, errors.New("invalid transaction hash")
	}
	want := hex.EncodeToString(hash)
	var x posnode.TransactionResponse
	code, err := c.rpc.Request(ctx, "GET", "/transactions/"+want, nil, &x)
	if code == 404 || (err == nil && code == 202) {
		return nodeapi.Transaction{}, nodeapi.ErrNotFound
	}
	if err != nil {
		return nodeapi.Transaction{}, err
	}
	if x.Hash != want {
		return nodeapi.Transaction{}, errors.New("PoS RPC returned another transaction hash")
	}
	return transaction(x)
}

func (c *Client) Block(ctx context.Context, height int64) (nodeapi.Block, error) {
	if height < 1 {
		return nodeapi.Block{}, nodeapi.ErrNotFound
	}
	var r struct {
		Height       int64                         `json:"height,string"`
		Hash         string                        `json:"hash"`
		Time         time.Time                     `json:"time"`
		Proposer     string                        `json:"proposer"`
		AppHash      string                        `json:"app_hash"`
		Transactions []posnode.TransactionResponse `json:"transactions"`
	}
	code, err := c.rpc.Request(ctx, "GET", fmt.Sprintf("/blocks/%d", height), nil, &r)
	if code == 404 {
		return nodeapi.Block{}, nodeapi.ErrNotFound
	}
	if err != nil {
		return nodeapi.Block{}, err
	}
	if r.Height != height {
		return nodeapi.Block{}, errors.New("PoS RPC returned another block height")
	}
	b := nodeapi.Block{Height: r.Height, Hash: r.Hash, Time: r.Time, Proposer: r.Proposer, AppHash: r.AppHash, Transactions: make([]nodeapi.Transaction, len(r.Transactions))}
	for i, x := range r.Transactions {
		if x.Height != height || x.Index != uint32(i) {
			return nodeapi.Block{}, errors.New("inconsistent PoS block position")
		}
		tx, err := transaction(x)
		if err != nil {
			return nodeapi.Block{}, err
		}
		b.Transactions[i] = tx
	}
	return b, nil
}

func (c *Client) IndexedHeight(ctx context.Context, maximum int64) (int64, error) {
	s, err := c.Status(ctx)
	if err != nil {
		return 0, err
	}
	if s.Height < 1 || maximum < 1 {
		return 0, nodeapi.ErrIndexNotReady
	}
	// SQL commits state and indexes together; there is no separate index lag.
	return min(s.Height, maximum), nil
}

func (c *Client) Transfers(ctx context.Context, address ledger.Address, direction string, snapshot int64, offset, limit int) ([]nodeapi.Transaction, error) {
	if (direction != api.TransferSender && direction != api.TransferRecipient) || snapshot < 1 || offset < 0 || limit < 1 || limit > 101 {
		return nil, errors.New("invalid transfer range")
	}
	query := url.Values{"direction": {direction}, "snapshot": {fmt.Sprint(snapshot)}, "offset": {fmt.Sprint(offset)}, "limit": {fmt.Sprint(limit)}}
	var records []posnode.TransactionResponse
	_, err := c.rpc.Request(ctx, "GET", "/accounts/"+address.String()+"/transfers?"+query.Encode(), nil, &records)
	if err != nil {
		return nil, err
	}
	items := make([]nodeapi.Transaction, len(records))
	for i, x := range records {
		tx, err := transaction(x)
		if err != nil {
			return nil, err
		}
		if tx.Code != 0 || tx.Height > snapshot || (direction == api.TransferSender && tx.Sender != address.String()) || (direction == api.TransferRecipient && tx.Recipient != address.String()) || (i > 0 && (tx.Height > items[i-1].Height || (tx.Height == items[i-1].Height && tx.Index >= items[i-1].Index))) {
			return nil, errors.New("inconsistent PoS transfer index")
		}
		items[i] = tx
	}
	if len(items) > limit {
		return nil, errors.New("oversized PoS history response")
	}
	return items, nil
}
