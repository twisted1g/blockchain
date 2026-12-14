package pos

import (
	"bytes"
	"errors"
	"slices"
)

func (e *ConsensusEngine) sortedRounds() []uint32 {
	rounds := make([]uint32, 0, len(e.rounds))
	for r := range e.rounds {
		rounds = append(rounds, r)
	}
	slices.Sort(rounds)
	return rounds
}

func (e *ConsensusEngine) blockWeight(round uint32, step uint8, id Hash) int64 {
	var weight int64
	if r := e.rounds[round]; r != nil {
		if c, ok := r.certificates[step]; ok && c.BlockID == id {
			for _, entry := range c.Entries {
				v, _ := e.height.set.Lookup(entry.ValidatorID)
				weight += v.Stake
			}
			return weight
		}
		for _, vote := range r.votes {
			if vote.Step == step && vote.Target == BlockTarget && vote.BlockID == id {
				v, _ := e.height.set.Lookup(vote.ValidatorID)
				weight += v.Stake
			}
		}
	}
	return weight
}

func (e *ConsensusEngine) stepWeight(round uint32, step uint8, target *uint8) int64 {
	var weight int64
	seen := make(map[ValidatorID]bool)
	if r := e.rounds[round]; r != nil {
		for _, vote := range r.votes {
			if vote.Step == step && (target == nil || vote.Target == *target) {
				seen[vote.ValidatorID] = true
			}
		}
		if c, ok := r.certificates[step]; ok && (target == nil || *target == BlockTarget) {
			for _, entry := range c.Entries {
				seen[entry.ValidatorID] = true
			}
		}
	}
	for id := range seen {
		v, _ := e.height.set.Lookup(id)
		weight += v.Stake
	}
	return weight
}

func (e *ConsensusEngine) blockQuorums(round uint32, step uint8) []Hash {
	targets := make(map[Hash]map[ValidatorID]bool)
	add := func(id Hash, validator ValidatorID) {
		if targets[id] == nil {
			targets[id] = make(map[ValidatorID]bool)
		}
		targets[id][validator] = true
	}
	if r := e.rounds[round]; r != nil {
		if c, ok := r.certificates[step]; ok {
			for _, entry := range c.Entries {
				add(c.BlockID, entry.ValidatorID)
			}
		}
		for _, vote := range r.votes {
			if vote.Step == step && vote.Target == BlockTarget {
				add(vote.BlockID, vote.ValidatorID)
			}
		}
	}
	var ids []Hash
	for id, validators := range targets {
		var weight int64
		for validator := range validators {
			v, _ := e.height.set.Lookup(validator)
			weight += v.Stake
		}
		if weight >= e.height.set.Quorum() {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b Hash) int { return bytes.Compare(a[:], b[:]) })
	return ids
}

func (e *ConsensusEngine) certificate(round uint32, step uint8, id Hash) (Certificate, error) {
	if c, ok := e.messages(round).certificates[step]; ok && c.BlockID == id {
		return *cloneCertificate(&c), nil
	}
	var votes []Vote
	for _, vote := range e.messages(round).votes {
		if vote.Step == step && vote.Target == BlockTarget && vote.BlockID == id {
			votes = append(votes, vote)
		}
	}
	return BuildCertificate(e.base.networkID, e.height.set, votes)
}

func (e *ConsensusEngine) request(id Hash, round uint32, proposal bool, out *ConsensusOutput) {
	req := ConsensusRequest{BlockID: id, Round: round, Proposal: proposal}
	if !e.requested[req] {
		e.requested[req] = true
		out.Requests = append(out.Requests, req)
	}
}

func (e *ConsensusEngine) matchingProposal(round uint32, id Hash) *ProposalEnvelope {
	r := e.rounds[round]
	if r == nil || r.proposal == nil {
		return nil
	}
	block, ok := e.blocks[id]
	if !ok {
		return nil
	}
	values := append([]*ProposalEnvelope{r.proposal}, r.alternatives...)
	for _, p := range values {
		if p.Proposal.BlockID == id && p.Proposal.VerifyBlock(e.base.networkID, e.height.set, block, p.ValidRound) == nil {
			return p
		}
	}
	return nil
}

func (e *ConsensusEngine) decision(round uint32) (*CommitDecision, error) {
	for _, id := range e.blockQuorums(round, Precommit) {
		block, ok := e.blocks[id]
		if !ok {
			continue
		}
		p := e.matchingProposal(round, id)
		if p == nil {
			continue
		}
		cert, err := e.certificate(round, Precommit, id)
		if err != nil {
			return nil, err
		}
		execution, err := e.base.VerifyCommittedBlock(e.parent, block, p.Proposal, p.ValidRound, cert)
		if err != nil {
			return nil, err
		}
		return &CommitDecision{Block: cloneBlock(block), Proposal: p.Proposal, ValidRound: cloneCertificate(p.ValidRound), Certificate: cert, Execution: execution}, nil
	}
	return nil, errors.New("saved commit lacks a verified block, proposal or quorum")
}

