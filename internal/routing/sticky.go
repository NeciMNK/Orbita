package routing

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"time"
)

// StickyTTL is how long a user keeps an exit after the last activity.
const StickyTTL = 15 * time.Minute

// stickyKey identifies a pin: a user can use several countries at the same time.
type stickyKey struct {
	userID  string
	country string // upper case
}

// stickyPin is the exit of a user in a country.
type stickyPin struct {
	exitNodeID string
	expiresAt  time.Time
}

// StickyBalancer chooses the exit for users who selected a country instead of a server.
// It pins the choice, because websites end sessions when the address changes. It is
// safe for concurrent use, and its memory is bounded by the users active within
// StickyTTL.
//
// States of a pin: absent -> pinned (Pick) -> extended by each further Pick -> absent
// again after StickyTTL without activity or at once by SelectManually. A pin to an
// unhealthy exit is replaced by the next Pick.
type StickyBalancer struct {
	now func() time.Time

	// mu guards everything below. It is held for in-memory work only.
	mu        sync.Mutex
	pins      map[stickyKey]stickyPin
	perExit   map[string]int // number of pins by exit node ID
	nextSweep time.Time
}

// NewStickyBalancer returns a balancer without pins.
func NewStickyBalancer() *StickyBalancer {
	return &StickyBalancer{now: time.Now, pins: make(map[stickyKey]stickyPin), perExit: make(map[string]int)}
}

// Pick records activity of the user and returns the exit in the country. It reports
// false if the country has no healthy exit. nodes may contain other countries.
func (b *StickyBalancer) Pick(userID, countryCode string, nodes []Node) (string, bool) {
	key := stickyKey{userID, strings.ToUpper(countryCode)}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.sweep(now)

	usable := make([]Node, 0, len(nodes))
	for _, n := range nodes {
		if n.Healthy && n.CountryCode == key.country && key.country != "" {
			usable = append(usable, n)
		}
	}
	pin, pinned := b.pins[key]
	if pinned && now.Before(pin.expiresAt) && slices.ContainsFunc(usable, func(n Node) bool { return n.ID == pin.exitNodeID }) {
		b.pins[key] = stickyPin{pin.exitNodeID, now.Add(StickyTTL)}
		return pin.exitNodeID, true
	}
	b.remove(key)
	if len(usable) == 0 {
		return "", false
	}
	best := slices.MinFunc(usable, func(a, c Node) int {
		return cmp.Or(
			cmp.Compare(a.Load, c.Load),
			// The load is only reported every few seconds. Counting pins spreads the users
			// who arrive in between, instead of sending all of them to the same exit.
			cmp.Compare(b.perExit[a.ID], b.perExit[c.ID]),
			strings.Compare(a.ID, c.ID),
		)
	})
	b.pins[key] = stickyPin{best.ID, now.Add(StickyTTL)}
	b.perExit[best.ID]++
	return best.ID, true
}

// SelectManually must be called when the user explicitly selects a server. It removes
// all pins of the user at once, so that an old one cannot override the choice, and a
// later return to automatic selection starts with the best exit.
func (b *StickyBalancer) SelectManually(userID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key := range b.pins {
		if key.userID == userID {
			b.remove(key)
		}
	}
}

// remove deletes a pin if it exists. It requires b.mu to be held.
func (b *StickyBalancer) remove(key stickyKey) {
	pin, ok := b.pins[key]
	if !ok {
		return
	}
	delete(b.pins, key)
	if b.perExit[pin.exitNodeID]--; b.perExit[pin.exitNodeID] <= 0 {
		delete(b.perExit, pin.exitNodeID)
	}
}

// sweep removes expired pins, at most once per minute, so that users who never return
// do not occupy memory and a busy balancer does not scan on every call. It requires
// b.mu to be held.
func (b *StickyBalancer) sweep(now time.Time) {
	if now.Before(b.nextSweep) {
		return
	}
	b.nextSweep = now.Add(time.Minute)
	for key, pin := range b.pins {
		if !now.Before(pin.expiresAt) {
			b.remove(key)
		}
	}
}
