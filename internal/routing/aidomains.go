package routing

// This file holds the dedicated exit for AI services: its configuration and the
// failover between exits.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	// EventAIOutage is sent when AI traffic had to leave its exit, or cannot be served.
	EventAIOutage = "ai_outage"
	// EventAIRecovered is sent when AI traffic is back at a primary exit.
	EventAIRecovered = "ai_recovered"

	// AIFailbackDelay is how long a better exit must be healthy before AI traffic
	// returns to it. Each switch restarts Xray on the nodes, so an exit that comes and
	// goes must not cause one every time.
	AIFailbackDelay = 5 * time.Minute
	// AIOutageCooldown is how long an exit reported with ReportOutage is avoided.
	AIOutageCooldown = 15 * time.Minute

	maxDomains     = 500
	maxAIFallbacks = 16
)

// DefaultAIDomains returns the domains suggested for a new configuration. Each entry
// includes its subdomains.
func DefaultAIDomains() []string {
	return []string{
		"openai.com", "chatgpt.com", "oaistatic.com", "oaiusercontent.com",
		"anthropic.com", "claude.ai", "claude.com",
		"gemini.google.com", "aistudio.google.com", "generativelanguage.googleapis.com",
	}
}

// AIDomainConfig sends a list of domains to a dedicated exit. Services of this kind
// often treat a change of the address as suspicious, so there is one exit at a time.
type AIDomainConfig struct {
	Enabled bool     `json:"enabled"`
	Domains []string `json:"domains"`
	// Exactly one of PrimaryNodeID and PrimaryCountry is set. With a country, any of
	// its nodes can be the primary exit.
	PrimaryNodeID  string `json:"primary_node_id"`
	PrimaryCountry string `json:"primary_country"`
	// FallbackNodeIDs are used in this order when no primary exit works.
	FallbackNodeIDs []string `json:"fallback_node_ids"`
}

var countryPattern = regexp.MustCompile(`^[A-Z]{2}$`)

// Normalize validates the configuration against the known nodes and returns it in
// canonical form. A disabled one may be incomplete, to be finished later.
func (c AIDomainConfig) Normalize(nodes []Node) (AIDomainConfig, error) {
	domains, err := normalizeDomains(c.Domains)
	if err != nil {
		return AIDomainConfig{}, err
	}
	c.Domains = domains
	c.PrimaryCountry = strings.ToUpper(c.PrimaryCountry)
	c.FallbackNodeIDs = append([]string{}, c.FallbackNodeIDs...) // never null in JSON

	if c.PrimaryNodeID != "" && c.PrimaryCountry != "" {
		return AIDomainConfig{}, errors.New("primary_node_id and primary_country are mutually exclusive")
	}
	if c.PrimaryNodeID != "" {
		if err := checkExit(nodes, c.PrimaryNodeID, "primary_node_id"); err != nil {
			return AIDomainConfig{}, err
		}
	}
	if c.PrimaryCountry != "" && !countryPattern.MatchString(c.PrimaryCountry) {
		return AIDomainConfig{}, errors.New("primary_country must be a two-letter code")
	}
	if len(c.FallbackNodeIDs) > maxAIFallbacks {
		return AIDomainConfig{}, fmt.Errorf("fallback_node_ids may contain at most %d nodes", maxAIFallbacks)
	}
	for i, id := range c.FallbackNodeIDs {
		if id == c.PrimaryNodeID || slices.Contains(c.FallbackNodeIDs[:i], id) {
			return AIDomainConfig{}, errors.New("fallback_node_ids must differ from the primary node and from each other")
		}
		if err := checkExit(nodes, id, "fallback_node_ids"); err != nil {
			return AIDomainConfig{}, err
		}
	}
	if !c.Enabled {
		return c, nil
	}
	switch {
	case len(c.Domains) == 0:
		return AIDomainConfig{}, errors.New("domains must not be empty")
	case c.PrimaryNodeID == "" && c.PrimaryCountry == "":
		return AIDomainConfig{}, errors.New("primary_node_id or primary_country is required")
	case len(c.tiers(nodes)[0]) == 0:
		return AIDomainConfig{}, fmt.Errorf("no node with an address is in primary_country %s", c.PrimaryCountry)
	}
	return c, nil
}

