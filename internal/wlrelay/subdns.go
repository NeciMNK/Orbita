package wlrelay

// This file switches the subscription domain between masters and edge nodes.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	// EventSubDNSEdge is sent when the domain moves to the edge nodes.
	EventSubDNSEdge = "sub_dns.edge"
	// EventSubDNSMaster is sent when it is back at the masters.
	EventSubDNSMaster = "sub_dns.master"

	// subProbeTimeout limits the check of one server.
	subProbeTimeout = 5 * time.Second
	// subDNSTimeout limits all calls of one update together. The HTTP client has a timeout
	// per call as well, but an update consists of several, and the next round must not wait.
	subDNSTimeout = 20 * time.Second
	// subDNSRefresh is how often an unchanged state is compared with the provider, which
	// repairs changes made by others.
	subDNSRefresh = 10 * time.Minute
)

// RecordSetter replaces all addresses of a name. *Cloudflare implements it.
type RecordSetter interface {
	ReplaceARecords(ctx context.Context, zoneID, name string, ips []netip.Addr) error
}

var _ RecordSetter = (*Cloudflare)(nil)

// SubProber checks whether a server delivers subscriptions under the domain. It must return
// when ctx ends and be safe for concurrent use.
type SubProber interface {
	ProbeSub(ctx context.Context, domain string, ip netip.Addr) error
}

// SubDNSOptions configures a SubDNS.
type SubDNSOptions struct {
	Domain  string // of the subscriptions
	ZoneID  string
	Masters []netip.Addr
	// Edges are used only while no master works: they serve copies, which can be outdated.
	Edges    []netip.Addr
	DNS      RecordSetter
	Prober   SubProber      // nil selects an HTTPS request
	Notifier ports.Notifier // optional
	Logger   *slog.Logger   // defaults to slog.Default()
	Interval time.Duration  // defaults to DefaultInterval
}

// subServer is the health of one server, with the hysteresis of HostHealth.
type subServer struct {
	ip     netip.Addr
	health HostHealth
}

// SubDNS keeps the A records of the subscription domain at the healthy masters and moves them
// to the healthy edge nodes only when all masters have failed.
//
// It must run where it survives an outage of the masters, normally on an edge node, and in
// one place only: two instances with different views would overwrite each other.
//
// State transitions: masters -> edges when the last master has failed FailureThreshold times
// in a row and an edge node works; edges -> masters as soon as one master has succeeded
// SuccessThreshold times. If nothing works, the records stay as they are: the cause is
// probably the connection of this machine.
type SubDNS struct {
	opts SubDNSOptions
	now  func() time.Time

	// round is held for a whole round including network access and guards the fields below.
	round     sync.Mutex
	masters   []*subServer
	edges     []*subServer
	applied   []netip.Addr // confirmed by the provider; nil before the first update
	appliedAt time.Time
	atEdge    bool
	// unsent is the announcement of the last move until it is delivered.
	unsent *ports.Notification
}

