package api

// This file connects the node hub, internal/alerts and the store: it feeds the alert engine,
// keeps track of nodes that are down, and asks users with an AI pin what to do about it.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/alerts"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routing"
	"github.com/NeciMNK/orbita/internal/shaper"
)

// maxPendingDeliveries bounds the memory while Telegram or a receiver is slow.
const maxPendingDeliveries = 1000

// PinPrompter asks a user whose pinned AI exit is down whether to wait or to switch. ref
// identifies the outage in the answer. *tgbot.Bot implements it.
type PinPrompter interface {
	PromptPinOutage(ctx context.Context, telegramID int64, nodeName, ref string) error
}

// AlertService watches the nodes and sends alerts.
//
// Data flow: Tick takes the news from the hub, updates the store and queues deliveries, which
// a goroutine of its own sends. A Telegram outage can therefore not delay the detection.
type AlertService struct {
	store    *MemoryStore
	hub      *nodecontrol.Hub
	engine   *alerts.Engine
	router   alerts.Router
	prompter PinPrompter // may be nil
	logger   *slog.Logger
	queue    chan func(context.Context)
}

// NewAlertService returns a service that starts with Run. The store becomes the directory of
// the router. prompter may be nil.
func NewAlertService(store *MemoryStore, hub *nodecontrol.Hub, router alerts.Router, prompter PinPrompter, logger *slog.Logger) *AlertService {
	if logger == nil {
		logger = slog.Default()
	}
	router.Directory, router.Logger = store, logger
	return &AlertService{
		store: store, hub: hub, engine: alerts.NewEngine(), router: router, prompter: prompter, logger: logger,
		queue: make(chan func(context.Context), maxPendingDeliveries),
	}
}

// Run watches the nodes at the pace of their heartbeats until ctx ends.
func (a *AlertService) Run(ctx context.Context) {
	go func() {
		for {
			select {
			case deliver := <-a.queue:
				deliver(ctx)
			case <-ctx.Done():
				return
			}
		}
	}()
	ticker := time.NewTicker(nodecontrol.SyncInterval)
	defer ticker.Stop()
	for {
		a.tick(time.Now())
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// enqueue adds a delivery and drops it if there are too many: waiting would stop the watch.
func (a *AlertService) enqueue(deliver func(context.Context)) {
	select {
	case a.queue <- deliver:
	default:
		a.logger.Error("too many pending alerts, one was dropped")
	}
}

// tick evaluates the state of all nodes once.
func (a *AlertService) tick(now time.Time) {
	config := a.store.AlertConfig()
	transitions, nodes := a.hub.TakeTransitions(), a.hub.Nodes()
	var found []alerts.Alert

	names, down := make(map[string]string, len(nodes)), make(map[string]bool)
	samples := make([]alerts.NodeSample, 0, len(nodes))
	for _, n := range nodes {
		names[n.ID] = n.Name
		if n.Status == nodecontrol.StatusOffline && n.LastSeenAt != nil {
			down[n.ID] = true
		}
		samples = append(samples, alerts.NodeSample{
			ID: n.ID, Name: n.Name, Reporting: n.LastSeenAt != nil && n.UnreachableSince == nil,
			CPUPercent: n.CPUPercent, RAMPercent: n.RAMPercent,
		})
	}
	// Before the prompts, whose answers are only accepted for nodes that are down.
	a.store.SetDownNodes(down)

	events := map[nodecontrol.TransitionKind]alerts.Event{
		nodecontrol.TransitionDown: alerts.EventNodeDown, nodecontrol.TransitionIsolated: alerts.EventNodeIsolated,
		nodecontrol.TransitionUp: alerts.EventNodeUp,
	}
	for _, t := range transitions {
		found = append(found, alerts.Reachability(events[t.Kind], t.Node.ID, t.Node.Name, now))
		if t.Kind == nodecontrol.TransitionDown {
			a.promptPinned(t.Node)
		}
	}
	found = append(found, a.engine.ObserveLoad(config, samples, now)...)
	for _, s := range a.hub.TakeSpeedSamples() {
		found = append(found, a.engine.ObserveSpeed(config, names[s.NodeID], shaper.SpeedTestResult{
			NodeID: s.NodeID, DownloadMbps: s.DownloadMbps, LatencyMs: s.LatencyMs, MeasuredAt: s.At,
		})...)
	}
	for _, id := range a.engine.DueRechecks(now) {
		a.hub.RequestSpeedTest(id)
	}
	for _, alert := range found {
		a.enqueue(func(ctx context.Context) { a.router.Deliver(ctx, config, alert) })
	}
}

// promptPinned asks the users whose AI traffic is pinned to the node.
func (a *AlertService) promptPinned(n nodecontrol.Node) {
	if a.prompter == nil {
		return
	}
	for _, id := range a.store.aiPinnedTelegramIDs(n.ID) {
		a.enqueue(func(ctx context.Context) {
			if err := a.prompter.PromptPinOutage(ctx, id, n.Name, pinRef(n.ID)); err != nil {
				a.logger.Error("ask about the pinned exit", "telegram_id", id, "error", err)
			}
		})
	}
}

// ----- Store operations -----

// AlertConfig returns the alert configuration. The caller must not modify it.
func (s *MemoryStore) AlertConfig() alerts.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.alertConfig
}

// UpdateAlertConfig replaces the alert configuration by a normalized one, whose squads and
// users must exist.
func (s *MemoryStore) UpdateAlertConfig(config alerts.Config, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	for _, route := range config.Routes {
		for _, id := range route.UserIDs {
			if s.find(id) == nil {
				return fmt.Errorf("%w: user_ids contains an unknown user", errInvalidReference)
			}
		}
		for _, id := range route.SquadIDs {
			if !slices.ContainsFunc(s.squads, func(squad *Squad) bool { return squad.ID == id }) {
				return fmt.Errorf("%w: squad_ids contains an unknown squad", errInvalidReference)
			}
		}
	}
	s.alertConfig = config
	s.record("alerts.update", "alerts", "", actor, map[string]any{"nodes": len(config.Nodes), "routes": len(config.Routes)})
	return nil
}

var _ alerts.Directory = (*MemoryStore)(nil)

// TelegramIDs implements alerts.Directory.
func (s *MemoryStore) TelegramIDs(squadIDs, userIDs []string) []int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []int64
	for _, u := range s.users {
		if u.TelegramID != 0 && (slices.Contains(userIDs, u.ID) || s.inAnySquad(u.ID, squadIDs)) {
			out = append(out, u.TelegramID)
		}
	}
	return out
}

