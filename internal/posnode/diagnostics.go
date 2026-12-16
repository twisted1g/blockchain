package posnode

import (
	"fmt"

	"github.com/twisted1g/blockchain/internal/nodeapi"
)

func (n *Node) diagnostics() (nodeapi.NodeDiagnostics, error) {
	view, err := n.core.Inspect()
	if err != nil {
		return nodeapi.NodeDiagnostics{}, err
	}
	peers := n.transport.peers()
	active := make([]string, 0, len(peers))
	for _, id := range peers {
		active = append(active, id.String())
	}
	result := nodeapi.NodeDiagnostics{
		NetworkID: fmt.Sprintf("%x", view.State.NetworkID()), PeerID: n.transport.host.ID().String(), ActivePeers: active,
		Height: view.State.Height(), AppHash: fmt.Sprintf("%x", view.State.Hash()), TipID: fmt.Sprintf("%x", view.TipID),
		CatchingUp: n.catchingUp.Load(), ConsensusHeight: view.Height, Round: view.Round, Step: uint8(view.Step),
		VotingPower: view.VotingPower, TotalPower: view.TotalPower, Quorum: view.Quorum, Proposer: fmt.Sprintf("%x", view.Proposer),
		PrevotePower: view.PrevotePower, PrecommitPower: view.PrecommitPower,
	}
	if view.ValidatorID != nil {
		result.ValidatorID = fmt.Sprintf("%x", *view.ValidatorID)
	}
	if view.Proposal != nil {
		result.Proposal = fmt.Sprintf("%x", *view.Proposal)
	}
	return result, nil
}
