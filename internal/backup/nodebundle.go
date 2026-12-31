package backup

import (
	"time"

	"github.com/NeciMNK/orbita/internal/nodecontrol"
)

// NodeBundle is the NodeRestoreBundle schema of api/openapi.yaml: everything needed to put a
// new server in the place of a lost node. RejoinCommand contains a join token and is thus a
// credential; the rest is public within the panel. Private keys are never part of it: the new
// server generates its own.
type NodeBundle struct {
	GeneratedAt time.Time `json:"generated_at"`
	nodecontrol.NodeDescription
	// RejoinCommand is run as root on the new server. The node keeps its ID, so hosts,
	// cascades and home networks that refer to it keep working.
	RejoinCommand string    `json:"rejoin_command"`
	ExpiresAt     time.Time `json:"expires_at"` // of the command, which also works only once
}

// BuildNodeBundle describes a node and creates a join token for it. command turns the token
// into the command for the new server. The certificate of the lost server stays valid until
// the new one has joined, so an unused bundle does no harm to a node that is still alive.
func BuildNodeBundle(hub *nodecontrol.Hub, nodeID string, command func(token string) string) (NodeBundle, error) {
	description, err := hub.Describe(nodeID)
	if err != nil {
		return NodeBundle{}, err
	}
	token, err := hub.CreateJoinToken(nodeID, nodecontrol.NodeSpec{}, 0)
	if err != nil {
		return NodeBundle{}, err
	}
	return NodeBundle{
		GeneratedAt: time.Now().UTC(), NodeDescription: description,
		RejoinCommand: command(token.Token), ExpiresAt: token.ExpiresAt,
	}, nil
}
