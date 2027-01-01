// Package access decides which users may use a node or a host.
//
// Data flow: admins set a Policy on nodes (internal/nodecontrol) and hosts (internal/api), which
// keep it in the state file. internal/api evaluates both when it lists the hosts of a
// subscription and when it hands the user credentials to the nodes.
//
// Boundaries: the package knows neither users nor squads, only their IDs. Whether an ID exists is
// checked by the caller.
package access

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Mode selects who is admitted.
type Mode string

// Modes.
const (
	ModeAll       Mode = "all"       // everyone; the default
	ModeAllowlist Mode = "allowlist" // only the listed users and the members of the listed squads
)

// maxEntries bounds each list, as it is part of every node and host in the API.
const maxEntries = 10_000

// ErrInvalid is wrapped by all errors of Normalize, whose texts may be shown to admins.
var ErrInvalid = errors.New("invalid access_policy")

var idPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Policy is the AccessPolicy schema of api/openapi.yaml. The zero value admits everyone. The
// slices are replaced as a whole and never changed, so copies may share them.
type Policy struct {
	Mode            Mode     `json:"mode"`
	AllowedUserIDs  []string `json:"allowed_user_ids"`
	AllowedSquadIDs []string `json:"allowed_squad_ids"`
}

// Canonical fills in the mode and replaces nil lists, which would be null in JSON.
func (p Policy) Canonical() Policy {
	if p.Mode == "" {
		p.Mode = ModeAll
	}
	if p.AllowedUserIDs == nil {
		p.AllowedUserIDs = []string{}
	}
	if p.AllowedSquadIDs == nil {
		p.AllowedSquadIDs = []string{}
	}
	return p
}

// Normalize validates the policy and returns it in canonical form with sorted, unique,
// lower-case IDs. The lists are kept in mode "all", so that an admin can switch back.
func (p Policy) Normalize() (Policy, error) {
	p = p.Canonical()
	if p.Mode != ModeAll && p.Mode != ModeAllowlist {
		return Policy{}, fmt.Errorf("%w: mode must be all or allowlist", ErrInvalid)
	}
	var err error
	if p.AllowedUserIDs, err = normalizeIDs(p.AllowedUserIDs); err != nil {
		return Policy{}, fmt.Errorf("%w: allowed_user_ids %w", ErrInvalid, err)
	}
	if p.AllowedSquadIDs, err = normalizeIDs(p.AllowedSquadIDs); err != nil {
		return Policy{}, fmt.Errorf("%w: allowed_squad_ids %w", ErrInvalid, err)
	}
	return p, nil
}

func normalizeIDs(ids []string) ([]string, error) {
	if len(ids) > maxEntries {
		return nil, fmt.Errorf("may contain at most %d entries", maxEntries)
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.ToLower(id)
		if !idPattern.MatchString(id) {
			return nil, errors.New("must contain UUIDs")
		}
		out = append(out, id)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// Open reports whether the policy admits everyone.
func (p Policy) Open() bool { return p.Mode == "" || p.Mode == ModeAll }

// Allows reports whether a user with the given squads is admitted. An empty allowlist admits
// nobody, and so does an unknown mode: a mistake must not open a restricted server.
func (p Policy) Allows(userID string, squadIDs []string) bool {
	if p.Open() {
		return true
	}
	return p.Mode == ModeAllowlist && (slices.Contains(p.AllowedUserIDs, userID) ||
		slices.ContainsFunc(squadIDs, func(id string) bool { return slices.Contains(p.AllowedSquadIDs, id) }))
}
