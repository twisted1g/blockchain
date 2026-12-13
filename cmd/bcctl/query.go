package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/rpcclient"
)

func (opts *cli) status() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the chain ID, height, and sync status",
		Args:  cobra.NoArgs,
		RunE: opts.withRPC(func(cmd *cobra.Command, _ []string, ctx context.Context, client *rpcclient.Client) error {
			status, err := client.Status(ctx)
			if err != nil {
				return fmt.Errorf("get node status: %w", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "chain_id=%s height=%d catching_up=%t\n",
				status.ChainID, status.Height, status.CatchingUp)
			return nil
		}),
	}
}

func (opts *cli) balance() *cobra.Command {
	return &cobra.Command{
		Use:   "balance ADDRESS",
		Short: "Show a confirmed balance and the next outgoing nonce",
		Args:  cobra.ExactArgs(1),
		RunE: opts.withRPC(func(cmd *cobra.Command, args []string, ctx context.Context, client *rpcclient.Client) error {
			address, err := ledger.ParseAddress(args[0])
			if err != nil {
				return err
			}
			account, err := client.Balance(ctx, address)
			if err != nil {
				return fmt.Errorf("get balance: %w", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "address=%s balance=%d nonce=%d\n", address, account.Balance, account.Nonce)
			return nil
		}),
	}
}

func (opts *cli) tx() *cobra.Command {
	return &cobra.Command{
		Use:   "tx HASH",
		Short: "Look up the result and block height of a transaction",
		Args:  cobra.ExactArgs(1),
		RunE: opts.withRPC(func(cmd *cobra.Command, args []string, ctx context.Context, client *rpcclient.Client) error {
			hash, err := hex.DecodeString(args[0])
			if err != nil || len(hash) != sha256.Size {
				return errors.New("transaction hash must contain 64 hexadecimal digits")
			}
			result, err := client.Tx(ctx, hash)
			if err != nil {
				return fmt.Errorf("look up transaction: %w", err)
			}
			printTx(cmd.OutOrStdout(), result)
			return nil
		}),
	}
}