func (e *ConsensusEngine) tryCommit(out *ConsensusOutput) (bool, error) {
	for _, round := range e.sortedRounds() {
		for _, id := range e.blockQuorums(round, Precommit) {
			_, blockOK := e.blocks[id]
			if !blockOK {
				e.request(id, round, false, out)
			}
			if e.matchingProposal(round, id) == nil {
				e.request(id, round, true, out)
				continue
			}
			decision, err := e.decision(round)
			if err != nil {
				return false, err
			}
			if _, ok := e.messages(round).certificates[Precommit]; !ok {
				copy := *cloneCertificate(&decision.Certificate)
				e.messages(round).certificates[Precommit] = copy
				out.Certificates = append(out.Certificates, *cloneCertificate(&copy))
			}
			e.step = StepCommit
			copy := round
			e.commitRound = &copy
			out.Commit = decision
			return true, nil
		}
	}
	return false, nil
}

func (e *ConsensusEngine) enterRound(round uint32, out *ConsensusOutput) {
	e.round = round
	e.step = StepPropose
	r := e.messages(round)
	r.prevoteTimer = false
	r.precommitTimer = false
	e.timer(out, StepPropose)
}

func (e *ConsensusEngine) jumpRound(out *ConsensusOutput) bool {
	for _, round := range slices.Backward(e.sortedRounds()) {
		if round <= e.round {
			break
		}
		r := e.rounds[round]
		seen := make(map[ValidatorID]bool)
		if r.proposal != nil {
			seen[r.proposal.Proposal.ProposerID] = true
		}
		for _, vote := range r.votes {
			seen[vote.ValidatorID] = true
		}
		for _, c := range r.certificates {
			for _, entry := range c.Entries {
				seen[entry.ValidatorID] = true
			}
		}
		var weight int64
		for id := range seen {
			v, _ := e.height.set.Lookup(id)
			weight += v.Stake
		}
		if weight >= e.height.set.RoundThreshold() {
			e.enterRound(round, out)
			return true
		}
	}
	return false
}

func (e *ConsensusEngine) sendVote(step, target uint8, id Hash, out *ConsensusOutput) error {
	if step == Prevote {
		e.step = StepPrevote
	} else {
		e.step = StepPrecommit
	}
	if !e.active {
		return nil
	}
	slot := ownVoteSlot{e.round, step}
	vote := Vote{NetworkID: e.base.networkID, Height: e.height.Height(), Round: e.round, Step: step, Target: target, BlockID: id}
	if saved, ok := e.ownVotes[slot]; ok {
		vote.ValidatorID = e.id
		if !sameVote(saved, vote) {
			e.halted = errors.New("refusing a conflicting local signature")
			return e.halted
		}
		vote = saved
	} else {
		if err := vote.Sign(e.key); err != nil {
			e.halted = err
			return err
		}
		e.ownVotes[slot] = vote
	}
	e.messages(e.round).votes[voteSlot{step, e.id}] = vote
	out.Votes = append(out.Votes, vote)
	return nil
}

func (e *ConsensusEngine) progress(out *ConsensusOutput) error {
	for {
		if committed, err := e.tryCommit(out); err != nil {
			return err
		} else if committed {
			return nil
		}
		if e.jumpRound(out) {
			continue
		}
		changed := false
		r := e.messages(e.round)
		if e.step == StepPropose && r.proposal != nil {
			p := r.proposal.Proposal
			if _, ok := e.blocks[p.BlockID]; !ok {
				e.request(p.BlockID, e.round, false, out)
			} else if selected := e.matchingProposal(e.round, p.BlockID); selected != nil {
				p = selected.Proposal
				target, id := uint8(NilTarget), Hash{}
				if e.lockedRound == -1 || e.lockedBlock == p.BlockID || p.ValidRound >= e.lockedRound {
					target = BlockTarget
					id = p.BlockID
				}
				if err := e.sendVote(Prevote, target, id, out); err != nil {
					return err
				}
				changed = true
			}
		}
		for _, id := range e.blockQuorums(e.round, Prevote) {
			if _, ok := r.certificates[Prevote]; !ok {
				cert, err := e.certificate(e.round, Prevote, id)
				if err != nil {
					return err
				}
				r.certificates[Prevote] = cert
				out.Certificates = append(out.Certificates, *cloneCertificate(&cert))
			}
			if _, ok := e.blocks[id]; !ok {
				e.request(id, e.round, false, out)
				continue
			}
			if e.validRound < int64(e.round) {
				cert, err := e.certificate(e.round, Prevote, id)
				if err != nil {
					return err
				}
				e.validBlock = id
				e.validRound = int64(e.round)
				e.validCertificate = &cert
				changed = true
			}
			if e.step == StepPrevote {
				e.lockedBlock = id
				e.lockedRound = int64(e.round)
				if err := e.sendVote(Precommit, BlockTarget, id, out); err != nil {
					return err
				}
				changed = true
			}
		}
		nilTarget := uint8(NilTarget)
		if e.step == StepPrevote && e.stepWeight(e.round, Prevote, &nilTarget) >= e.height.set.Quorum() {
			if err := e.sendVote(Precommit, NilTarget, Hash{}, out); err != nil {
				return err
			}
			changed = true
		}
		if e.step == StepPrevote && !r.prevoteTimer && e.stepWeight(e.round, Prevote, nil) >= e.height.set.Quorum() {
			r.prevoteTimer = true
			e.timer(out, StepPrevote)
		}
		if !r.precommitTimer && e.stepWeight(e.round, Precommit, nil) >= e.height.set.Quorum() {
			r.precommitTimer = true
			e.timer(out, StepPrecommit)
		}
		if !changed {
			return nil
		}
	}
}
