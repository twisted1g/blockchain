package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/spf13/cobra"

	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/rpcclient"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := newCLI().ExecuteContext(ctx); err != nil {
		os.Exit(1)
	}
}

type cli struct {
	endpoint string
	timeout  time.Duration
}

func newCLI() *cobra.Command {
	opts := &cli{}
	root := &cobra.Command{
		Use:          "bcctl",
		Short:        "Manage keys and transfers on the local blockchain",
		SilenceUsage: true,
	}
	root.PersistentFlags().StringVar(&opts.endpoint, "rpc", "http://127.0.0.1:26657", "CometBFT RPC URL")
	root.PersistentFlags().DurationVar(&opts.timeout, "timeout", 15*time.Second, "RPC operation deadline")
	root.AddCommand(keygen(), address(), opts.balance(), opts.transfer(), opts.tx(), opts.status())
	return root
}

func (opts *cli) withRPC(run func(*cobra.Command, []string, context.Context, *rpcclient.Client) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if opts.timeout <= 0 {
			return errors.New("--timeout must be positive")
		}
		client, err := rpcclient.New(opts.endpoint)
		if err != nil {
			return fmt.Errorf("configure RPC: %w", err)
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), opts.timeout)
		defer cancel()
		return run(cmd, args, ctx, client)
	}
}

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
			printTx(cmd, result)
			return nil
		}),
	}
}

func printTx(cmd *cobra.Command, result rpcclient.TxResult) {
	switch {
	case result.Height == 0:
		fmt.Fprintf(cmd.OutOrStdout(), "hash=%s status=rejected code=%d log=%q\n", result.Hash, result.Code, result.Log)
	case result.Code != 0:
		fmt.Fprintf(cmd.OutOrStdout(), "hash=%s status=failed height=%d code=%d log=%q\n",
			result.Hash, result.Height, result.Code, result.Log)
	default:
		fmt.Fprintf(cmd.OutOrStdout(), "hash=%s status=confirmed height=%d\n", result.Hash, result.Height)
	}
}
