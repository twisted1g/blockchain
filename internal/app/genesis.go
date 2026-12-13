package app

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/twisted1g/blockchain/internal/ledger"
)

type genesisAccount struct {
	Address string `json:"address"`
	Balance *int64 `json:"balance"`
}

func ValidateGenesis(data []byte) error {
	if _, err := decodeGenesis(data); err != nil {
		return fmt.Errorf("invalid genesis app_state: %w", err)
	}
	return nil
}

func decodeGenesis(data []byte) (chainState, error) {
	state := chainState{accounts: make(ledger.State)}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		// A legacy genesis without app_state must keep its empty AppHash.
		return state, nil
	}

	var genesis struct {
		Accounts []genesisAccount `json:"accounts"`
	}
	if err := json.Unmarshal(data, &genesis); err != nil {
		return chainState{}, err
	}
	for _, account := range genesis.Accounts {
		address, err := ledger.ParseAddress(account.Address)
		if err != nil {
			return chainState{}, fmt.Errorf("account %q: %w", account.Address, err)
		}
		if account.Balance == nil || *account.Balance < 0 {
			return chainState{}, fmt.Errorf("account %s must have a nonnegative balance", address)
		}
		if _, exists := state.accounts[address]; exists {
			return chainState{}, fmt.Errorf("duplicate account %s", address)
		}
		state.accounts[address] = ledger.Account{Balance: *account.Balance}
	}
	hash := state.accounts.Hash()
	state.appHash = hash[:]
	return state, nil
}
