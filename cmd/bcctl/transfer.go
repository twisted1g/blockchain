package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/rpcclient"
)

type transferFlags struct {
	keyFile   string
	recipient string
	amount    int64
}

func (opts *cli) transfer() *cobra.Command {
	var flags transferFlags
	cmd := &cobra.Command{
		Use:   "transfer --key FILE --to ADDRESS --amount UNITS",
		Short: "Sign and send a transfer and wait for confirmation",
		Args:  cobra.NoArgs,
		RunE:  opts.withRPC(flags.run),
	}
	cmd.Flags().StringVar(&flags.keyFile, "key", "", "sender's private key file")
	cmd.Flags().StringVar(&flags.recipient, "to", "", "recipient address")
	cmd.Flags().Int64Var(&flags.amount, "amount", 0, "amount in minimal units")
	cmd.MarkFlagRequired("key")
	cmd.MarkFlagRequired("to")
	cmd.MarkFlagRequired("amount")
	return cmd
}

func (flags *transferFlags) run(cmd *cobra.Command, _ []string, ctx context.Context, client *rpcclient.Client) error {
	if flags.amount <= 0 {
		return errors.New("--amount must be positive")
	}
	recipient, err := ledger.ParseAddress(flags.recipient)
	if err != nil {
		return fmt.Errorf("recipient: %w", err)
	}
	publicKey, key, err := readKey(flags.keyFile)
	if err != nil {
		return err
	}

	status, err := client.Status(ctx)
	if err != nil {
		return fmt.Errorf("get chain ID: %w", err)
	}
	account, err := client.Balance(ctx, keyAddress(publicKey))
	if err != nil {
		return fmt.Errorf("get sender nonce: %w", err)
	}
	tx := ledger.Transaction{
		Version:   ledger.TransactionVersion,
		ChainID:   status.ChainID,
		Recipient: recipient,
		Amount:    flags.amount,
		Nonce:     account.Nonce,
	}
	if err := tx.Sign(key); err != nil {
		return fmt.Errorf("sign transfer: %w", err)
	}
	data, err := tx.MarshalBinary()
	if err != nil {
		return fmt.Errorf("encode transfer: %w", err)
	}

	result, err := client.Broadcast(ctx, data)
	if err != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "hash=%s status=unknown\n", result.Hash)
		return fmt.Errorf("transfer confirmation unavailable: %w", err)
	}
	printTx(cmd.OutOrStdout(), result)
	if result.Code != 0 {
		return fmt.Errorf("transfer rejected (code %d): %s", result.Code, result.Log)
	}
	return nil
}

func printTx(out io.Writer, result rpcclient.TxResult) {
	switch {
	case result.Height == 0:
		fmt.Fprintf(out, "hash=%s status=rejected code=%d log=%q\n", result.Hash, result.Code, result.Log)
	case result.Code != 0:
		fmt.Fprintf(out, "hash=%s status=failed height=%d code=%d log=%q\n",
			result.Hash, result.Height, result.Code, result.Log)
	default:
		fmt.Fprintf(out, "hash=%s status=confirmed height=%d\n", result.Hash, result.Height)
	}
}
