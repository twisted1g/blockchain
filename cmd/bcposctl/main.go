package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/spf13/cobra"
	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/pos"
	"github.com/twisted1g/blockchain/internal/posnode"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := newCLI().ExecuteContext(ctx); err != nil {
		os.Exit(1)
	}
}

type cli struct {
	rpc     string
	timeout time.Duration
}

func (c *cli) run(fn func(*cobra.Command, []string, context.Context, *posnode.Client) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if c.timeout <= 0 {
			return errors.New("--timeout must be positive")
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), c.timeout)
		defer cancel()
		return fn(cmd, args, ctx, posnode.NewClient(c.rpc))
	}
}

func printJSON(cmd *cobra.Command, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), string(data))
	return err
}

func newCLI() *cobra.Command {
	c := &cli{}
	root := &cobra.Command{Use: "bcposctl", Short: "Manage wallets and staking on the PoS testnet", SilenceUsage: true}
	root.PersistentFlags().StringVar(&c.rpc, "rpc", "http://127.0.0.1:8081", "PoS operator RPC URL")
	root.PersistentFlags().DurationVar(&c.timeout, "timeout", 15*time.Second, "operation deadline")
	root.AddCommand(keygen(false), keygen(true), walletAddress(), c.transfer(), c.stake(pos.Bond), c.stake(pos.Unbond))
	query := func(use, path string, args cobra.PositionalArgs) *cobra.Command {
		return &cobra.Command{Use: use, Args: args, RunE: c.run(func(cmd *cobra.Command, values []string, ctx context.Context, client *posnode.Client) error {
			endpoint := path
			if len(values) > 0 {
				endpoint += url.PathEscape(values[0])
			}
			var raw json.RawMessage
			_, err := client.Request(ctx, "GET", endpoint, nil, &raw)
			if err != nil {
				return err
			}
			return printJSON(cmd, raw)
		})}
	}
	root.AddCommand(query("status", "/status", cobra.NoArgs), query("balance ADDRESS", "/accounts/", cobra.ExactArgs(1)), query("validators", "/validators", cobra.NoArgs), query("block HEIGHT", "/blocks/", cobra.ExactArgs(1)), query("tx HASH", "/transactions/", cobra.ExactArgs(1)))
	root.AddCommand(c.history(), c.proof())
	return root
}

func keygen(validator bool) *cobra.Command {
	var out string
	name := "keygen"
	if validator {
		name = "validator-keygen"
	}
	cmd := &cobra.Command{Use: name + " --out FILE", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if validator {
			public, err := posnode.GenerateValidator(out)
			if err != nil {
				return err
			}
			id := pos.IDFromPublicKey(public)
			return printJSON(cmd, map[string]string{"validator_id": hex.EncodeToString(id[:]), "public_key": hex.EncodeToString(public[:])})
		}
		address, err := posnode.GenerateWallet(out)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), address.String())
		return err
	}}
	cmd.Flags().StringVar(&out, "out", "", "new private key file")
	cmd.MarkFlagRequired("out")
	return cmd
}

func walletAddress() *cobra.Command {
	var path string
	cmd := &cobra.Command{Use: "address --key FILE", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		key, err := posnode.ReadWallet(path)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), walletAddressOf(key))
		return err
	}}
	cmd.Flags().StringVar(&path, "key", "", "wallet private key")
	cmd.MarkFlagRequired("key")
	return cmd
}
func walletAddressOf(key *mldsa65.PrivateKey) string {
	return ledger.AddressFromPublicKey([mldsa65.PublicKeySize]byte(key.Public().(*mldsa65.PublicKey).Bytes())).String()
}

func send(cmd *cobra.Command, ctx context.Context, client *posnode.Client, data []byte) error {
	hash := pos.TransactionHash(data)
	text := hex.EncodeToString(hash[:])
	result, err := client.Submit(ctx, data)
	if err == nil && result.Hash != text {
		err = errors.New("RPC returned a different transaction hash")
	}
	if err == nil && result.Height == 0 && result.Code == 0 {
		result, err = client.WaitTransaction(ctx, text)
	}
	if err != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "hash=%s status=unknown\n", text)
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "hash=%s status=%s height=%d code=%d log=%q\n", result.Hash, result.Status, result.Height, result.Code, result.Log)
	if result.Code != 0 {
		return fmt.Errorf("transaction failed: %s", result.Log)
	}
	return nil
}

func (c *cli) transfer() *cobra.Command {
	var keyFile, to string
	var amount int64
	cmd := &cobra.Command{Use: "transfer --key FILE --to ADDRESS --amount UNITS", Args: cobra.NoArgs, RunE: c.run(func(cmd *cobra.Command, _ []string, ctx context.Context, client *posnode.Client) error {
		if amount <= 0 {
			return errors.New("amount must be positive")
		}
		recipient, err := ledger.ParseAddress(to)
		if err != nil {
			return err
		}
		key, err := posnode.ReadWallet(keyFile)
		if err != nil {
			return err
		}
		status, err := client.Status(ctx)
		if err != nil {
			return err
		}
		account, err := client.Account(ctx, walletAddressOf(key))
		if err != nil {
			return err
		}
		tx := ledger.Transaction{Version: 2, ChainID: status.ChainID, Recipient: recipient, Amount: amount, Nonce: account.Nonce}
		if err := tx.Sign(key); err != nil {
			return err
		}
		data, err := tx.MarshalBinary()
		if err != nil {
			return err
		}
		return send(cmd, ctx, client, data)
	})}
	cmd.Flags().StringVar(&keyFile, "key", "", "wallet private key")
	cmd.Flags().StringVar(&to, "to", "", "recipient address")
	cmd.Flags().Int64Var(&amount, "amount", 0, "transfer amount")
	for _, name := range []string{"key", "to", "amount"} {
		cmd.MarkFlagRequired(name)
	}
	return cmd
}