// inAnySquad requires s.mu to be held.
func (s *MemoryStore) inAnySquad(userID string, squadIDs []string) bool {
	return slices.ContainsFunc(s.squads, func(squad *Squad) bool {
		return squad.members[userID] && slices.Contains(squadIDs, squad.ID)
	})
}

// SetDownNodes tells the store which nodes are offline. Users who left an AI pin during an
// outage return to it as soon as the node is back: the switch was only temporary.
func (s *MemoryStore) SetDownNodes(down map[string]bool) {
	s.mu.Lock()
	defer s.unlock()
	if !maps.Equal(s.downNodes, down) {
		// Subscriptions leave dead exits out of the auto-selector.
		s.touch()
		s.settings.DataVersion++
	}
	s.downNodes = maps.Clone(down)
	for userID, nodeID := range s.pinSwitches {
		if !down[nodeID] {
			delete(s.pinSwitches, userID)
			s.touch()
			s.settings.DataVersion++
		}
	}
}

// NodePorts returns the TCP ports of the enabled hosts behind a node, for probes by its peers.
// The hub calls it with its lock held; see nodecontrol.HubOptions.Ports.
func (s *MemoryStore) NodePorts(nodeID string) []int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []int
	for _, h := range s.hosts {
		if h.Enabled && h.Inbound.NodeID == nodeID && usesTCP(h.Inbound) {
			port := h.Inbound.ListenPort
			if public, _ := s.edgeEndpoint(h); public != 0 {
				port = public // the inbound listens on loopback only
			}
			if !slices.Contains(out, port) {
				out = append(out, port)
			}
		}
	}
	return out
}

// usesTCP reports whether an inbound accepts TCP connections. Unknown transports count as
// not, since probing a UDP port would report a healthy node as unreachable.
func usesTCP(in protocol.Inbound) bool {
	return slices.Contains([]string{"vless", "vmess", "trojan"}, in.Protocol) &&
		slices.Contains([]string{"tcp", "raw", "ws", "grpc", "xhttp", "httpupgrade"}, in.Network)
}

// aiPinnedTelegramIDs returns the Telegram accounts of the users whose AI traffic is pinned to
// the node.
func (s *MemoryStore) aiPinnedTelegramIDs(nodeID string) []int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []int64
	for _, u := range s.users {
		if u.TelegramID != 0 && u.Status != StatusDisabled && s.pinsFor(u.ID).AINodeID == nodeID {
			out = append(out, u.TelegramID)
		}
	}
	return out
}

// pinRef identifies a node towards Telegram, where internal IDs do not belong.
func pinRef(nodeID string) string { return routing.ExitRef(nodeID) }

// errPinOver means that an answer came after the outage or the pin had ended.
var errPinOver = errors.New("the outage is over")

// answerPinOutage stores the decision of a user about the pinned AI exit with the given
// reference. Waiting also takes back an earlier switch.
func (s *MemoryStore) answerPinOutage(u *User, ref string, switchNow bool, actor Actor) error {
	delete(s.pinSwitches, u.ID) // pinsFor must see the pin itself
	s.touch()
	nodeID := s.pinsFor(u.ID).AINodeID
	s.settings.DataVersion++
	if nodeID == "" || pinRef(nodeID) != ref || !s.downNodes[nodeID] {
		return errPinOver
	}
	if switchNow {
		s.pinSwitches[u.ID] = nodeID
	}
	s.record("fixed_exit.outage_choice", "user", u.ID, actor, map[string]any{"exit_node_id": nodeID, "switched": switchNow})
	return nil
}

// ----- Endpoints -----

func (s *server) getAlertConfig(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.AlertConfig())
}

func (s *server) updateAlertConfig(w http.ResponseWriter, r *http.Request) {
	config := alerts.DefaultConfig() // missing fields get the defaults
	if !s.readJSON(w, r, &config) {
		return
	}
	nodes := make(map[string]alerts.Thresholds, len(config.Nodes))
	for id, t := range config.Nodes {
		id = strings.ToLower(id)
		if s.Nodes == nil || !s.Routing.hasNode(id) {
			s.writeError(w, http.StatusBadRequest, "nodes contains an unknown node")
			return
		}
		nodes[id] = t
	}
	config.Nodes = nodes
	for i, route := range config.Routes {
		config.Routes[i].SquadIDs, config.Routes[i].UserIDs = lowerAll(route.SquadIDs), lowerAll(route.UserIDs)
	}
	config, err := config.Normalize()
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.Store.UpdateAlertConfig(config, s.actor(r)); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, config)
}
