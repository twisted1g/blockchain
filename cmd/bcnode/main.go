package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/cometbft/cometbft/cmd/cometbft/commands"
	"github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/libs/cli"
	"github.com/cometbft/cometbft/libs/log"
	"github.com/cometbft/cometbft/node"
	"github.com/cometbft/cometbft/p2p"
	"github.com/cometbft/cometbft/privval"
	"github.com/cometbft/cometbft/proxy"
	"github.com/cometbft/cometbft/types"

	"github.com/twisted1g/blockchain/internal/app"
)

func main() {
	root := commands.RootCmd
	root.Use = "bcnode"
	root.Short = "Run a local blockchain node"
	root.AddCommand(commands.InitFilesCmd, commands.TestnetFilesCmd, commands.NewRunNodeCmd(newNode))

	cli.PrepareBaseCmd(root, "BCNODE", ".bcnode").Execute()
}

func newNode(cfg *config.Config, logger log.Logger) (*node.Node, error) {
	nodeKey, err := p2p.LoadOrGenNodeKey(cfg.NodeKeyFile())
	if err != nil {
		return nil, fmt.Errorf("load node key: %w", err)
	}

	if err := os.MkdirAll(cfg.DBDir(), 0o700); err != nil {
		return nil, fmt.Errorf("create node data directory: %w", err)
	}
	application, err := app.Open(filepath.Join(cfg.DBDir(), "application.sqlite"))
	if err != nil {
		return nil, err
	}

	n, err := node.NewNode(
		cfg,
		privval.LoadOrGenFilePV(cfg.PrivValidatorKeyFile(), cfg.PrivValidatorStateFile()),
		nodeKey,
		proxy.NewLocalClientCreator(application),
		validatedGenesis(cfg),
		config.DefaultDBProvider,
		node.DefaultMetricsProvider(cfg.Instrumentation),
		logger,
	)
	if err != nil {
		application.Close()
		return nil, err
	}
	return n, nil
}

func validatedGenesis(cfg *config.Config) node.GenesisDocProvider {
	load := node.DefaultGenesisDocProviderFunc(cfg)
	return func() (*types.GenesisDoc, error) {
		genesis, err := load()
		if err != nil {
			return nil, err
		}
		if err := app.ValidateGenesis(genesis.AppState, genesis.Validators); err != nil {
			return nil, err
		}
		return genesis, nil
	}
}
