package pos

import (
	"bytes"
	"errors"
	"slices"
)

func (e *ConsensusEngine) snapshot() (ConsensusSnapshot, error) {
	s := ConsensusSnapshot{Version: 1, NetworkID: e.base.networkID, ValidatorID: e.id, Height: e.height.Height(), ParentID: e.parent, BaseAppHash: e.base.Hash(),
		Round: e.round, Step: e.step, LockedBlock: e.lockedBlock, LockedRound: e.lockedRound, ValidBlock: e.validBlock, ValidRound: e.validRound, CommitRound: e.commitRound}
	if e.validCertificate != nil {
		data, err := e.validCertificate.MarshalBinary()
		if err != nil {
			return s, err
		}
		s.ValidCertificate = data
	}
	ids := make([]Hash, 0, len(e.blocks))
	for id := range e.blocks {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b Hash) int { return bytes.Compare(a[:], b[:]) })
	for _, id := range ids {
		data, err := e.blocks[id].MarshalBinary()
		if err != nil {
			return s, err
		}
		s.Blocks = append(s.Blocks, data)
	}
	for _, round := range e.sortedRounds() {
		r := e.rounds[round]
		var proposals []*ProposalEnvelope
		if r.proposal != nil {
			proposals = append(proposals, r.proposal)
			proposals = append(proposals, r.alternatives...)
		}
		for _, p := range proposals {
			data, err := p.Proposal.MarshalBinary()
			if err != nil {
				return s, err
			}
			saved := SavedProposal{Proposal: data}
			if p.ValidRound != nil {
				data, err := p.ValidRound.MarshalBinary()
				if err != nil {
					return s, err
				}
				saved.ValidRound = data
			}
			s.Proposals = append(s.Proposals, saved)
		}
		votes := make([]Vote, 0, len(r.votes))
		for _, vote := range r.votes {
			votes = append(votes, vote)
		}
		slices.SortFunc(votes, func(a, b Vote) int {
			if a.Step != b.Step {
				return int(a.Step) - int(b.Step)
			}
			return bytes.Compare(a.ValidatorID[:], b.ValidatorID[:])
		})
		for _, vote := range votes {
			data, err := vote.MarshalBinary()
			if err != nil {
				return s, err
			}
			s.Votes = append(s.Votes, data)
		}
		for _, step := range []uint8{Prevote, Precommit} {
			if c, ok := r.certificates[step]; ok {
				data, err := c.MarshalBinary()
				if err != nil {
					return s, err
				}
				s.Certificates = append(s.Certificates, data)
			}
		}
		if p, ok := e.ownProposals[round]; ok {
			data, err := p.MarshalBinary()
			if err != nil {
				return s, err
			}
			s.OwnProposals = append(s.OwnProposals, data)
		}
		for _, step := range []uint8{Prevote, Precommit} {
			if vote, ok := e.ownVotes[ownVoteSlot{round, step}]; ok {
				data, err := vote.MarshalBinary()
				if err != nil {
					return s, err
				}
				s.OwnVotes = append(s.OwnVotes, data)
			}
		}
	}
	for _, item := range e.evidence {
		s.Evidence = append(s.Evidence, Equivocation{Kind: item.Kind, First: slices.Clone(item.First), Second: slices.Clone(item.Second)})
	}
	return s, nil
}

func (e *ConsensusEngine) persist() error {
	s, err := e.snapshot()
	if err != nil {
		return err
	}
	return e.journal.Save(s)
}

func decodeSavedProposal(saved SavedProposal) (ProposalEnvelope, error) {
	p, err := ParseProposal(saved.Proposal)
	if err != nil {
		return ProposalEnvelope{}, err
	}
	envelope := ProposalEnvelope{Proposal: p}
	if len(saved.ValidRound) > 0 {
		c, err := ParseCertificate(saved.ValidRound)
		if err != nil {
			return envelope, err
		}
		envelope.ValidRound = &c
	}
	return envelope, nil
}

