package api

// This file publishes changes of users and payments as webhook events. The store itself
// publishes them, so that an event is sent no matter whether the REST API, the Telegram
// bot or a background job caused the change.

import (
	"context"
	"maps"
	"time"

	"github.com/NeciMNK/orbita/internal/webhooks"
)

// lifecycleInterval is the greatest delay of user.expired and user.traffic_exceeded.
const lifecycleInterval = time.Minute

// EventSink receives events. It is called while the store is locked, which keeps the
// events in order. It must therefore return quickly and never call the store.
type EventSink func(event webhooks.Event, data any)

// announced remembers which states of a user have been published already.
type announced struct {
	expired, limited bool
	// remindedFor is the expiry (Unix time) of which the user was reminded. After an
	// extension it differs from the new expiry, so the next reminder is due again.
	remindedFor int64
}

// OnEvent sets the receiver of all events. Without one they are discarded.
func (s *MemoryStore) OnEvent(sink EventSink) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publish = sink
}

// publishUser sends an event about a user, with extra fields if needed. It requires s.mu
// to be held.
func (s *MemoryStore) publishUser(event webhooks.Event, u *User, extra map[string]any) {
	if s.publish == nil {
		return
	}
	v := s.effective(u)
	// Listed one by one: the VLESS UUID and the subscription token are credentials and
	// must not leave the panel, which a later field of User might also be.
	data := map[string]any{
		"user_id": v.ID, "username": v.Username, "status": v.Status, "expire_at": v.ExpireAt,
		"traffic_limit_bytes": v.TrafficLimitBytes, "traffic_used_bytes": v.TrafficUsedBytes, "is_free_plan": v.IsFreePlan,
	}
	maps.Copy(data, extra)
	s.publish(event, data)
}

// WatchLifecycle does everything that happens by the passing of time or by node reports, so
// that no request could do it, until ctx ends: it publishes user.expired and
// user.traffic_exceeded, starts a new traffic period each month, and moves expired users to
// the free plan if that is enabled.
func (s *MemoryStore) WatchLifecycle(ctx context.Context) {
	ticker := time.NewTicker(lifecycleInterval)
	defer ticker.Stop()
	for {
		s.rollTraffic() // at once, as the month may have changed while the panel was off
		select {
		case <-ticker.C:
			s.announceLifecycle() // before the downgrade, which ends the expired state
			s.sweepExpired()
		case <-ctx.Done():
			return
		}
	}
}

// announceLifecycle publishes each state once. A user who leaves the state, for example
// through an extension, can enter it again later and is then published again. The stored
// status is not changed, because it takes effect at once anyway; see effective.
func (s *MemoryStore) announceLifecycle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.users {
		before, now := s.announced[u.ID], s.lifecycle(u)
		if now.expired && !before.expired {
			s.publishUser(webhooks.EventUserExpired, u, nil)
		}
		if now.limited && !before.limited {
			s.publishUser(webhooks.EventUserTrafficExceeded, u, nil)
		}
		if now != before {
			s.announced[u.ID] = now
			s.MarkDirty() // or a restart would send the events again
		}
	}
}

// lifecycle returns the states that u is in. It requires s.mu to be held.
func (s *MemoryStore) lifecycle(u *User) announced {
	status := s.effective(u).Status
	return announced{expired: status == StatusExpired, limited: status == StatusLimited, remindedFor: s.announced[u.ID].remindedFor}
}
