package pos

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/twisted1g/blockchain/internal/ledger"
)

const MaxGenesisBytes = 16 << 20

type Genesis struct {
	ProtocolVersion uint8              `json:"protocol_version"`
	ChainID         string             `json:"chain_id"`
	Accounts        []GenesisAccount   `json:"accounts"`
	Reserve         int64              `json:"reserve,string"`
	Validators      []GenesisValidator `json:"validators"`
}

type GenesisAccount struct {
	Address string `json:"address"`
	Balance int64  `json:"balance,string"`
}

type GenesisValidator struct {
	PublicKey string `json:"public_key"`
	Owner     string `json:"owner"`
	Stake     int64  `json:"stake,string"`
}

func DecodeGenesis(data []byte) (*State, error) {
	if len(data) > MaxGenesisBytes {
		return nil, errors.New("genesis exceeds size limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var genesis Genesis
	if err := decoder.Decode(&genesis); err != nil {
		return nil, fmt.Errorf("decode PoS genesis: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("trailing data after genesis")
	}
	return NewState(genesis)
}

func NewState(genesis Genesis) (*State, error) {
	if genesis.ProtocolVersion != BlockVersion || !validPoSChainID(genesis.ChainID) {
		return nil, errors.New("invalid PoS genesis version or chain ID")
	}
	state := &State{chainID: genesis.ChainID, accounts: make(ledger.State), reserve: genesis.Reserve, validators: make(map[ValidatorID]ValidatorRecord)}
	add := func(amount int64) bool {
		if amount < 0 || state.supply > math.MaxInt64-amount {
			return false
		}
		state.supply += amount
		return true
	}
	if !add(genesis.Reserve) {
		return nil, errors.New("invalid genesis reserve")
	}
	for _, entry := range genesis.Accounts {
		address, err := ledger.ParseAddress(entry.Address)
		if err != nil {
			return nil, err
		}
		if _, ok := state.accounts[address]; ok {
			return nil, errors.New("duplicate genesis account")
		}
		if !add(entry.Balance) {
			return nil, errors.New("invalid balance or overflowing genesis supply")
		}
		state.accounts[address] = ledger.Account{Balance: entry.Balance}
	}
	if len(genesis.Validators) < 1 || len(genesis.Validators) > MaxValidators {
		return nil, errors.New("invalid genesis validator count")
	}
	for _, entry := range genesis.Validators {
		var key PublicKey
		if len(entry.PublicKey) != hex.EncodedLen(len(key)) {
			return nil, errors.New("invalid genesis validator key length")
		}
		if _, err := hex.Decode(key[:], []byte(entry.PublicKey)); err != nil {
			return nil, err
		}
		owner, err := ledger.ParseAddress(entry.Owner)
		if err != nil {
			return nil, err
		}
		id := IDFromPublicKey(key)
		if _, ok := state.validators[id]; ok {
			return nil, errors.New("duplicate genesis validator identifier")
		}
		if entry.Stake <= 0 || !add(entry.Stake) {
			return nil, errors.New("invalid stake or overflowing genesis supply")
		}
		state.validators[id] = ValidatorRecord{PublicKey: key, Owner: owner, ActiveStake: entry.Stake}
	}
	if err := state.validate(); err != nil {
		return nil, err
	}
	network, err := NetworkID(state.chainID, state.Hash())
	if err != nil {
		return nil, err
	}
	state.networkID = network
	return state, nil
}
