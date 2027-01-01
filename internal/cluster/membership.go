package cluster

// This file changes the members of a running cluster. Each check and the change that depends
// on it happen under one lock, so that of two simultaneous requests only one can pass.

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// requireOnline returns ErrOffline unless all masters except the given one are healthy. It
// requires c.mu to be held.
func (c *Coordinator) requireOnline(now time.Time, except string) error {
	var offline []string
	for _, m := range c.members {
		if m.id != except && !c.healthy(m, now) {
			offline = append(offline, m.name)
		}
	}
	if len(offline) == 0 {
		return nil
	}
	slices.Sort(offline)
	return fmt.Errorf("%w, but these are offline: %s", ErrOffline, strings.Join(offline, ", "))
}

// Add registers a new master like Register, but only while all others are healthy. The new one
// counts as offline until its first Heartbeat, so masters are added one after the other.
func (c *Coordinator) Add(m MasterNode) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, known := range c.members {
		if known.id == m.ID || strings.EqualFold(known.name, m.Name) {
			return ErrNameTaken
		}
	}
	if err := c.requireOnline(c.now(), ""); err != nil {
		return err
	}
	return c.register(m)
}

// SetPriority changes the rank of a master that can lead, while all masters are healthy.
// Evaluate applies the consequences, with the usual delay of a failback.
func (c *Coordinator) SetPriority(id string, priority int) (MasterNode, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now, m := c.now(), c.members[id]
	switch {
	case m == nil:
		return MasterNode{}, ErrNotFound
	case m.witness:
		return MasterNode{}, fmt.Errorf("%w: it is a witness, so its priority has no meaning", ErrNotEligible)
	case priority < 0:
		return MasterNode{}, fmt.Errorf("%w: priority must not be negative", ErrInvalid)
	}
	if err := c.requireOnline(now, ""); err != nil {
		return MasterNode{}, err
	}
	m.priority = priority
	return c.view(m, now), nil
}

// Remove forgets a master and returns its last state. The leader cannot be removed. A healthy
// master can be removed only while all others are healthy, because that costs redundancy. One
// that is offline can always be removed: two lost masters would otherwise block each other, and
// with them every later change, forever.
func (c *Coordinator) Remove(id string) (MasterNode, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now, m := c.now(), c.members[id]
	switch {
	case m == nil:
		return MasterNode{}, ErrNotFound
	case id == c.leader:
		return MasterNode{}, ErrIsLeader
	}
	if c.healthy(m, now) {
		if err := c.requireOnline(now, id); err != nil {
			return MasterNode{}, err
		}
	}
	delete(c.members, id)
	return c.view(m, now), nil
}

// Mirror replaces the members and the leader with the view of the panel that manages the
// cluster. The heartbeats of localID stay those of this process. Once Mirror is no longer
// called, the leases of the others expire, and Evaluate elects a leader as usual.
func (c *Coordinator) Mirror(localID string, masters []MasterNode) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	members := make(map[string]*member, len(masters)+1)
	if local := c.members[localID]; local != nil {
		members[localID] = local
	}
	c.leader = ""
	for _, v := range masters {
		m := c.members[v.ID]
		if m == nil {
			m = &member{id: v.ID}
		}
		m.name, m.address, m.priority, m.witness = v.Name, v.Address, v.Priority, v.Role == RoleWitness
		if v.ID != localID {
			c.mirrorHealth(m, v, now)
		}
		if v.Role == RoleLeader {
			c.leader = v.ID
		}
		members[v.ID] = m
	}
	c.members = members
	c.pinned = true // failback is decided by the other panel
}

// mirrorHealth uses the local clock, because those of two servers can differ by more than a
// lease. It requires c.mu to be held.
func (c *Coordinator) mirrorHealth(m *member, v MasterNode, now time.Time) {
	m.lagMs = v.ReplicationLagMs
	expired := now.Add(-c.opts.LeaseTTL)
	switch {
	case v.Healthy:
		if !c.healthy(m, now) {
			m.healthySince = now
		}
		m.lastSeen = now
	case v.LastHeartbeatAt == nil:
		m.lastSeen = time.Time{}
	case v.LastHeartbeatAt.Before(expired):
		m.lastSeen = *v.LastHeartbeatAt
	default:
		m.lastSeen = expired
	}
}