// NewSubDNS validates the options and returns a controller that has not contacted anything.
func NewSubDNS(opts SubDNSOptions) (*SubDNS, error) {
	switch {
	case opts.DNS == nil:
		return nil, errors.New("wlrelay: a DNS provider is required")
	case !protocol.IsFQDN(opts.Domain):
		return nil, errors.New("wlrelay: the subscription domain must be a fully qualified domain name")
	case !cloudflareIDPattern.MatchString(opts.ZoneID):
		return nil, errors.New("wlrelay: the zone ID must be 32 lower-case hexadecimal digits")
	case len(opts.Masters) == 0 || len(opts.Edges) == 0:
		return nil, errors.New("wlrelay: DNS failover needs at least one master and one edge node")
	}
	c := &SubDNS{now: time.Now}
	seen := make(map[netip.Addr]bool)
	for i, ip := range slices.Concat(opts.Masters, opts.Edges) {
		if err := checkPublicIPv4(ip); err != nil {
			return nil, fmt.Errorf("wlrelay: address %s %w", ip, err)
		}
		if seen[ip] {
			return nil, fmt.Errorf("wlrelay: address %s is listed twice", ip)
		}
		seen[ip] = true
		// Masters count as healthy until proven otherwise, or a restart of this process would
		// move the domain. Edge nodes must prove first that they work.
		if i < len(opts.Masters) {
			c.masters = append(c.masters, &subServer{ip: ip, health: HostHealth{IsHealthy: true}})
		} else {
			c.edges = append(c.edges, &subServer{ip: ip})
		}
	}
	if opts.Prober == nil {
		opts.Prober = httpsSubProber{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Interval <= 0 {
		opts.Interval = DefaultInterval
	}
	c.opts = opts
	return c, nil
}

// Run performs a round at once and then one per interval until ctx ends.
func (c *SubDNS) Run(ctx context.Context) {
	ticker := time.NewTicker(c.opts.Interval)
	defer ticker.Stop()
	for {
		c.RunOnce(ctx)
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// RunOnce probes all servers and updates the records if needed. A failed update is repeated
// by the next round.
func (c *SubDNS) RunOnce(ctx context.Context) {
	c.round.Lock()
	defer c.round.Unlock()
	c.probe(ctx)
	if ctx.Err() != nil {
		return // probes cut off by the shutdown prove nothing
	}
	target, atEdge := c.target()
	now := c.now()
	if len(target) > 0 && (!slices.Equal(target, c.applied) || now.Sub(c.appliedAt) >= subDNSRefresh) {
		updateCtx, cancel := context.WithTimeout(ctx, subDNSTimeout)
		err := c.opts.DNS.ReplaceARecords(updateCtx, c.opts.ZoneID, c.opts.Domain, target)
		cancel()
		if err != nil {
			c.opts.Logger.Error("update the subscription domain, will retry", "error", err)
			return
		}
		c.applied, c.appliedAt = target, now
		if atEdge != c.atEdge {
			c.atEdge = atEdge
			c.unsent = c.moved(now)
		}
	}
	c.deliver(ctx)
}

// probe checks all servers at once, so a round takes as long as the slowest of them.
func (c *SubDNS) probe(ctx context.Context) {
	servers := slices.Concat(c.masters, c.edges)
	results := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			probeCtx, cancel := context.WithTimeout(ctx, subProbeTimeout)
			defer cancel()
			results[i] = c.opts.Prober.ProbeSub(probeCtx, c.opts.Domain, s.ip)
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	for i, s := range servers {
		s.health.record(0, results[i], c.now().UTC())
	}
}

// target returns the addresses that the domain should have, or none to leave it as it is.
func (c *SubDNS) target() (ips []netip.Addr, atEdge bool) {
	healthy := func(servers []*subServer) (out []netip.Addr) {
		for _, s := range servers {
			if s.health.IsHealthy {
				out = append(out, s.ip)
			}
		}
		return out
	}
	if ips = healthy(c.masters); len(ips) > 0 {
		return ips, false
	}
	return healthy(c.edges), true
}

// moved describes the last move.
func (c *SubDNS) moved(now time.Time) *ports.Notification {
	if c.atEdge {
		return &ports.Notification{
			Event: EventSubDNSEdge, Severity: ports.SeverityCritical, At: now.UTC(),
			Message: "No master delivers subscriptions. The subscription domain now points to the edge nodes, which serve the last known configurations.",
		}
	}
	return &ports.Notification{
		Event: EventSubDNSMaster, Severity: ports.SeverityInfo, At: now.UTC(),
		Message: "A master delivers subscriptions again. The subscription domain is back at the masters.",
	}
}

// deliver logs and sends the pending announcement. After a failure it stays pending.
func (c *SubDNS) deliver(ctx context.Context) {
	if c.unsent == nil {
		return
	}
	c.opts.Logger.Warn(c.unsent.Message, "event", c.unsent.Event)
	if c.opts.Notifier != nil {
		if err := c.opts.Notifier.Notify(ctx, *c.unsent); err != nil {
			c.opts.Logger.Error("deliver notification, will retry", "event", c.unsent.Event, "error", err)
			return
		}
	}
	c.unsent = nil
}

// httpsSubProber requests a path that no subscription server has. Any answer below 500
// proves that DNS name, certificate and server work together; a proxy whose backend is dead
// answers 502.
type httpsSubProber struct{}

// ProbeSub implements SubProber.
func (httpsSubProber) ProbeSub(ctx context.Context, domain string, ip netip.Addr) error {
	dialer := &net.Dialer{Timeout: subProbeTimeout}
	client := &http.Client{
		Timeout: subProbeTimeout,
		Transport: &http.Transport{
			// Connect to the given server instead of the one that the domain points to now.
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, netip.AddrPortFrom(ip, 443).String())
			},
			TLSHandshakeTimeout: subProbeTimeout,
			DisableKeepAlives:   true, // a reused connection would not notice a broken listener
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+domain+"/", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 500 {
		return fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	return nil
}