// normalizeDomains returns the domains in lower case, sorted and without duplicates.
// Only plain host names pass: Xray would interpret prefixes such as "regexp:" or "ext:".
func normalizeDomains(domains []string) ([]string, error) {
	if len(domains) > maxDomains {
		return nil, fmt.Errorf("domains may contain at most %d entries", maxDomains)
	}
	out := make([]string, 0, len(domains))
	for _, d := range domains {
		d = strings.ToLower(strings.TrimSpace(d))
		if !protocol.IsFQDN(d) {
			return nil, errors.New("domains must be plain domain names such as example.com")
		}
		out = append(out, d)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// domainMatchers returns Xray matchers for the domains and all of their subdomains.
func domainMatchers(domains []string) []string {
	out := make([]string, len(domains))
	for i, d := range domains {
		out[i] = "domain:" + d
	}
	return out
}

// PinDomains returns the domains to which AI-only pins apply. Pins work without the shared
// AI exit, so the list counts even while the feature is off, and an empty one falls back to
// the defaults: a pin without domains would silently do nothing.
func (c AIDomainConfig) PinDomains() []string {
	if len(c.Domains) == 0 {
		return DefaultAIDomains()
	}
	return slices.Clone(c.Domains)
}

// intersectDomains returns the domains covered by both lists. Each entry includes its
// subdomains, so of two nested entries the more specific one is the intersection.
func intersectDomains(a, b []string) []string {
	covers := func(outer, inner string) bool { return outer == inner || strings.HasSuffix(inner, "."+outer) }
	var out []string
	for _, x := range a {
		for _, y := range b {
			switch {
			case covers(x, y):
				out = append(out, y)
			case covers(y, x):
				out = append(out, x)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// tiers returns the possible exits, grouped by preference: first the primaries, then
// each fallback on its own. It is empty if the feature is off. A tier may be empty.
func (c AIDomainConfig) tiers(nodes []Node) [][]Node {
	if !c.Enabled {
		return nil
	}
	var primaries []Node
	for _, n := range nodes {
		if n.Address != "" && (n.ID == c.PrimaryNodeID || c.PrimaryCountry != "" && n.CountryCode == c.PrimaryCountry) {
			primaries = append(primaries, n)
		}
	}
	slices.SortFunc(primaries, func(a, b Node) int { return strings.Compare(a.ID, b.ID) })
	tiers := [][]Node{primaries}
	for _, id := range c.FallbackNodeIDs {
		if n := findNode(nodes, id); n != nil && n.Address != "" {
			tiers = append(tiers, []Node{*n})
		}
	}
	return tiers
}

// Candidates returns the IDs of all possible exits in order of preference.
func (c AIDomainConfig) Candidates(nodes []Node) []string {
	ids := []string{}
	for _, tier := range c.tiers(nodes) {
		for _, n := range tier {
			if !slices.Contains(ids, n.ID) { // a fallback may be in the primary country
				ids = append(ids, n.ID)
			}
		}
	}
	return ids
}

// aiLevel is the service level of AI traffic.
//
// Transitions: any level -> primary when a primary exit is chosen, -> fallback when
// only a fallback is usable, -> down when nothing is. See Evaluate for the timing.
type aiLevel int

const (
	aiPrimary aiLevel = iota
	aiFallback
	aiDown // the last exit stays configured although it does not work
)

// AIFailover chooses the exit for AI traffic and announces changes. It is safe for
// concurrent use.
type AIFailover struct {
	notifier ports.Notifier // may be nil
	logger   *slog.Logger
	now      func() time.Time

	// mu guards everything below. It is never held while calling the notifier, which
	// may be slow.
	mu           sync.Mutex
	config       AIDomainConfig // of the last evaluation
	active       string         // node ID; empty means none
	level        aiLevel
	healthySince map[string]time.Time // by node ID; absent while unusable
	outUntil     map[string]time.Time // by node ID; see ReportOutage
	// unsent is the latest announcement until it is delivered. A newer one replaces it:
	// the operator needs the present state, not the history.
	unsent *ports.Notification
}

// NewAIFailover returns a failover without an active exit. All events are logged; the
// notifier may be nil.
func NewAIFailover(notifier ports.Notifier, logger *slog.Logger) *AIFailover {
	if logger == nil {
		logger = slog.Default()
	}
	return &AIFailover{
		notifier: notifier, logger: logger, now: time.Now,
		healthySince: make(map[string]time.Time), outUntil: make(map[string]time.Time),
	}
}

// ReportOutage marks an exit as unusable for AI traffic for AIOutageCooldown although
// the node itself is healthy, for example because a service refuses its address. The
// next Evaluate moves the traffic away.
func (f *AIFailover) ReportOutage(nodeID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outUntil[nodeID] = f.now().Add(AIOutageCooldown)
}

// Active returns the ID of the exit chosen by the last Evaluate, or "".
func (f *AIFailover) Active() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active
}

// Evaluate returns the ID of the exit to use now, or "" if the feature is off. Leaving
// a broken exit is immediate, returning to a better one waits for AIFailbackDelay.
// Announcements are only queued; call Deliver afterwards.
func (f *AIFailover) Evaluate(config AIDomainConfig, nodes []Node) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	if !reflect.DeepEqual(config, f.config) {
		// An admin's change takes effect at once and is not an outage, so start afresh.
		f.config, f.active, f.level, f.unsent = config, "", aiPrimary, nil
	}
	f.updateHealth(nodes, now)
	tiers := config.tiers(nodes)
	if len(tiers) == 0 {
		return ""
	}

	next, level := f.choose(tiers, now)
	if next == f.active && level == f.level {
		return next
	}
	f.unsent = f.announcement(next, level, nodes, now)
	f.active, f.level = next, level
	return next
}

// updateHealth maintains healthySince. It requires f.mu to be held.
func (f *AIFailover) updateHealth(nodes []Node, now time.Time) {
	for _, n := range nodes {
		until, reported := f.outUntil[n.ID]
		if reported && !now.Before(until) {
			delete(f.outUntil, n.ID)
			reported = false
		}
		if !n.Healthy || reported {
			delete(f.healthySince, n.ID)
		} else if _, known := f.healthySince[n.ID]; !known {
			f.healthySince[n.ID] = now
		}
	}
}

// choose returns the exit to use and the resulting level. It requires f.mu to be held.
func (f *AIFailover) choose(tiers [][]Node, now time.Time) (string, aiLevel) {
	_, activeUsable := f.healthySince[f.active]
	for i, tier := range tiers {
		level := aiPrimary
		if i > 0 {
			level = aiFallback
		}
		// Reaching the tier of a working exit means that nothing better is ready. Keep
		// it even if another node has less load: a constant address matters more.
		if activeUsable && slices.ContainsFunc(tier, func(n Node) bool { return n.ID == f.active }) {
			return f.active, level
		}
		usable := make([]Node, 0, len(tier))
		for _, n := range tier {
			since, ok := f.healthySince[n.ID]
			if ok && (!activeUsable || now.Sub(since) >= AIFailbackDelay) {
				usable = append(usable, n)
			}
		}
		if len(usable) > 0 {
			best := slices.MinFunc(usable, func(a, b Node) int {
				return cmp.Or(cmp.Compare(a.Load, b.Load), strings.Compare(a.ID, b.ID))
			})
			return best.ID, level
		}
	}
	// Nothing works. Keep an exit configured anyway: without one, AI traffic would
	// silently leave from wherever the user happens to be connected.
	first := ""
	for _, tier := range tiers {
		for _, n := range tier {
			if n.ID == f.active {
				return f.active, aiDown
			}
			if first == "" {
				first = n.ID
			}
		}
	}
	return first, aiDown
}

// announcement describes the change from the current to the next exit, or returns nil
// if it is not worth one. It requires f.mu to be held.
func (f *AIFailover) announcement(next string, level aiLevel, nodes []Node, now time.Time) *ports.Notification {
	name := func(id string) string {
		if n := findNode(nodes, id); n != nil {
			return fmt.Sprintf("%q", n.Name)
		}
		return "unknown"
	}
	n := &ports.Notification{Event: EventAIOutage, Severity: ports.SeverityWarning, At: now.UTC()}
	switch {
	case level == aiDown:
		n.Severity = ports.SeverityCritical
		n.Message = "No exit for AI domains is usable. AI traffic fails until one recovers."
	case level == aiFallback:
		n.Message = fmt.Sprintf("No primary exit for AI domains is usable. AI traffic now uses the fallback %s.", name(next))
	case f.level != aiPrimary:
		n.Event, n.Severity = EventAIRecovered, ports.SeverityInfo
		n.Message = fmt.Sprintf("AI traffic is back at the primary exit %s.", name(next))
	case f.active != "":
		n.Message = fmt.Sprintf("The AI exit %s is not usable. AI traffic now uses %s in the same country.", name(f.active), name(next))
	default:
		return nil // the first choice after a configuration change
	}
	return n
}

// Deliver sends the pending announcement, if any. After a failure the announcement
// stays pending for the next call.
func (f *AIFailover) Deliver(ctx context.Context) {
	f.mu.Lock()
	// Taking it out under the lock keeps two concurrent calls from sending it twice.
	n := f.unsent
	f.unsent = nil
	f.mu.Unlock()
	if n == nil {
		return
	}
	level := slog.LevelInfo
	switch n.Severity {
	case ports.SeverityWarning:
		level = slog.LevelWarn
	case ports.SeverityCritical:
		level = slog.LevelError
	}
	f.logger.Log(ctx, level, n.Message, "event", n.Event)
	if f.notifier == nil {
		return
	}
	if err := f.notifier.Notify(ctx, *n); err != nil {
		f.logger.Error("deliver notification, will retry", "event", n.Event, "error", err)
		f.mu.Lock()
		if f.unsent == nil { // else a newer one has made this one obsolete
			f.unsent = n
		}
		f.mu.Unlock()
	}
}