func (c *cli) stake(kind uint8) *cobra.Command {
	var walletFile, validatorFile, publicHex string
	var amount int64
	name := "bond"
	if kind == pos.Unbond {
		name = "unbond"
	}
	cmd := &cobra.Command{Use: name + " --key FILE --validator-key FILE --amount UNITS", Args: cobra.NoArgs, RunE: c.run(func(cmd *cobra.Command, _ []string, ctx context.Context, client *posnode.Client) error {
		if amount <= 0 {
			return errors.New("amount must be positive")
		}
		wallet, err := posnode.ReadWallet(walletFile)
		if err != nil {
			return err
		}
		var validator *mldsa65.PrivateKey
		var public pos.PublicKey
		if validatorFile != "" && publicHex != "" {
			return errors.New("choose --validator-key or --validator-public")
		}
		if validatorFile != "" {
			validator, err = posnode.ReadValidator(validatorFile)
			if err != nil {
				return err
			}
			public = pos.PublicKey(validator.Public().(*mldsa65.PublicKey).Bytes())
		} else if kind == pos.Unbond && len(publicHex) == 3904 {
			if _, err := hex.Decode(public[:], []byte(publicHex)); err != nil {
				return err
			}
		} else {
			return errors.New("validator key is required; unbond also accepts --validator-public")
		}
		status, err := client.Status(ctx)
		if err != nil {
			return err
		}
		networkBytes, err := hex.DecodeString(status.NetworkID)
		if err != nil || len(networkBytes) != 32 {
			return errors.New("invalid network ID in RPC status")
		}
		account, err := client.Account(ctx, walletAddressOf(wallet))
		if err != nil {
			return err
		}
		tx := pos.StakeTransaction{ChainID: status.ChainID, Kind: kind, ValidatorKey: public, Amount: amount, Nonce: account.Nonce}
		if err := tx.Sign(pos.Hash(networkBytes), wallet, validator); err != nil {
			return err
		}
		data, err := tx.MarshalBinary()
		if err != nil {
			return err
		}
		return send(cmd, ctx, client, data)
	})}
	cmd.Flags().StringVar(&walletFile, "key", "", "owner wallet private key")
	cmd.Flags().StringVar(&validatorFile, "validator-key", "", "validator private key")
	cmd.Flags().StringVar(&publicHex, "validator-public", "", "public validator key for unbond")
	cmd.Flags().Int64Var(&amount, "amount", 0, "stake amount")
	cmd.MarkFlagRequired("key")
	cmd.MarkFlagRequired("amount")
	return cmd
}

func (c *cli) history() *cobra.Command {
	var limit int
	var snapshot, before int64
	var index uint32
	cmd := &cobra.Command{Use: "history ADDRESS", Args: cobra.ExactArgs(1), RunE: c.run(func(cmd *cobra.Command, args []string, ctx context.Context, client *posnode.Client) error {
		address, err := ledger.ParseAddress(args[0])
		if err != nil {
			return err
		}
		query := url.Values{"limit": {strconv.Itoa(limit)}, "snapshot": {strconv.FormatInt(snapshot, 10)}}
		if before > 0 {
			query.Set("before_height", strconv.FormatInt(before, 10))
			query.Set("before_index", strconv.FormatUint(uint64(index), 10))
		}
		var raw json.RawMessage
		_, err = client.Request(ctx, "GET", "/accounts/"+address.String()+"/transactions?"+query.Encode(), nil, &raw)
		if err != nil {
			return err
		}
		return printJSON(cmd, raw)
	})}
	cmd.Flags().IntVar(&limit, "limit", 20, "page size")
	cmd.Flags().Int64Var(&snapshot, "snapshot", 0, "fixed history height (0 selects current)")
	cmd.Flags().Int64Var(&before, "before-height", 0, "exclusive last position height")
	cmd.Flags().Uint32Var(&index, "before-index", 0, "exclusive last position index")
	return cmd
}

func (c *cli) proof() *cobra.Command {
	return &cobra.Command{Use: "proof HEIGHT INDEX", Short: "Verify inclusion against the RPC node's block header", Args: cobra.ExactArgs(2), RunE: c.run(func(cmd *cobra.Command, args []string, ctx context.Context, client *posnode.Client) error {
		height, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil || height <= 0 {
			return errors.New("invalid height")
		}
		index, err := strconv.ParseUint(args[1], 10, 32)
		if err != nil {
			return err
		}
		var result posnode.ProofResponse
		_, err = client.Request(ctx, "GET", fmt.Sprintf("/blocks/%d/proof/%d", height, index), nil, &result)
		if err != nil {
			return err
		}
		header, err := pos.ParseHeader(result.Header)
		if err != nil {
			return err
		}
		proof, err := pos.ParseTransactionProof(result.Proof)
		if err != nil {
			return err
		}
		if header.Height != height || proof.Index != uint32(index) {
			return errors.New("RPC returned a proof for another position")
		}
		if !proof.Verify(header.TxRoot, header.TxCount, result.Transaction) {
			return errors.New("invalid inclusion proof")
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "height=%d index=%d verified=true root=%x\n", height, index, header.TxRoot)
		return err
	})}
}
