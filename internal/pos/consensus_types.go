package pos

import (
	"errors"
	"math"
	"time"
)

type ConsensusStep uint8

const (
	StepPropose ConsensusStep = 1 + iota
	StepPrevote
	StepPrecommit
	StepCommit
	MaxFutureRounds = 64
	MaxCachedBlocks = 32
)

type ConsensusTimeout struct {
	Height int64
	Round  uint32
	Step   ConsensusStep
	After  time.Duration
}

type ConsensusTimeouts struct {
	Propose   time.Duration
	Prevote   time.Duration
	Precommit time.Duration
	Delta     time.Duration
}

func DefaultConsensusTimeouts() ConsensusTimeouts {
	return ConsensusTimeouts{Propose: time.Second, Prevote: time.Second, Precommit: time.Second, Delta: 500 * time.Millisecond}
}

func (c ConsensusTimeouts) validate() error {
	if c.Propose <= 0 || c.Prevote <= 0 || c.Precommit <= 0 || c.Delta <= 0 {
		return errors.New("consensus timeouts must be positive")
	}
	return nil
}

func (c ConsensusTimeouts) duration(step ConsensusStep, round uint32) time.Duration {
	base := c.Propose
	if step == StepPrevote {
		base = c.Prevote
	}
	if step == StepPrecommit {
		base = c.Precommit
	}
	if uint64(round) > uint64((math.MaxInt64-base)/c.Delta) {
		return time.Duration(math.MaxInt64)
	}
	return base + time.Duration(round)*c.Delta
}

type ProposalEnvelope struct {
	Proposal   Proposal
	ValidRound *Certificate
	Block      *Block
}

type ConsensusRequest struct {
	BlockID  Hash
	Round    uint32
	Proposal bool // request the signed proposal for this round as well as the block
}

type Equivocation struct {
	Kind   string
	First  []byte
	Second []byte
}

type CommitDecision struct {
	Block       Block
	Proposal    Proposal
	ValidRound  *Certificate
	Certificate Certificate
	Execution   Execution
}

// ConsensusOutput contains effects authorized by an already durable snapshot.
// The runner owns timers, networking and the atomic application/block commit.
type ConsensusOutput struct {
	NeedProposal bool
	Proposals    []ProposalEnvelope
	Votes        []Vote
	Timers       []ConsensusTimeout
	Requests     []ConsensusRequest
	Evidence     []Equivocation
	Certificates []Certificate
	Commit       *CommitDecision
}

// ConsensusJournal must provide exclusive ownership and durable atomic Save.
// Save must preserve all previously recorded local signatures at this height.
type ConsensusJournal interface {
	Load() (*ConsensusSnapshot, error)
	Save(ConsensusSnapshot) error
}

type SavedProposal struct {
	Proposal   []byte `json:"proposal"`
	ValidRound []byte `json:"valid_round,omitempty"`
}

// Wire bytes keep journal encodings independent of Go's representation of keys.
type ConsensusSnapshot struct {
	Version          uint8           `json:"version"`
	NetworkID        Hash            `json:"network_id"`
	ValidatorID      ValidatorID     `json:"validator_id"`
	Height           int64           `json:"height"`
	ParentID         Hash            `json:"parent_id"`
	BaseAppHash      Hash            `json:"base_app_hash"`
	Round            uint32          `json:"round"`
	Step             ConsensusStep   `json:"step"`
	LockedBlock      Hash            `json:"locked_block"`
	LockedRound      int64           `json:"locked_round"`
	ValidBlock       Hash            `json:"valid_block"`
	ValidRound       int64           `json:"valid_round"`
	ValidCertificate []byte          `json:"valid_certificate,omitempty"`
	Blocks           [][]byte        `json:"blocks"`
	Proposals        []SavedProposal `json:"proposals"`
	Votes            [][]byte        `json:"votes"`
	Certificates     [][]byte        `json:"certificates"`
	OwnProposals     [][]byte        `json:"own_proposals"`
	OwnVotes         [][]byte        `json:"own_votes"`
	Evidence         []Equivocation  `json:"evidence"`
	CommitRound      *uint32         `json:"commit_round,omitempty"`
}
