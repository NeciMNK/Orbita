package api

// This file implements the parts of tgbot.Backend for the menu: the choice of the server for AI
// services and the state of the nodes.
//
// The choice is an ordinary fixed exit for AI domains, the same resource that admins see and change
// with /fixed-exits. Both sides therefore always show the same state.

import (
	"context"
	"fmt"
	"slices"

	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/routing"
	"github.com/NeciMNK/orbita/internal/tgbot"
)

// WithRouting gives the bot access to the nodes. Without it, the bot offers no servers. It must be
// called before the backend is used, and returns the backend.
func (b *TelegramBackend) WithRouting(r *RoutingService) *TelegramBackend {
	b.routing = r
	return b
}

// hubNodes returns all nodes. It must be called without the store lock: the hub calls the store
// with its own lock held, so the opposite order could deadlock.
func (b *TelegramBackend) hubNodes() []nodecontrol.Node {
	if b.routing == nil {
		return nil
	}
	return b.routing.hub.Nodes()
}

// userPin returns the index of the personal fixed exit of a user, or -1. It requires s.mu to be
// held.
func (s *MemoryStore) userPin(userID string) int {
	return slices.IndexFunc(s.fixedExits, func(f routing.FixedExit) bool { return f.UserID == userID })
}

// aiExitAllowed reports whether a user may choose a node. It requires the store lock to be held.
func (b *TelegramBackend) aiExitAllowed(u *User, n nodecontrol.Node, nodes []routing.Node) bool {
	usable := (routing.FixedExit{UserID: u.ID, ExitNodeID: n.ID, AIOnly: true}).Validate(nodes) == nil
	return usable && n.Role != nodecontrol.RoleWLRelay && n.AccessPolicy.Allows(u.ID, b.store.squadIDs(u.ID))
}

// AIExits implements tgbot.Backend. Nodes that are down are only listed if the user has chosen
// them.
func (b *TelegramBackend) AIExits(_ context.Context, telegramID int64) ([]tgbot.AIExit, error) {
	nodes := b.hubNodes()
	known := routingNodes(nodes)
	b.store.mu.RLock()
	defer b.store.mu.RUnlock()
	u, err := b.sender(telegramID)
	if err != nil {
		return nil, err
	}
	chosen := ""
	if i := b.store.userPin(u.ID); i >= 0 && b.store.fixedExits[i].AIOnly {
		chosen = b.store.fixedExits[i].ExitNodeID
	}
	out := []tgbot.AIExit{}
	for _, n := range nodes {
		online := n.Status == nodecontrol.StatusOnline
		if n.ID == chosen || online && b.aiExitAllowed(u, n, known) {
			out = append(out, tgbot.AIExit{
				Ref: pinRef(n.ID), Name: n.Name, CountryCode: n.CountryCode, Online: online, Selected: n.ID == chosen,
			})
		}
	}
	return out, nil
}

// SetAIExit implements tgbot.Backend.
func (b *TelegramBackend) SetAIExit(_ context.Context, telegramID int64, ref string) error {
	nodes := b.hubNodes()
	if err := b.setAIExit(telegramID, ref, nodes); err != nil {
		return err
	}
	if b.routing != nil {
		b.routing.Reconcile()
	}
	return nil
}

func (b *TelegramBackend) setAIExit(telegramID int64, ref string, nodes []nodecontrol.Node) error {
	s := b.store
	s.mu.Lock()
	defer s.unlock()
	u, err := b.sender(telegramID)
	if err != nil {
		return err
	}
	if u.Status == StatusDisabled {
		return tgbot.UserError("Your account is disabled. Please contact the administrator.")
	}
	i, actor := s.userPin(u.ID), telegramActor(telegramID)
	if i >= 0 && !s.fixedExits[i].AIOnly {
		// There can be only one pin per user, and this one was not made here.
		return tgbot.UserError("The administrator has assigned a server to you for all traffic, so there is nothing to choose.")
	}
	if ref == "" {
		if i < 0 {
			return nil
		}
		id := s.fixedExits[i].ID
		s.fixedExits = slices.Delete(s.fixedExits, i, i+1)
		delete(s.pinSwitches, u.ID)
		s.changed("fixed_exit.delete", "fixed_exit", id, actor, map[string]any{"user_id": u.ID})
		return nil
	}
	known := routingNodes(nodes)
	n := slices.IndexFunc(nodes, func(n nodecontrol.Node) bool { return pinRef(n.ID) == ref })
	// Checked again: the button may be old, or the user may have lost access since.
	if n < 0 || nodes[n].Status != nodecontrol.StatusOnline || !b.aiExitAllowed(u, nodes[n], known) {
		return tgbot.UserError("This server is not available any more. Please choose another one.")
	}
	if i >= 0 && s.fixedExits[i].ExitNodeID == nodes[n].ID {
		return nil
	}
	fixed := routing.FixedExit{ID: newUUID(), UserID: u.ID, ExitNodeID: nodes[n].ID, AIOnly: true}
	action := "fixed_exit.create"
	if i >= 0 {
		fixed.ID, action = s.fixedExits[i].ID, "fixed_exit.update"
		s.fixedExits[i] = fixed
	} else {
		s.fixedExits = append(s.fixedExits, fixed)
	}
	delete(s.pinSwitches, u.ID) // it belonged to the outage of the previous server
	s.changed(action, "fixed_exit", fixed.ID, actor, map[string]any{
		"user_id": u.ID, "squad_id": "", "exit_node_id": fixed.ExitNodeID, "ai_only": true,
	})
	return nil
}

// NodeStatuses implements tgbot.Backend.
func (b *TelegramBackend) NodeStatuses(context.Context) ([]tgbot.NodeStatus, error) {
	if b.routing == nil {
		return nil, fmt.Errorf("the bot has no access to the nodes")
	}
	nodes := b.hubNodes()
	out := make([]tgbot.NodeStatus, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, tgbot.NodeStatus{
			Name: n.Name, CountryCode: n.CountryCode, Status: string(n.Status), OnlineUsers: n.OnlineUsers,
			CPUPercent: n.CPUPercent, RAMPercent: n.RAMPercent,
		})
	}
	return out, nil
}
