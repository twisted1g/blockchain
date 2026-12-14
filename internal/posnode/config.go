package posnode

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	libcrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/pos"
)

const validatorKeyHeader = "blockchain:pos:validator:v1\x00"

type Config struct {
	Home              string   `json:"-"`
	Genesis           string   `json:"genesis"`
	ValidatorKey      string   `json:"validator_key"`
	NetworkKey        string   `json:"network_key"`
	Listen            string   `json:"listen"`
	RPCListen         string   `json:"rpc_listen"`
	Bootstrap         []string `json:"bootstrap"`
	BlockIntervalMS   int64    `json:"block_interval_ms"`
	ProposalTimeoutMS int64    `json:"proposal_timeout_ms"`
	VoteTimeoutMS     int64    `json:"vote_timeout_ms"`
	TimeoutDeltaMS    int64    `json:"timeout_delta_ms"`
}

func (c Config) path(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(c.Home, path)
}

func LoadConfig(home string) (Config, error) {
	absolute, err := filepath.Abs(home)
	if err != nil {
		return Config{}, err
	}
	data, err := readLimited(filepath.Join(absolute, "config.json"), 64<<10)
	if err != nil {
		return Config{}, err
	}
	var c Config
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c); err != nil {
		return c, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return c, errors.New("trailing config data")
	}
	c.Home = absolute
	if c.Genesis == "" || c.NetworkKey == "" || c.Listen == "" || c.RPCListen == "" {
		return c, errors.New("node config is missing required paths or addresses")
	}
	if c.BlockIntervalMS <= 0 || c.BlockIntervalMS > 60_000 || c.ProposalTimeoutMS <= c.BlockIntervalMS || c.ProposalTimeoutMS > 60_000 || c.VoteTimeoutMS <= 0 || c.VoteTimeoutMS > 60_000 || c.TimeoutDeltaMS <= 0 || c.TimeoutDeltaMS > 60_000 {
		return c, errors.New("invalid node timing configuration")
	}
	if len(c.Bootstrap) > 32 {
		return c, errors.New("too many bootstrap peers")
	}
	for _, address := range c.Bootstrap {
		addr, err := ma.NewMultiaddr(address)
		if err != nil {
			return c, err
		}
		if _, err := peer.AddrInfoFromP2pAddr(addr); err != nil {
			return c, fmt.Errorf("bootstrap requires an expected Peer ID: %w", err)
		}
	}
	return c, nil
}

func (c Config) timeouts() pos.ConsensusTimeouts {
	return pos.ConsensusTimeouts{Propose: time.Duration(c.ProposalTimeoutMS) * time.Millisecond, Prevote: time.Duration(c.VoteTimeoutMS) * time.Millisecond, Precommit: time.Duration(c.VoteTimeoutMS) * time.Millisecond, Delta: time.Duration(c.TimeoutDeltaMS) * time.Millisecond}
}

func readLimited(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("file exceeds size limit")
	}
	return data, nil
}

func WriteNewFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	return errors.Join(writeErr, file.Close())
}

func GenerateWallet(path string) (ledger.Address, error) {
	var seed [mldsa65.SeedSize]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return ledger.Address{}, err
	}
	public, _ := mldsa65.NewKeyFromSeed(&seed)
	if err := WriteNewFile(path, ledger.EncodeWalletKey(seed)); err != nil {
		return ledger.Address{}, err
	}
	return ledger.AddressFromPublicKey([mldsa65.PublicKeySize]byte(public.Bytes())), nil
}

func GenerateValidator(path string) (pos.PublicKey, error) {
	var seed [mldsa65.SeedSize]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return pos.PublicKey{}, err
	}
	public, _ := mldsa65.NewKeyFromSeed(&seed)
	if err := WriteNewFile(path, append([]byte(validatorKeyHeader), seed[:]...)); err != nil {
		return pos.PublicKey{}, err
	}
	return pos.PublicKey(public.Bytes()), nil
}

func ReadValidator(path string) (*mldsa65.PrivateKey, error) {
	data, err := readLimited(path, 4096)
	if err != nil {
		return nil, err
	}
	seed, ok := bytes.CutPrefix(data, []byte(validatorKeyHeader))
	if !ok || len(seed) != mldsa65.SeedSize {
		return nil, errors.New("invalid PoS validator key file")
	}
	array := [mldsa65.SeedSize]byte(seed)
	_, key := mldsa65.NewKeyFromSeed(&array)
	return key, nil
}

func ReadWallet(path string) (*mldsa65.PrivateKey, error) {
	data, err := readLimited(path, 4096)
	if err != nil {
		return nil, err
	}
	_, key, err := ledger.DecodeWalletKey(data)
	return key, err
}

func generateNetwork(path string) (peer.ID, error) {
	key, _, err := libcrypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		return "", err
	}
	data, err := libcrypto.MarshalPrivateKey(key)
	if err != nil {
		return "", err
	}
	if err := WriteNewFile(path, data); err != nil {
		return "", err
	}
	return peer.IDFromPrivateKey(key)
}

type TestnetOptions struct {
	Count   int
	ChainID string
	Hosts   []string
	P2PPort int
	RPCPort int
	Reserve int64
}

