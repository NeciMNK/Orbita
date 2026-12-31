package alerts

import (
	"errors"
	"fmt"
	"slices"
)

// Event names a kind of alert.
type Event string

// Events.
const (
	EventNodeDown Event = "node.down"
	EventNodeUp   Event = "node.up"
	// EventNodeIsolated means that a node does not report but other nodes still reach it.
	EventNodeIsolated Event = "node.isolated"
	EventCPUHigh      Event = "node.cpu_high"
	EventRAMHigh      Event = "node.ram_high"
	EventSpeedDrop    Event = "speed_drop"
)

// Events returns all events, in the order in which an admin sees them.
func Events() []Event {
	return []Event{EventNodeDown, EventNodeUp, EventNodeIsolated, EventCPUHigh, EventRAMHigh, EventSpeedDrop}
}

// Limits and defaults of the configuration.
const (
	DefaultCPUPercent         = 90
	DefaultRAMPercent         = 90
	DefaultHoldSeconds        = 120
	DefaultSpeedDropPercent   = 50
	DefaultRecheckSeconds     = 60
	maxHoldSeconds            = 24 * 3600
	maxRoutes, maxRouteTarget = 100, 1000
)

// Thresholds are the limits of one node. A percentage of 0 turns its alert off.
type Thresholds struct {
	CPUPercent float64 `json:"cpu_percent"`
	RAMPercent float64 `json:"ram_percent"`
	// HoldSeconds is how long the load must stay above the threshold, and below it again
	// before the next alert.
	HoldSeconds int `json:"hold_seconds"`
}

func (t Thresholds) validate() error {
	// The conditions are written so that NaN fails, too.
	if !(t.CPUPercent >= 0 && t.CPUPercent <= 100) || !(t.RAMPercent >= 0 && t.RAMPercent <= 100) {
		return errors.New("cpu_percent and ram_percent must be between 0 and 100")
	}
	if t.HoldSeconds < 0 || t.HoldSeconds > maxHoldSeconds {
		return fmt.Errorf("hold_seconds must be between 0 and %d", maxHoldSeconds)
	}
	return nil
}

// Route sends some events to clients, in addition to the admins, who always get all of them.
type Route struct {
	Events   []Event  `json:"events"`
	SquadIDs []string `json:"squad_ids"` // client groups
	UserIDs  []string `json:"user_ids"`
}

// Config is the complete configuration.
type Config struct {
	Default Thresholds            `json:"default"`
	Nodes   map[string]Thresholds `json:"nodes"` // by node ID; replaces Default as a whole
	// SpeedDropPercent is the loss against the usual speed that counts as a drop.
	SpeedDropPercent float64 `json:"speed_drop_percent"`
	// SpeedRecheckSeconds is the pause before a slow result is checked again.
	SpeedRecheckSeconds int     `json:"speed_recheck_seconds"`
	Routes              []Route `json:"routes"`
}

// DefaultConfig returns the configuration of a new installation.
func DefaultConfig() Config {
	return Config{
		Default:          Thresholds{CPUPercent: DefaultCPUPercent, RAMPercent: DefaultRAMPercent, HoldSeconds: DefaultHoldSeconds},
		Nodes:            map[string]Thresholds{},
		SpeedDropPercent: DefaultSpeedDropPercent, SpeedRecheckSeconds: DefaultRecheckSeconds, Routes: []Route{},
	}
}

// Normalize validates the configuration and returns a copy without null lists. Whether nodes,
// squads and users exist is checked by the caller.
func (c Config) Normalize() (Config, error) {
	if err := c.Default.validate(); err != nil {
		return Config{}, fmt.Errorf("default: %w", err)
	}
	nodes := make(map[string]Thresholds, len(c.Nodes))
	for id, t := range c.Nodes {
		if err := t.validate(); err != nil {
			return Config{}, fmt.Errorf("nodes: %w", err)
		}
		nodes[id] = t
	}
	c.Nodes = nodes
	if !(c.SpeedDropPercent >= 1 && c.SpeedDropPercent <= 100) {
		return Config{}, errors.New("speed_drop_percent must be between 1 and 100")
	}
	if c.SpeedRecheckSeconds < 1 || c.SpeedRecheckSeconds > maxHoldSeconds {
		return Config{}, fmt.Errorf("speed_recheck_seconds must be between 1 and %d", maxHoldSeconds)
	}
	if len(c.Routes) > maxRoutes {
		return Config{}, fmt.Errorf("routes may contain at most %d entries", maxRoutes)
	}
	routes := make([]Route, 0, len(c.Routes))
	for _, r := range c.Routes {
		if len(r.Events) == 0 || len(r.SquadIDs)+len(r.UserIDs) == 0 {
			return Config{}, errors.New("a route needs events and at least one of squad_ids and user_ids")
		}
		if len(r.SquadIDs)+len(r.UserIDs) > maxRouteTarget {
			return Config{}, fmt.Errorf("a route may have at most %d targets", maxRouteTarget)
		}
		for _, e := range r.Events {
			if !slices.Contains(Events(), e) {
				return Config{}, fmt.Errorf("unknown event %q", e)
			}
		}
		routes = append(routes, Route{
			Events: slices.Clone(r.Events), SquadIDs: append([]string{}, r.SquadIDs...), UserIDs: append([]string{}, r.UserIDs...),
		})
	}
	c.Routes = routes
	return c, nil
}

// thresholds returns the limits that apply to a node.
func (c Config) thresholds(nodeID string) Thresholds {
	if t, ok := c.Nodes[nodeID]; ok {
		return t
	}
	return c.Default
}
