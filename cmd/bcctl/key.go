package main

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/twisted1g/blockchain/internal/ledger"
)

func keygen() *cobra.Command {
	var filename string
	cmd := &cobra.Command{
		Use:   "keygen --out FILE",
		Short: "Create an Ed25519 key and print its public address",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, key, err := ed25519.GenerateKey(nil)
			if err != nil {
				return fmt.Errorf("generate key: %w", err)
			}
			if err := writeKey(filename, key); err != nil {
				return fmt.Errorf("save key: %w", err)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), keyAddress(key))
			return err
		},
	}
	cmd.Flags().StringVar(&filename, "out", "", "new private key file")
	cmd.MarkFlagRequired("out")
	return cmd
}

func address() *cobra.Command {
	var filename string
	cmd := &cobra.Command{
		Use:   "address --key FILE",
		Short: "Print the public address of a saved key",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			key, err := readKey(filename)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), keyAddress(key))
			return err
		},
	}
	cmd.Flags().StringVar(&filename, "key", "", "private key file")
	cmd.MarkFlagRequired("key")
	return cmd
}

func writeKey(filename string, key ed25519.PrivateKey) error {
	file, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(key.Seed())
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(filename))
	}
	return nil
}

func readKey(filename string) (ed25519.PrivateKey, error) {
	seed, err := os.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("read private key: %w", err)
	}
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid Ed25519 private key file")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func keyAddress(key ed25519.PrivateKey) ledger.Address {
	publicKey := key.Public().(ed25519.PublicKey)
	return ledger.AddressFromPublicKey([ed25519.PublicKeySize]byte(publicKey))
}
