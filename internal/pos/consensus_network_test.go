package pos

import "testing"

func TestConsensusQuorumProofCatchesUpDistantRound(t *testing.T) {
	f := fixture(t, 1000, 1000, 1000, 1000)
	e, j, _ := newTestEngine(t, f.state, nil)
	start(t, e)
	h, err := f.state.PrepareHeight()
	if err != nil {
		t.Fatal(err)
	}
	var votes []Vote
	for _, key := range f.validators[:3] {
		votes = append(votes, externalVote(t, f.state, key, 1000, Prevote, BlockTarget, Hash{1}))
	}
	proof, err := BuildCertificate(f.state.NetworkID(), h.set, votes)
	if err != nil {
		t.Fatal(err)
	}
	bad := *cloneCertificate(&proof)
	bad.Entries[0].Signature[0] ^= 1
	if _, err := e.ReceiveCertificate(bad); err == nil || e.Round() != 0 {
		t.Fatal("invalid proof moved the local round")
	}
	out, err := e.ReceiveCertificate(proof)
	requireOutput(t, out, err)
	if e.Round() != 1000 || len(out.Requests) == 0 {
		t.Fatal("verified quorum did not permit fetching a distant-round block")
	}
	restored, err := NewConsensusEngine(f.state, Hash{}, nil, j, ConsensusTimeouts{})
	if err != nil {
		t.Fatal(err)
	}
	out = start(t, restored)
	if restored.Round() != 1000 || len(out.Requests) == 0 {
		t.Fatal("restart lost the proven round or data request")
	}
}