func (e *ConsensusEngine) restore(s ConsensusSnapshot) error {
	if s.Version != 1 || s.NetworkID != e.base.networkID || s.ValidatorID != e.id || s.Height != e.height.Height() || s.ParentID != e.parent || s.BaseAppHash != e.base.Hash() {
		return errors.New("journal does not match local key, network or application state")
	}
	if s.Step < StepPropose || s.Step > StepCommit || s.LockedRound < -1 || s.ValidRound < -1 || s.LockedRound > s.ValidRound || s.ValidRound > int64(s.Round) {
		return errors.New("invalid saved consensus phase")
	}
	e.round = s.Round
	e.step = s.Step
	if len(s.Blocks) > MaxCachedBlocks {
		return errors.New("too many saved candidate blocks")
	}
	for _, data := range s.Blocks {
		block, err := ParseBlock(data)
		if err != nil {
			return err
		}
		if !e.allowedRound(block.Header.OriginRound) {
			return errors.New("saved block outside round window")
		}
		if _, err := e.height.verifyBlock(e.parent, block); err != nil {
			return err
		}
		id, _ := block.Header.ID()
		if _, ok := e.blocks[id]; ok {
			return errors.New("duplicate saved block")
		}
		e.blocks[id] = block
	}
	for _, saved := range s.Proposals {
		p, err := decodeSavedProposal(saved)
		if err != nil {
			return err
		}
		if err := e.verifyEnvelope(p); err != nil {
			return err
		}
		r := e.messages(p.Proposal.Round)
		if r.proposal == nil {
			copy := p
			r.proposal = &copy
		} else {
			if len(r.alternatives) >= 2 || sameProposal(r.proposal.Proposal, p.Proposal) {
				return errors.New("duplicate or excessive saved proposals")
			}
			for _, alternative := range r.alternatives {
				if sameProposal(alternative.Proposal, p.Proposal) {
					return errors.New("duplicate saved alternative proposal")
				}
			}
			copy := p
			r.alternatives = append(r.alternatives, &copy)
		}
	}
	for _, data := range s.Votes {
		vote, err := ParseVote(data)
		if err != nil {
			return err
		}
		if vote.Height != e.height.Height() || !e.allowedRound(vote.Round) {
			return errors.New("saved vote outside height or round window")
		}
		if err := vote.Verify(e.base.networkID, e.height.set); err != nil {
			return err
		}
		r := e.messages(vote.Round)
		slot := voteSlot{vote.Step, vote.ValidatorID}
		if _, ok := r.votes[slot]; ok {
			return errors.New("duplicate saved vote slot")
		}
		r.votes[slot] = vote
	}
	for _, data := range s.OwnVotes {
		vote, err := ParseVote(data)
		if err != nil {
			return err
		}
		if vote.ValidatorID != e.id || vote.Round > e.round {
			return errors.New("saved local vote has wrong signer or round")
		}
		if err := vote.Verify(e.base.networkID, e.height.set); err != nil {
			return err
		}
		slot := ownVoteSlot{vote.Round, vote.Step}
		if _, ok := e.ownVotes[slot]; ok {
			return errors.New("duplicate local vote slot")
		}
		canonical, ok := e.messages(vote.Round).votes[voteSlot{vote.Step, e.id}]
		if !ok || canonical != vote {
			return errors.New("local vote missing from saved tally")
		}
		e.ownVotes[slot] = vote
	}
	for _, data := range s.Certificates {
		c, err := ParseCertificate(data)
		if err != nil {
			return err
		}
		if c.Height != e.height.Height() || !e.allowedRound(c.Round) {
			return errors.New("saved certificate outside height or round window")
		}
		if err := c.Verify(e.base.networkID, e.height.set); err != nil {
			return err
		}
		r := e.messages(c.Round)
		if _, ok := r.certificates[c.Step]; ok {
			return errors.New("duplicate saved certificate slot")
		}
		for _, entry := range c.Entries {
			if entry.ValidatorID == e.id {
				own, ok := e.ownVotes[ownVoteSlot{c.Round, c.Step}]
				if !ok || own.Target != BlockTarget || own.BlockID != c.BlockID {
					return errors.New("saved certificate lacks local signature history")
				}
			}
		}
		r.certificates[c.Step] = c
	}
	for _, data := range s.OwnProposals {
		p, err := ParseProposal(data)
		if err != nil {
			return err
		}
		if p.ProposerID != e.id || p.Round > e.round {
			return errors.New("saved local proposal has wrong signer or round")
		}
		if err := p.Verify(e.base.networkID, e.height.set); err != nil {
			return err
		}
		if _, ok := e.ownProposals[p.Round]; ok {
			return errors.New("duplicate local proposal")
		}
		r := e.rounds[p.Round]
		if r == nil || r.proposal == nil || r.proposal.Proposal != p {
			return errors.New("local proposal missing from saved messages")
		}
		e.ownProposals[p.Round] = p
	}
	for round, r := range e.rounds {
		for _, v := range r.votes {
			if v.ValidatorID == e.id {
				if own, ok := e.ownVotes[ownVoteSlot{round, v.Step}]; !ok || own != v {
					return errors.New("saved local vote omitted from signing history")
				}
			}
		}
		if r.proposal != nil && r.proposal.Proposal.ProposerID == e.id {
			if own, ok := e.ownProposals[round]; !ok || own != r.proposal.Proposal {
				return errors.New("saved local proposal omitted from signing history")
			}
		}
	}
	if s.ValidRound == -1 {
		if s.ValidBlock != (Hash{}) || len(s.ValidCertificate) != 0 {
			return errors.New("unexpected empty valid value data")
		}
	} else {
		c, err := ParseCertificate(s.ValidCertificate)
		if err != nil {
			return err
		}
		if c.Height != e.height.Height() || int64(c.Round) != s.ValidRound || c.Step != Prevote || c.BlockID != s.ValidBlock {
			return errors.New("saved valid certificate mismatch")
		}
		if err := c.Verify(e.base.networkID, e.height.set); err != nil {
			return err
		}
		if _, ok := e.blocks[s.ValidBlock]; !ok {
			return errors.New("saved valid block missing")
		}
		e.validCertificate = &c
	}
	if s.LockedRound == -1 {
		if s.LockedBlock != (Hash{}) {
			return errors.New("unexpected empty lock data")
		}
	} else {
		if _, ok := e.blocks[s.LockedBlock]; !ok {
			return errors.New("saved locked block missing")
		}
		if _, err := e.certificate(uint32(s.LockedRound), Prevote, s.LockedBlock); err != nil {
			return err
		}
		if e.active {
			vote, ok := e.ownVotes[ownVoteSlot{uint32(s.LockedRound), Precommit}]
			if !ok || vote.Target != BlockTarget || vote.BlockID != s.LockedBlock {
				return errors.New("saved lock lacks local precommit")
			}
		}
	}
	e.lockedBlock = s.LockedBlock
	e.lockedRound = s.LockedRound
	e.validBlock = s.ValidBlock
	e.validRound = s.ValidRound
	if e.active && e.step != StepCommit {
		_, prevote := e.ownVotes[ownVoteSlot{e.round, Prevote}]
		_, precommit := e.ownVotes[ownVoteSlot{e.round, Precommit}]
		if (e.step >= StepPrevote) != prevote || (e.step >= StepPrecommit) != precommit {
			return errors.New("saved phase disagrees with local signatures")
		}
	}
	for _, evidence := range s.Evidence {
		if err := e.verifyEvidence(evidence); err != nil {
			return err
		}
		ignored := ConsensusOutput{}
		if !e.recordEvidence(evidence.Kind, evidence.First, evidence.Second, &ignored) {
			return errors.New("duplicate saved equivocation")
		}
	}
	if e.step == StepCommit {
		if s.CommitRound == nil {
			return errors.New("missing saved commit round")
		}
		copy := *s.CommitRound
		e.commitRound = &copy
		if _, err := e.decision(copy); err != nil {
			return err
		}
	} else if s.CommitRound != nil {
		return errors.New("unexpected saved commit round")
	}
	return nil
}

