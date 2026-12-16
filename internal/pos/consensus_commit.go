package pos

import "errors"

// AdoptCommit imports complete historical evidence without casting a new vote.
// Unlike individual gossip, a verified quorum proof may be arbitrarily far ahead
// in rounds at the current height. Height and parent still advance sequentially.
func (e *ConsensusEngine) AdoptCommit(block Block, proposal Proposal, validRound *Certificate, certificate Certificate) (ConsensusOutput, error) {
	if err := e.ready(); err != nil {
		return ConsensusOutput{}, err
	}
	block = cloneBlock(block)
	validRound = cloneCertificate(validRound)
	certificate = *cloneCertificate(&certificate)
	execution, err := e.base.VerifyCommittedBlock(e.parent, block, proposal, validRound, certificate)
	if err != nil {
		return ConsensusOutput{}, err
	}
	id, _ := block.Header.ID()
	if e.step == StepCommit {
		decision, err := e.decision(*e.commitRound)
		if err != nil {
			return ConsensusOutput{}, err
		}
		old, _ := decision.Block.Header.ID()
		if old != id {
			return ConsensusOutput{}, ErrConflictingBlock
		}
		return ConsensusOutput{Commit: decision}, nil
	}
	if proposal.ProposerID == e.id {
		own, ok := e.ownProposals[proposal.Round]
		if !ok || !sameProposal(own, proposal) {
			e.halted = errors.New("import contains an unrecorded local proposal")
			return ConsensusOutput{}, e.halted
		}
	}
	for _, c := range []*Certificate{validRound, &certificate} {
		if c == nil {
			continue
		}
		for _, entry := range c.Entries {
			if entry.ValidatorID == e.id {
				own, ok := e.ownVotes[ownVoteSlot{c.Round, c.Step}]
				if !ok || own.Target != BlockTarget || own.BlockID != c.BlockID {
					e.halted = errors.New("import contains an unrecorded local vote")
					return ConsensusOutput{}, e.halted
				}
			}
		}
	}
	r := e.messages(proposal.Round)
	envelope := &ProposalEnvelope{Proposal: proposal, ValidRound: validRound}
	out := ConsensusOutput{}
	if r.proposal == nil {
		r.proposal = envelope
	} else if !sameProposal(r.proposal.Proposal, proposal) {
		a, _ := r.proposal.Proposal.MarshalBinary()
		b, _ := proposal.MarshalBinary()
		e.recordEvidence("proposal", a, b, &out)
		known := false
		for _, alternative := range r.alternatives {
			if sameProposal(alternative.Proposal, proposal) {
				known = true
				break
			}
		}
		if !known {
			if len(r.alternatives) < 2 {
				r.alternatives = append(r.alternatives, envelope)
			} else {
				r.alternatives[0] = envelope
			}
		}
	}
	for _, entry := range certificate.Entries {
		vote := Vote{NetworkID: certificate.NetworkID, Height: certificate.Height, Round: certificate.Round, Step: Precommit, Target: BlockTarget, BlockID: id, ValidatorID: entry.ValidatorID, Signature: entry.Signature}
		if old, ok := r.votes[voteSlot{Precommit, entry.ValidatorID}]; ok && !sameVote(old, vote) {
			a, _ := old.MarshalBinary()
			b, _ := vote.MarshalBinary()
			e.recordEvidence("vote", a, b, &out)
		}
	}
	r.certificates[Precommit] = certificate
	if proposal.Round > e.round {
		e.round = proposal.Round
	}
	e.cacheBlock(block)
	e.step = StepCommit
	round := proposal.Round
	e.commitRound = &round
	out.Commit = &CommitDecision{Block: cloneBlock(block), Proposal: proposal, ValidRound: cloneCertificate(validRound), Certificate: *cloneCertificate(&certificate), Execution: execution}
	return e.finish(out)
}
