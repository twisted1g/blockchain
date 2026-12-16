package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/twisted1g/blockchain/internal/posnode"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newCLI().ExecuteContext(ctx); err != nil {
		os.Exit(1)
	}
}

func newCLI() *cobra.Command {
	root := &cobra.Command{Use: "bcposnode", Short: "Run the PoS BFT testnet", SilenceUsage: true}
	var home, listen, rpc string
	start := &cobra.Command{Use: "start", Short: "Start a validator or observer from its home directory", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		config, err := posnode.LoadConfig(home)
		if err != nil {
			return err
		}
		if listen != "" {
			config.Listen = listen
		}
		if rpc != "" {
			config.RPCListen = rpc
		}
		node, err := posnode.NewNode(cmd.Context(), config)
		if err != nil {
			return err
		}
		defer node.Close()
		if err := node.Start(); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "rpc=%s peers=%v\n", node.RPCAddress(), node.Addresses())
		return node.Wait()
	}}
	start.Flags().StringVar(&home, "home", ".bcposnode", "node directory")
	start.Flags().StringVar(&listen, "listen", "", "override libp2p listen multiaddress")
	start.Flags().StringVar(&rpc, "rpc-listen", "", "override operator HTTP address")
	var out string
	var opts posnode.TestnetOptions
	testnet := &cobra.Command{Use: "init-testnet", Short: "Create fresh validator homes and a common genesis", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if err := posnode.InitTestnet(out, opts); err != nil {
			return err
		}
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "testnet=%s validators=%d\n", out, opts.Count)
		return err
	}}
	testnet.Flags().StringVar(&out, "out", "pos-testnet", "new testnet directory")
	testnet.Flags().IntVar(&opts.Count, "validators", 4, "initial validator count")
	testnet.Flags().StringVar(&opts.ChainID, "chain-id", "", "unique chain ID (random by default)")
	testnet.Flags().StringSliceVar(&opts.Hosts, "hosts", nil, "optional DNS names, one per validator")
	testnet.Flags().IntVar(&opts.P2PPort, "p2p-port", 27656, "first local P2P port, or shared container port")
	testnet.Flags().IntVar(&opts.RPCPort, "rpc-port", 8081, "first local RPC port, or shared container port")
	testnet.Flags().Int64Var(&opts.Reserve, "reserve", 2, "genesis reward reserve")
	var newHome, genesis, initialListen, initialRPC string
	var peers []string
	init := &cobra.Command{Use: "init", Short: "Create a fresh node for an existing trusted genesis", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return posnode.InitNode(newHome, genesis, initialListen, initialRPC, peers)
	}}
	init.Flags().StringVar(&newHome, "home", ".bcposnode", "new node directory")
	init.Flags().StringVar(&genesis, "genesis", "", "trusted genesis file")
	init.MarkFlagRequired("genesis")
	init.Flags().StringVar(&initialListen, "listen", "/ip4/127.0.0.1/tcp/27756", "libp2p listen multiaddress")
	init.Flags().StringVar(&initialRPC, "rpc-listen", "127.0.0.1:8091", "operator HTTP address")
	init.Flags().StringSliceVar(&peers, "bootstrap", nil, "bootstrap multiaddresses including /p2p/PeerID")
	root.AddCommand(start, testnet, init)
	return root
}
