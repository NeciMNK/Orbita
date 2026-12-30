package subserver

import (
	"cmp"
	"hash/fnv"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/NeciMNK/orbita/internal/protocol"
)

// minLoadFactor keeps saturated hosts at a small share. Dropping them completely
// would move all users at once to the others and make the load oscillate.
const minLoadFactor = 0.05

// effectiveWeight combines the configured weight with the load of the node:
//
//	w = weight * max(0.05, 1 - clamp(loadScore, 0, 1))
//
// The result is always positive and finite. A weight below 1 counts as 1. NaN
// means that the load is unknown and counts as idle, so that a node without
// metrics is still used.
func effectiveWeight(weight int, loadScore float64) float64 {
	if math.IsNaN(loadScore) {
		loadScore = 0
	}
	load := min(max(loadScore, 0), 1)
	return float64(max(weight, 1)) * max(minLoadFactor, 1-load)
}

// weightedShuffle returns the items in random order. The chance of an item to come
// first is proportional to its weight, and likewise for each following position.
// rnd must return values in [0, 1).
//
// Each item draws an exponentially distributed arrival time with its weight as the
// rate; sorting by time gives exactly this distribution in a single pass.
func weightedShuffle[T any](items []T, weight func(T) float64, rnd func() float64) []T {
	type arrival struct {
		item T
		at   float64
	}
	arrivals := make([]arrival, len(items))
	for i, item := range items {
		// 1-rnd() lies in (0, 1], which keeps the logarithm finite.
		arrivals[i] = arrival{item, -math.Log(1-rnd()) / weight(item)}
	}
	slices.SortStableFunc(arrivals, func(a, b arrival) int { return cmp.Compare(a.at, b.at) })
	out := make([]T, len(items))
	for i, a := range arrivals {
		out[i] = a.item
	}
	return out
}

// selectSNI returns one exact entry of the pool, or "" if none is usable. The seed
// decides which one, so that a user keeps the same name across updates and formats.
//
// Reality servers compare the name literally. Wildcards and malformed entries
// could therefore never connect and are skipped.
func selectSNI(pool []string, seed string) string {
	usable := make([]string, 0, len(pool))
	for _, name := range pool {
		if protocol.IsFQDN(name) {
			usable = append(usable, name)
		}
	}
	if len(usable) == 0 {
		return ""
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(seed))
	return usable[h.Sum32()%uint32(len(usable))]
}

// uniqueSlug returns the slug of a host name and marks it as used. Names that share
// a slug get a numeric suffix, because clients reject duplicate tags. The slug
// derives from the name only: a database ID must never reach a client.
func uniqueSlug(name string, used map[string]bool) string {
	base := protocol.SanitizeSlug(name)
	slug := base
	for n := 2; used[slug]; n++ {
		slug = strings.TrimRight(base, "-") + "-" + strconv.Itoa(n)
	}
	used[slug] = true
	return slug
}
