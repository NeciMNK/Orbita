// Package wlrelay watches allowlist relays and manages their DNS records
// (spec/features/allowlist-bypass.md, section 4).
//
// A relay is a stateless layer 4 forwarder: it copies TCP bytes to an exit node and
// holds neither keys nor user data, because TLS and Reality end at the exit. A blocked
// relay is therefore not repaired but replaced: install a new one and point the DNS
// record at it (Cloudflare), and all clients follow without a new subscription.
//
// Data flow: Monitor asks a Source for the relays, probes each of them end to end from
// one or two vantages through a Prober, and decides which relays stay in
// subscriptions. Subscription rendering reads the decision through InService. On every
// change the monitor raises the data version and notifies the operator.
//
// Host health and node status are separate on purpose. A failed probe says that the
// path through a relay is broken, usually because its address is blocked. The exit node
// behind it may serve direct users perfectly well. The monitor therefore has no access
// to nodes at all and cannot change their status.
//
// Hysteresis: three failures in a row make a relay unhealthy, two successes in a row
// make it healthy again. A single lost packet thus changes nothing, and a flapping relay
// does not invalidate the subscription cache every minute.
//
// Circuit breaker: an unhealthy relay is removed from subscriptions only while another
// relay of its pool is proven to work. If all fail, the cause may well be the probe
// itself, and a relay that may be broken is better for users than none. The relay stays
// and the operator receives a critical notification.
//
// Subscription domain: SubDNS is a separate controller for the servers that deliver
// subscriptions. It shares the thresholds above but nothing else; see subdns.go.
//
// Boundaries: the package contains no Prober, because an end-to-end probe needs a
// protocol client. State is kept in memory and rebuilt by probing after a restart.
package wlrelay
