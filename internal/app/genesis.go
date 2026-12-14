package app

import (
	"encoding/hex"
	"encoding/json"
	"errors"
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
		return errors.New("genesis needs one payout address for each validator")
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
		ProtocolVersion uint8            `json:"protocol_version"`
		Accounts        []genesisAccount `json:"accounts"`
		Rewards         genesisRewards   `json:"rewards"`
	}
	if err := json.Unmarshal(data, &genesis); err != nil {
		return chainState{}, err
	}
	if genesis.ProtocolVersion != ledger.TransactionVersion {
		return chainState{}, fmt.Errorf("protocol_version must be %d; create a new genesis for this protocol", ledger.TransactionVersion)
	}
	rewards, err := genesis.Rewards.state()
	if err != nil {
		return chainState{}, err
	}
	accounts, err := genesisAccounts(genesis.Accounts, rewards.reserve)
	if err != nil {
		return chainState{}, err
	}
	state := chainState{accounts: accounts, rewards: rewards}
	hash := state.hash(nil)
	state.appHash = hash[:]
	return state, nil
}

func genesisAccounts(entries []genesisAccount, reserve int64) (ledger.State, error) {
	accounts := make(ledger.State, len(entries))
	total := reserve
	for _, account := range entries {
		address, err := ledger.ParseAddress(account.Address)
		if err != nil {
			return nil, fmt.Errorf("account %q: %w", account.Address, err)
		}
		if account.Balance == nil || *account.Balance < 0 {
			return nil, fmt.Errorf("account %s must have a nonnegative balance", address)
		}
		if _, exists := accounts[address]; exists {
			return nil, fmt.Errorf("duplicate account %s", address)
		}
		if *account.Balance > math.MaxInt64-total {
			return nil, errors.New("initial balances and reward reserve exceed int64")
		}
		total += *account.Balance
		accounts[address] = ledger.Account{Balance: *account.Balance}
	}
	return accounts, nil
}

func (genesis genesisRewards) state() (rewardState, error) {
	if genesis.Reserve == nil || *genesis.Reserve < 0 {
		return rewardState{}, errors.New("rewards must have a nonnegative reserve")
	}
	if len(genesis.Payouts) == 0 {
		return rewardState{}, errors.New("rewards must have validator payouts")
	}
	payouts := make(map[string]ledger.Address, len(genesis.Payouts))
	for _, payout := range genesis.Payouts {
		validator, err := hex.DecodeString(payout.Validator)
		if err != nil || len(validator) != crypto.AddressSize {
			return rewardState{}, fmt.Errorf("invalid validator address %q", payout.Validator)
		}
		key := hex.EncodeToString(validator)
		if _, exists := payouts[key]; exists {
			return rewardState{}, fmt.Errorf("duplicate validator payout %s", key)
		}
		address, err := ledger.ParseAddress(payout.Address)
		if err != nil {
			return rewardState{}, fmt.Errorf("payout for validator %s: %w", key, err)
		}
		payouts[key] = address
	}
	return rewardState{reserve: *genesis.Reserve, payouts: payouts}, nil
}
