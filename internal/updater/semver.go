package updater

// This file compares versions by the precedence rules of Semantic Versioning 2.0.0
// (https://semver.org, section 11).

import (
	"cmp"
	"regexp"
	"strconv"
	"strings"
)

// version is a parsed tag. Build metadata is dropped, as it has no precedence.
type version struct {
	core [3]uint64
	pre  []string // empty for a final release
}

var versionPattern = regexp.MustCompile(`^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z.-]+)?$`)

func parseVersion(text string) (version, bool) {
	match := versionPattern.FindStringSubmatch(text)
	if match == nil {
		return version{}, false
	}
	var v version
	for i := range v.core {
		n, err := strconv.ParseUint(match[i+1], 10, 64)
		if err != nil {
			return version{}, false
		}
		v.core[i] = n
	}
	if match[4] != "" {
		v.pre = strings.Split(match[4], ".")
	}
	return v, true
}

// newer reports whether the release latest should replace the version current.
//
// Development builds count as older than every release: their number is a constant in the source
// and says nothing about their age. The same goes for a current version that is no version at all,
// such as the branch name of a manual build.
func newer(latest, current string) bool {
	l, ok := parseVersion(latest)
	if !ok {
		return false
	}
	c, ok := parseVersion(current)
	if !ok || len(c.pre) > 0 && c.pre[0] == "dev" {
		return true
	}
	return compareVersions(l, c) > 0
}

func compareVersions(a, b version) int {
	for i := range a.core {
		if c := cmp.Compare(a.core[i], b.core[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(a.pre) == 0 && len(b.pre) == 0:
		return 0
	case len(a.pre) == 0: // a final release follows its prereleases
		return 1
	case len(b.pre) == 0:
		return -1
	}
	for i := range min(len(a.pre), len(b.pre)) {
		if c := comparePre(a.pre[i], b.pre[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(a.pre), len(b.pre))
}

// comparePre compares one identifier: numbers by value and below all others, which are compared
// as text.
func comparePre(a, b string) int {
	x, errA := strconv.ParseUint(a, 10, 64)
	y, errB := strconv.ParseUint(b, 10, 64)
	switch {
	case errA == nil && errB == nil:
		return cmp.Compare(x, y)
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	}
	return strings.Compare(a, b)
}
