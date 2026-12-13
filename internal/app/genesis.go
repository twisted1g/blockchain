package app

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"

	"github.com/cometbft/cometbft/crypto"
	"github.com/cometbft/cometbft/types"

	"github.com/twisted1g/blockchain/internal/ledger"
)

type genesisAccount struct {
	Address string `json:"address"`
	Balance *int64 `json:"balance"`
}

type genesisRewards struct {
	Reserve *int64 `json:"reserve"`
	Payouts []struct {
		Validator string `json:"validator"`
		Address   string `json:"address"`
	} `json:"payouts"`
}

func ValidateGenesis(data []byte, validators []types.GenesisValidator) error {
	state, err := decodeGenesis(data)
	if err != nil {
		return fmt.Errorf("invalid genesis app_state: %w", err)
	}
	if len(state.rewards.payouts) != len(validators) {
		return fmt.Errorf("genesis needs one payout address for each validator")
	}
	for _, validator := range validators {
		if _, ok := state.rewards.payouts[hex.EncodeToString(validator.Address)]; !ok {
			return fmt.Errorf("genesis has no payout address for validator %s", validator.Address)
		}
	}
	return nil
}

func decodeGenesis(data []byte) (chainState, error) {
	var genesis struct {
		Accounts []genesisAccount `json:"accounts"`
		Rewards  genesisRewards   `json:"rewards"`
	}
	if err := json.Unmarshal(data, &genesis); err != nil {
		return chainState{}, err
	}
	if genesis.Rewards.Reserve == nil || *genesis.Rewards.Reserve < 0 {
		return chainState{}, fmt.Errorf("rewards must have a nonnegative reserve")
	}
	payouts := make(map[string]ledger.Address, len(genesis.Rewards.Payouts))
	for _, payout := range genesis.Rewards.Payouts {
		validator, err := hex.DecodeString(payout.Validator)
		if err != nil || len(validator) != crypto.AddressSize {
			return chainState{}, fmt.Errorf("invalid validator address %q", payout.Validator)
		}
		key := hex.EncodeToString(validator)
		if _, exists := payouts[key]; exists {
			return chainState{}, fmt.Errorf("duplicate validator payout %s", key)
		}
		address, err := ledger.ParseAddress(payout.Address)
		if err != nil {
			return chainState{}, fmt.Errorf("payout for validator %s: %w", key, err)
		}
		payouts[key] = address
	}
	if len(payouts) == 0 {
		return chainState{}, fmt.Errorf("rewards must have validator payouts")
	}
	state := chainState{
		accounts: make(ledger.State),
		rewards:  rewardState{reserve: *genesis.Rewards.Reserve, payouts: payouts},
	}
	total := state.rewards.reserve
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
		if *account.Balance > math.MaxInt64-total {
			return chainState{}, fmt.Errorf("initial balances and reward reserve exceed int64")
		}
		total += *account.Balance
		state.accounts[address] = ledger.Account{Balance: *account.Balance}
	}
	hash := state.rewards.hash(state.accounts.Hash())
	state.appHash = hash[:]
	return state, nil
}
