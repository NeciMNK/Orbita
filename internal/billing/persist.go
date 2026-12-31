package billing

// This file exports and restores the state of the package, so that internal/api can keep it
// in the state file. Restoring replays the entries through the normal checks: a file that
// was edited by hand must not bring in a booking that the API would have refused.

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

// Export returns all plans in creation order and all entries, oldest first. The caller must
// not modify the entries: they are shared, which is safe because entries never change.
func (l *Ledger) Export() ([]Plan, []LedgerEntry) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return slices.Clone(l.plans), slices.Clip(l.entries)
}

// Restore fills an empty ledger with exported plans and entries. The totals are computed
// again instead of stored, so they can never disagree with the entries.
func (l *Ledger) Restore(plans []Plan, entries []LedgerEntry) error {
	for _, p := range plans {
		if err := l.AddPlan(p); err != nil {
			return fmt.Errorf("plan %s: %w", p.ID, err)
		}
	}
	for _, e := range entries {
		if err := l.AddEntry(e); err != nil {
			return fmt.Errorf("ledger entry %s: %w", e.ID, err)
		}
	}
	return nil
}

// Export returns the time of the last credit by user ID.
func (p *CreditPolicy) Export() map[string]time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.last)
}

// Restore replaces the recorded credits. Without them, a restart of the panel would let
// everybody use credit again.
func (p *CreditPolicy) Restore(last map[string]time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.last = maps.Clone(last)
}

// Export returns the Telegram IDs that have received a free plan, in ascending order.
func (g *FreePlanGuard) Export() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Sorted(maps.Keys(g.used))
}

// Restore replaces the recorded Telegram IDs.
func (g *FreePlanGuard) Restore(ids []int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.used = make(map[int64]bool, len(ids))
	for _, id := range ids {
		g.used[id] = true
	}
}
