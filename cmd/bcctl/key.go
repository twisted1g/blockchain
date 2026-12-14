package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/spf13/cobra"

	"github.com/twisted1g/blockchain/internal/ledger"
)

func keygen() *cobra.Command {
	var filename string
	cmd := &cobra.Command{
		Use:   "keygen --out FILE",
		Short: "Create an ML-DSA-65 key and print its public address",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var seed [mldsa65.SeedSize]byte
			if _, err := rand.Read(seed[:]); err != nil {
				return fmt.Errorf("generate key: %w", err)
			}
			publicKey, _ := mldsa65.NewKeyFromSeed(&seed)
			if err := writeKey(filename, ledger.EncodeWalletKey(seed)); err != nil {
				return fmt.Errorf("save key: %w", err)
			}
			_, err := fmt.Fprintln(cmd.OutOrStdout(), keyAddress(publicKey))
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
			key, _, err := readKey(filename)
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

func writeKey(filename string, data []byte) error {
	file, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(filename))
	}
	return nil
}

func readKey(filename string) (*mldsa65.PublicKey, *mldsa65.PrivateKey, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, nil, fmt.Errorf("read private key: %w", err)
	}
	return ledger.DecodeWalletKey(data)
}

func keyAddress(key *mldsa65.PublicKey) ledger.Address {
	return ledger.AddressFromPublicKey([mldsa65.PublicKeySize]byte(key.Bytes()))
}
