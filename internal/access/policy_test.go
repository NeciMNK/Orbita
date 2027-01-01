package access

import (
	"errors"
	"slices"
	"testing"
)

const (
	idA = "aaaaaaaa-0000-4000-8000-000000000000"
	idB = "bbbbbbbb-0000-4000-8000-000000000000"
)

func TestAllows(t *testing.T) {
	for name, tt := range map[string]struct {
		policy Policy
		want   bool
	}{
		"zero value":      {Policy{}, true},
		"all":             {Policy{Mode: ModeAll, AllowedUserIDs: []string{"other"}}, true},
		"empty allowlist": {Policy{Mode: ModeAllowlist}, false},
		"user":            {Policy{Mode: ModeAllowlist, AllowedUserIDs: []string{"u"}}, true},
		"squad":           {Policy{Mode: ModeAllowlist, AllowedSquadIDs: []string{"s2"}}, true},
		"either":          {Policy{Mode: ModeAllowlist, AllowedUserIDs: []string{"x"}, AllowedSquadIDs: []string{"s1"}}, true},
		"neither":         {Policy{Mode: ModeAllowlist, AllowedUserIDs: []string{"s1"}, AllowedSquadIDs: []string{"u"}}, false},
		"unknown mode":    {Policy{Mode: "x", AllowedUserIDs: []string{"u"}}, false},
	} {
		if got := tt.policy.Allows("u", []string{"s1", "s2"}); got != tt.want {
			t.Errorf("%s: got %t", name, got)
		}
	}
}

func TestNormalize(t *testing.T) {
	got, err := Policy{AllowedUserIDs: []string{idB, "AAAAAAAA-0000-4000-8000-000000000000", idB}}.Normalize()
	if err != nil || got.Mode != ModeAll || !slices.Equal(got.AllowedUserIDs, []string{idA, idB}) || got.AllowedSquadIDs == nil {
		t.Errorf("got %+v, %v", got, err)
	}
	for _, bad := range []Policy{{Mode: "deny"}, {AllowedUserIDs: []string{"x"}}, {AllowedSquadIDs: []string{""}}} {
		if _, err := bad.Normalize(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: got %v", bad, err)
		}
	}
}
