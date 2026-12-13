package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/spf13/cobra"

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
