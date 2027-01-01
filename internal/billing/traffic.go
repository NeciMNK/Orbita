package billing

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// maxPeriods bounds the history of a user to three years.
const maxPeriods = 36

// TrafficPeriod is the traffic of a user in one month: a row of the traffic_history table.
type TrafficPeriod struct {
	PeriodYM      string    `json:"period_ym"` // such as "2030-01", in UTC
	UploadBytes   int64     `json:"upload_bytes"`
	DownloadBytes int64     `json:"download_bytes"`
	TotalBytes    int64     `json:"total_bytes"`
	ArchivedAt    time.Time `json:"archived_at"` // of the latest reset
}

// UserTrafficPeriod is a TrafficPeriod in the state file.
type UserTrafficPeriod struct {
	UserID string `json:"user_id"`
	TrafficPeriod
}

// PeriodOf returns the period that contains a time.
func PeriodOf(t time.Time) string { return t.UTC().Format("2006-01") }

var periodPattern = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])$`)

// TrafficHistory keeps the traffic of past periods. The zero value is ready to use. It is
// safe for concurrent use.
type TrafficHistory struct {
	mu    sync.RWMutex               // guards users; a leaf lock like Ledger.mu
	users map[string][]TrafficPeriod // by user ID, sorted by period
}

// addBytes stops at the maximum instead of becoming negative.
func addBytes(a, b int64) int64 {
	if sum := a + b; sum >= a {
		return sum
	}
	return 1<<63 - 1
}

// Archive adds traffic to the period of a user. Several resets in the same month add up, so
// that a manual one does not hide what was used before.
func (h *TrafficHistory) Archive(userID, period string, upload, download int64, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.users == nil {
		h.users = make(map[string][]TrafficPeriod)
	}
	list := h.users[userID]
	i, found := slices.BinarySearchFunc(list, period, func(p TrafficPeriod, ym string) int { return strings.Compare(p.PeriodYM, ym) })
	if !found {
		list = slices.Insert(list, i, TrafficPeriod{PeriodYM: period})
	}
	p := &list[i]
	p.UploadBytes, p.DownloadBytes = addBytes(p.UploadBytes, upload), addBytes(p.DownloadBytes, download)
	p.TotalBytes, p.ArchivedAt = addBytes(p.UploadBytes, p.DownloadBytes), now.UTC()
	h.users[userID] = list[max(0, len(list)-maxPeriods):]
}

// List returns the periods of a user, newest first. The result is never nil.
func (h *TrafficHistory) List(userID string) []TrafficPeriod {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := append([]TrafficPeriod{}, h.users[userID]...)
	slices.Reverse(out)
	return out
}

// Forget removes the history of a deleted user.
func (h *TrafficHistory) Forget(userID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.users, userID)
}

// Export returns all periods sorted by user and period.
func (h *TrafficHistory) Export() []UserTrafficPeriod {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := []UserTrafficPeriod{} // never null in JSON
	for id, list := range h.users {
		for _, p := range list {
			out = append(out, UserTrafficPeriod{id, p})
		}
	}
	slices.SortFunc(out, func(a, b UserTrafficPeriod) int {
		if c := strings.Compare(a.UserID, b.UserID); c != 0 {
			return c
		}
		return strings.Compare(a.PeriodYM, b.PeriodYM)
	})
	return out
}

// Restore replaces the history by an exported one.
func (h *TrafficHistory) Restore(periods []UserTrafficPeriod) error {
	users := make(map[string][]TrafficPeriod)
	for _, p := range periods {
		list := users[p.UserID]
		if p.UserID == "" || !periodPattern.MatchString(p.PeriodYM) || p.UploadBytes < 0 || p.DownloadBytes < 0 ||
			len(list) > 0 && list[len(list)-1].PeriodYM >= p.PeriodYM {
			return fmt.Errorf("traffic history: invalid or unsorted period %q of user %q", p.PeriodYM, p.UserID)
		}
		users[p.UserID] = append(list, p.TrafficPeriod)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.users = users
	return nil
}