// InitTestnet creates fresh keys and a common genesis. Existing paths are never overwritten.
func InitTestnet(directory string, opts TestnetOptions) error {
	if opts.Count < 1 || opts.Count > pos.MaxValidators || (len(opts.Hosts) != 0 && len(opts.Hosts) != opts.Count) {
		return errors.New("invalid validator count or host list")
	}
	if opts.P2PPort < 1 || opts.RPCPort < 1 || opts.P2PPort+opts.Count > 65536 || opts.RPCPort+opts.Count > 65536 {
		return errors.New("invalid testnet ports")
	}
	if opts.ChainID == "" {
		var id [6]byte
		if _, err := rand.Read(id[:]); err != nil {
			return err
		}
		opts.ChainID = "pos-local-" + hex.EncodeToString(id[:])
	}
	if _, err := pos.NetworkID(opts.ChainID, pos.Hash{}); err != nil {
		return err
	}
	if opts.Reserve < 0 || opts.Reserve > math.MaxInt64-int64(opts.Count)*11_000 {
		return errors.New("invalid genesis reserve")
	}
	root, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	if err := os.Mkdir(root, 0700); err != nil {
		return err
	}
	genesis := pos.Genesis{ProtocolVersion: 1, ChainID: opts.ChainID, Reserve: opts.Reserve}
	configs := make([]Config, opts.Count)
	addresses := make([]string, opts.Count)
	for i := 0; i < opts.Count; i++ {
		home := filepath.Join(root, fmt.Sprintf("node%d", i))
		if err := os.Mkdir(home, 0700); err != nil {
			return err
		}
		owner, err := GenerateWallet(filepath.Join(home, "wallet.key"))
		if err != nil {
			return err
		}
		validator, err := GenerateValidator(filepath.Join(home, "validator.key"))
		if err != nil {
			return err
		}
		id, err := generateNetwork(filepath.Join(home, "network.key"))
		if err != nil {
			return err
		}
		genesis.Accounts = append(genesis.Accounts, pos.GenesisAccount{Address: owner.String(), Balance: 10_000})
		genesis.Validators = append(genesis.Validators, pos.GenesisValidator{PublicKey: hex.EncodeToString(validator[:]), Owner: owner.String(), Stake: 1000})
		listen := fmt.Sprintf("/ip4/127.0.0.1/tcp/%d", opts.P2PPort+i)
		rpc := fmt.Sprintf("127.0.0.1:%d", opts.RPCPort+i)
		addresses[i] = fmt.Sprintf("%s/p2p/%s", listen, id)
		if len(opts.Hosts) > 0 {
			listen = fmt.Sprintf("/ip4/0.0.0.0/tcp/%d", opts.P2PPort)
			rpc = fmt.Sprintf("0.0.0.0:%d", opts.RPCPort)
			addresses[i] = fmt.Sprintf("/dns4/%s/tcp/%d/p2p/%s", opts.Hosts[i], opts.P2PPort, id)
		}
		configs[i] = Config{Genesis: "genesis.json", ValidatorKey: "validator.key", NetworkKey: "network.key", Listen: listen, RPCListen: rpc, BlockIntervalMS: 250, ProposalTimeoutMS: 2000, VoteTimeoutMS: 1000, TimeoutDeltaMS: 500}
	}
	if _, err := pos.NewState(genesis); err != nil {
		return err
	}
	data, err := json.MarshalIndent(genesis, "", "  ")
	if err != nil {
		return err
	}
	if err := WriteNewFile(filepath.Join(root, "genesis.json"), append(data, '\n')); err != nil {
		return err
	}
	for i, c := range configs {
		if err := WriteNewFile(filepath.Join(root, fmt.Sprintf("node%d", i), "genesis.json"), append(append([]byte(nil), data...), '\n')); err != nil {
			return err
		}
		for j, address := range addresses {
			distance := (j - i + opts.Count) % opts.Count
			if i != j && (distance <= 2 || distance >= opts.Count-2) {
				c.Bootstrap = append(c.Bootstrap, address)
			}
		}
		data, err := json.MarshalIndent(c, "", "  ")
		if err != nil {
			return err
		}
		if err := WriteNewFile(filepath.Join(root, fmt.Sprintf("node%d", i), "config.json"), append(data, '\n')); err != nil {
			return err
		}
	}
	return nil
}

func InitNode(directory, genesisPath, listen, rpc string, bootstrap []string) error {
	data, err := readLimited(genesisPath, pos.MaxGenesisBytes)
	if err != nil {
		return err
	}
	if _, err := pos.DecodeGenesis(data); err != nil {
		return err
	}
	root, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	if err := os.Mkdir(root, 0700); err != nil {
		return err
	}
	if _, err := GenerateWallet(filepath.Join(root, "wallet.key")); err != nil {
		return err
	}
	if _, err := GenerateValidator(filepath.Join(root, "validator.key")); err != nil {
		return err
	}
	if _, err := generateNetwork(filepath.Join(root, "network.key")); err != nil {
		return err
	}
	if err := WriteNewFile(filepath.Join(root, "genesis.json"), data); err != nil {
		return err
	}
	c := Config{Genesis: "genesis.json", ValidatorKey: "validator.key", NetworkKey: "network.key", Listen: listen, RPCListen: rpc, Bootstrap: bootstrap, BlockIntervalMS: 250, ProposalTimeoutMS: 2000, VoteTimeoutMS: 1000, TimeoutDeltaMS: 500}
	encoded, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return WriteNewFile(filepath.Join(root, "config.json"), append(encoded, '\n'))
}
