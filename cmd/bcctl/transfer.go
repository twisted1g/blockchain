package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/rpcclient"
)

type transferRequest struct {
	keyFile   string
	recipient string
	amount    int64
}

func (opts *cli) transfer() *cobra.Command {
	var request transferRequest
	cmd := &cobra.Command{
		Use:   "transfer --key FILE --to ADDRESS --amount UNITS",
		Short: "Sign and send a transfer and wait for confirmation",
		Args:  cobra.NoArgs,
		RunE:  opts.withRPC(request.run),
	}
	cmd.Flags().StringVar(&request.keyFile, "key", "", "sender's private key file")
	cmd.Flags().StringVar(&request.recipient, "to", "", "recipient address")
	cmd.Flags().Int64Var(&request.amount, "amount", 0, "amount in minimal units")
	cmd.MarkFlagRequired("key")
	cmd.MarkFlagRequired("to")
	cmd.MarkFlagRequired("amount")
	return cmd
}

func (request *transferRequest) run(cmd *cobra.Command, _ []string, ctx context.Context, client *rpcclient.Client) error {
	if request.amount <= 0 {
		return errors.New("--amount must be positive")
	}
	recipient, err := ledger.ParseAddress(request.recipient)
	if err != nil {
		return fmt.Errorf("recipient: %w", err)
	}
	key, err := readKey(request.keyFile)
	if err != nil {
		return err
	}

	status, err := client.Status(ctx)
	if err != nil {
		return fmt.Errorf("get chain ID: %w", err)
	}
	account, err := client.Balance(ctx, keyAddress(key))
	if err != nil {
		return fmt.Errorf("get sender nonce: %w", err)
	}
	tx := ledger.Transaction{
		Version:   ledger.TransactionVersion,
		ChainID:   status.ChainID,
		Recipient: recipient,
		Amount:    request.amount,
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
	printTx(cmd, result)
	if result.Code != 0 {
		return fmt.Errorf("transfer rejected (code %d): %s", result.Code, result.Log)
	}
	return nil
}