func (e *ConsensusEngine) verifyEvidence(item Equivocation) error {
	switch item.Kind {
	case "vote":
		a, err := ParseVote(item.First)
		if err != nil {
			return err
		}
		b, err := ParseVote(item.Second)
		if err != nil {
			return err
		}
		if a.Height != e.height.Height() || a.Height != b.Height || a.Round != b.Round || a.Step != b.Step || a.ValidatorID != b.ValidatorID || sameVote(a, b) {
			return errors.New("invalid vote equivocation")
		}
		if err := a.Verify(e.base.networkID, e.height.set); err != nil {
			return err
		}
		return b.Verify(e.base.networkID, e.height.set)
	case "proposal":
		a, err := ParseProposal(item.First)
		if err != nil {
			return err
		}
		b, err := ParseProposal(item.Second)
		if err != nil {
			return err
		}
		if a.Height != e.height.Height() || a.Height != b.Height || a.Round != b.Round || a.ProposerID != b.ProposerID || sameProposal(a, b) {
			return errors.New("invalid proposal equivocation")
		}
		if err := a.Verify(e.base.networkID, e.height.set); err != nil {
			return err
		}
		return b.Verify(e.base.networkID, e.height.set)
	default:
		return errors.New("unknown equivocation type")
	}
}

func (e *ConsensusEngine) acceptPreviousCommit(s ConsensusSnapshot) error {
	if s.Version != 1 || s.NetworkID != e.base.networkID || s.ValidatorID != e.id || s.Height != e.base.Height() || s.Step != StepCommit || s.CommitRound == nil {
		return errors.New("journal does not match committed application height")
	}
	set, err := e.base.activeSet()
	if err != nil {
		return err
	}
	for _, data := range s.Blocks {
		block, err := ParseBlock(data)
		if err != nil {
			return err
		}
		id, _ := block.Header.ID()
		if id != e.parent {
			continue
		}
		if block.Header.AppHash != e.base.Hash() {
			return errors.New("journal commit does not match application hash")
		}
		if err := block.Verify(e.base.networkID, s.Height, s.ParentID, set); err != nil {
			return err
		}
		for _, saved := range s.Proposals {
			p, err := decodeSavedProposal(saved)
			if err != nil {
				return err
			}
			if p.Proposal.Round != *s.CommitRound || p.Proposal.BlockID != id {
				continue
			}
			if err := p.Proposal.VerifyBlock(e.base.networkID, set, block, p.ValidRound); err != nil {
				return err
			}
			var votes []Vote
			for _, data := range s.Certificates {
				c, err := ParseCertificate(data)
				if err != nil {
					return err
				}
				if c.Height == s.Height && c.Round == *s.CommitRound && c.Step == Precommit && c.BlockID == id {
					return c.Verify(e.base.networkID, set)
				}
			}
			for _, data := range s.Votes {
				v, err := ParseVote(data)
				if err != nil {
					return err
				}
				if v.Height == s.Height && v.Round == *s.CommitRound && v.Step == Precommit && v.Target == BlockTarget && v.BlockID == id {
					votes = append(votes, v)
				}
			}
			if _, err := BuildCertificate(e.base.networkID, set, votes); err != nil {
				return err
			}
			return nil
		}
	}
	return errors.New("journal has no matching previous commit evidence")
}
