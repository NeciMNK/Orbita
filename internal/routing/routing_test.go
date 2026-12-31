package routing

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/protocol"
)

// testNodes are healthy nodes; "a1" and "a2" share the country AA.
func testNodes() []Node {
	return []Node{
		{ID: "entry", Name: "Entry", Address: "entry.example.net", CountryCode: "EE", Healthy: true},
		{ID: "a1", Name: "A1", Address: "a1.example.net", CountryCode: "AA", Healthy: true, Load: 0.5},
		{ID: "a2", Name: "A2", Address: "192.0.2.2", CountryCode: "AA", Healthy: true, Load: 0.2},
		{ID: "b1", Name: "B1", Address: "b1.example.net", CountryCode: "BB", Healthy: true},
	}
}

// newState returns a state with service links for all exits of the given one.
func newState(t *testing.T, s State) State {
	t.Helper()
	if s.Nodes == nil {
		s.Nodes = testNodes()
	}
	s.Links = make(map[string]ServiceLink)
	for _, id := range s.Exits() {
		link, err := NewServiceLink(id, nil)
		if err != nil {
			t.Fatal(err)
		}
		s.Links[id] = link
	}
	return s
}

func compile(t *testing.T, s State, nodeID string) NodeConfig {
	t.Helper()
	config, err := Compile(s, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	return config
}

// rules returns each rule as "conditions -> target", which makes the order readable.
func rules(t *testing.T, c NodeConfig) []string {
	t.Helper()
	out := []string{}
	for _, raw := range c.Rules {
		var r struct {
			Type, Network, OutboundTag, BalancerTag string
			InboundTag, User, Domain                []string
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		if r.Type != "field" || r.Network != "tcp,udp" {
			t.Errorf("incomplete rule: %s", raw)
		}
		var conditions []string
		for name, values := range map[string][]string{"in": r.InboundTag, "user": r.User, "domain": r.Domain} {
			if values != nil {
				conditions = append(conditions, name+"="+strings.Join(values, ","))
			}
		}
		slices.Sort(conditions)
		out = append(out, strings.Join(conditions, " ")+" -> "+r.OutboundTag+r.BalancerTag)
	}
	return out
}

func wantRules(t *testing.T, c NodeConfig, want ...string) {
	t.Helper()
	if got := rules(t, c); !slices.Equal(got, want) {
		t.Errorf("got rules\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func outboundTags(t *testing.T, c NodeConfig) []string {
	t.Helper()
	var out []string
	for _, raw := range c.Outbounds {
		var o struct{ Tag string }
		if err := json.Unmarshal(raw, &o); err != nil {
			t.Fatal(err)
		}
		out = append(out, o.Tag)
	}
	return out
}

func TestCompileCascade(t *testing.T) {
	s := newState(t, State{Cascades: []Cascade{{ID: "c", EntryNodeID: "entry", ExitNodeIDs: []string{"b1", "a1"}}}})

	entry := compile(t, s, "entry")
	wantRules(t, entry, " -> cascade")
	want := []string{exitTag("a1"), exitTag("b1")}
	slices.Sort(want)
	if got := outboundTags(t, entry); !slices.Equal(got, want) {
		t.Errorf("got outbounds %v, want %v", got, want)
	}
	var balancer struct {
		Tag, FallbackTag string
		Selector         []string
		Strategy         struct{ Type string }
	}
	if len(entry.Balancers) != 1 || json.Unmarshal(entry.Balancers[0], &balancer) != nil {
		t.Fatalf("unexpected balancers: %s", entry.Balancers)
	}
	if balancer.Tag != "cascade" || balancer.FallbackTag != "block" || balancer.Strategy.Type != "leastPing" ||
		!slices.Equal(balancer.Selector, want) || entry.Observatory == nil {
		t.Errorf("unexpected balancer: %+v", balancer)
	}
	if len(entry.Inbounds) != 0 {
		t.Error("the entry has a service inbound although nobody uses it as exit")
	}

	exit := compile(t, s, "b1")
	wantRules(t, exit, "in=orbita-service -> direct")
	if len(exit.Inbounds) != 1 || len(exit.Outbounds) != 0 {
		t.Fatalf("unexpected exit config: %+v", exit)
	}
	if other := compile(t, s, "a2"); !reflect.DeepEqual(other, NodeConfig{}) {
		t.Errorf("an uninvolved node has routing: %+v", other)
	}
}

// TestServiceLink checks that both ends of a link fit together and that the inbound is
// accepted by the driver that renders it.
func TestServiceLink(t *testing.T) {
	s := newState(t, State{Cascades: []Cascade{{EntryNodeID: "entry", ExitNodeIDs: []string{"b1"}}}})
	link := s.Links["b1"]
	in := compile(t, s, "b1").Inbounds[0]
	server, err := protocol.NewVLESS().RenderServerConfig(in.Inbound, in.Users)
	if err != nil {
		t.Fatalf("the driver refuses the service inbound: %v", err)
	}
	if !bytes.Contains(server, []byte(link.PrivateKey)) || !bytes.Contains(server, []byte(link.UUID)) {
		t.Errorf("unexpected server config: %s", server)
	}

	entry := compile(t, s, "entry")
	wantRules(t, entry, " -> "+exitTag("b1")) // one exit needs no balancer
	client := string(entry.Outbounds[0])
	for _, part := range []string{`"address":"b1.example.net"`, `"port":42443`, link.PublicKey, link.ShortID, link.UUID, link.ServerName} {
		if !strings.Contains(client, part) {
			t.Errorf("the outbound lacks %q: %s", part, client)
		}
	}
	if strings.Contains(client, link.PrivateKey) {
		t.Error("the entry receives the private key of the exit")
	}
	public, err := json.Marshal(link)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(public), link.PrivateKey) || strings.Contains(string(public), link.UUID) {
		t.Errorf("the metadata contains credentials: %s", public)
	}
	moved, err := NewServiceLink("b1", []int{DefaultServicePort, DefaultServicePort + 1})
	if err != nil || moved.Port != DefaultServicePort+2 || moved.PrivateKey == link.PrivateKey {
		t.Errorf("unexpected link: %+v, %v", moved, err)
	}
}

func TestCompileIsDeterministic(t *testing.T) {
	s := newState(t, State{
		Cascades: []Cascade{
			{EntryNodeID: "entry", ExitNodeIDs: []string{"a1", "b1"}}, {EntryNodeID: "a2", ExitNodeIDs: []string{"b1"}},
		},
		FixedExits:   []FixedExit{{SquadID: "s", ExitNodeID: "a1"}, {UserID: "u1", ExitNodeID: "b1"}, {UserID: "u0", ExitNodeID: "a2"}},
		SquadMembers: map[string][]string{"s": {"x", "y"}},
	})
	first := compile(t, s, "entry")
	shuffled := s
	shuffled.Nodes = slices.Clone(s.Nodes)
	slices.Reverse(shuffled.Nodes)
	shuffled.Cascades = []Cascade{s.Cascades[1], {EntryNodeID: "entry", ExitNodeIDs: []string{"b1", "a1"}}}
	shuffled.FixedExits = slices.Clone(s.FixedExits)
	slices.Reverse(shuffled.FixedExits)
	shuffled.SquadMembers = map[string][]string{"s": {"y", "x"}}
	if second := compile(t, shuffled, "entry"); !reflect.DeepEqual(first, second) {
		t.Errorf("the order of the input changes the config:\n%+v\n%+v", first, second)
	}
}

func TestCompileMutualCascades(t *testing.T) {
	s := newState(t, State{Cascades: []Cascade{
		{EntryNodeID: "a1", ExitNodeIDs: []string{"b1"}}, {EntryNodeID: "b1", ExitNodeIDs: []string{"a1"}},
	}})
	// The first rule ends the journey of traffic from the other node: no loop.
	wantRules(t, compile(t, s, "a1"), "in=orbita-service -> direct", " -> "+exitTag("b1"))
	wantRules(t, compile(t, s, "b1"), "in=orbita-service -> direct", " -> "+exitTag("a1"))
}

func TestCompileFixedExits(t *testing.T) {
	s := newState(t, State{
		Cascades: []Cascade{{EntryNodeID: "entry", ExitNodeIDs: []string{"a1"}}},
		FixedExits: []FixedExit{
			{SquadID: "squad", ExitNodeID: "a1"}, {SquadID: "empty", ExitNodeID: "a1"}, {UserID: "alice", ExitNodeID: "b1"},
		},
		SquadMembers: map[string][]string{"squad": {"carol", "alice"}, "empty": {}},
	})
	// The personal pin of alice precedes that of the squad, and the empty squad must not
	// produce a rule, which would match everybody.
	wantRules(t, compile(t, s, "entry"),
		"user=alice -> "+exitTag("b1"), "user=alice,carol -> "+exitTag("a1"), " -> "+exitTag("a1"))
	// Pins also work on nodes without a cascade, and on the exit itself.
	wantRules(t, compile(t, s, "b1"),
		"in=orbita-service -> direct", "user=alice -> direct", "user=alice,carol -> "+exitTag("a1"))
}

func TestCompileFailsClosed(t *testing.T) {
	s := newState(t, State{
		Cascades:   []Cascade{{EntryNodeID: "entry", ExitNodeIDs: []string{"a1"}}},
		FixedExits: []FixedExit{{UserID: "alice", ExitNodeID: "b1"}},
	})
	s.Links = nil
	wantRules(t, compile(t, s, "entry"), "user=alice -> block", " -> block")
}

func TestValidateCascadeAndFixedExit(t *testing.T) {
	nodes := append(testNodes(), Node{ID: "bare", Name: "Bare"})
	if err := (Cascade{EntryNodeID: "bare", ExitNodeIDs: []string{"a1", "b1"}}).Validate(nodes); err != nil {
		t.Errorf("valid cascade refused: %v", err)
	}
	for name, c := range map[string]Cascade{
		"unknown entry": {EntryNodeID: "x", ExitNodeIDs: []string{"a1"}}, "no exits": {EntryNodeID: "entry"},
		"unknown exit": {EntryNodeID: "entry", ExitNodeIDs: []string{"x"}}, "itself": {EntryNodeID: "a1", ExitNodeIDs: []string{"a1"}},
		"twice": {EntryNodeID: "entry", ExitNodeIDs: []string{"a1", "a1"}}, "no address": {EntryNodeID: "entry", ExitNodeIDs: []string{"bare"}},
	} {
		if c.Validate(nodes) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := (FixedExit{UserID: "u", ExitNodeID: "a1"}).Validate(nodes); err != nil {
		t.Errorf("valid fixed exit refused: %v", err)
	}
	for _, f := range []FixedExit{
		{ExitNodeID: "a1"}, {UserID: "u", SquadID: "s", ExitNodeID: "a1"}, {UserID: "u"}, {SquadID: "s", ExitNodeID: "bare"},
	} {
		if f.Validate(nodes) == nil {
			t.Errorf("%+v: accepted", f)
		}
	}
}

func aiConfig() AIDomainConfig {
	return AIDomainConfig{Enabled: true, Domains: []string{"claude.ai", "openai.com"}, PrimaryCountry: "AA", FallbackNodeIDs: []string{"b1"}}
}

func TestCompileAIDomains(t *testing.T) {
	s := newState(t, State{AI: aiConfig(), ActiveAIExit: "a2", Cascades: []Cascade{{EntryNodeID: "entry", ExitNodeIDs: []string{"b1"}}}})
	if got := s.Exits(); !slices.Equal(got, []string{"a1", "a2", "b1"}) {
		t.Errorf("not every candidate is prepared as exit: %v", got)
	}
	const ai = "domain=domain:claude.ai,domain:openai.com -> "
	wantRules(t, compile(t, s, "entry"), ai+exitTag("a2"), " -> "+exitTag("b1"))
	wantRules(t, compile(t, s, "a2"), "in=orbita-service -> direct", ai+"direct")

	s.ActiveAIExit = "b1" // after a failover
	wantRules(t, compile(t, s, "entry"), ai+exitTag("b1"), " -> "+exitTag("b1"))
	s.AI.Enabled = false
	wantRules(t, compile(t, s, "entry"), " -> "+exitTag("b1"))
}

func TestNormalizeAIDomains(t *testing.T) {
	nodes := testNodes()
	got, err := AIDomainConfig{
		Enabled: true, Domains: []string{" OpenAI.com", "claude.ai", "openai.com"}, PrimaryCountry: "aa",
	}.Normalize(nodes)
	if err != nil || !slices.Equal(got.Domains, []string{"claude.ai", "openai.com"}) || got.PrimaryCountry != "AA" || got.FallbackNodeIDs == nil {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := (AIDomainConfig{Domains: DefaultAIDomains()}).Normalize(nil); err != nil {
		t.Errorf("the defaults are invalid: %v", err)
	}
	for name, change := range map[string]func(*AIDomainConfig){
		"no domains": func(c *AIDomainConfig) { c.Domains = nil }, "pattern": func(c *AIDomainConfig) { c.Domains = []string{"regexp:.*"} },
		"ip": func(c *AIDomainConfig) { c.Domains = []string{"1.2.3.4"} }, "no primary": func(c *AIDomainConfig) { c.PrimaryCountry = "" },
		"both": func(c *AIDomainConfig) { c.PrimaryNodeID = "a1" }, "empty country": func(c *AIDomainConfig) { c.PrimaryCountry = "ZZ" },
		"bad country": func(c *AIDomainConfig) { c.PrimaryCountry = "AAA" }, "unknown fallback": func(c *AIDomainConfig) { c.FallbackNodeIDs = []string{"x"} },
		"double fallback": func(c *AIDomainConfig) { c.FallbackNodeIDs = []string{"b1", "b1"} },
	} {
		c := aiConfig()
		change(&c)
		if _, err := c.Normalize(nodes); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// clock is a settable time source.
type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newClock() *clock { return &clock{time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)} }

// fakeNotifier records events and fails while err is set.
type fakeNotifier struct {
	events []string
	err    error
}

func (f *fakeNotifier) Notify(_ context.Context, n ports.Notification) error {
	if f.err != nil {
		return f.err
	}
	f.events = append(f.events, n.Event+"/"+string(n.Severity))
	return nil
}

func TestAIFailover(t *testing.T) {
	notifier, clock := &fakeNotifier{}, newClock()
	f := NewAIFailover(notifier, slog.New(slog.NewTextHandler(io.Discard, nil)))
	f.now = clock.now
	config, nodes := aiConfig(), testNodes()
	setHealthy := func(id string, healthy bool) { findNode(nodes, id).Healthy = healthy }
	// step evaluates and checks the exit and the events sent.
	step := func(name, want string, events ...string) {
		t.Helper()
		notifier.events = nil
		got := f.Evaluate(config, nodes)
		f.Deliver(context.Background())
		if got != want || f.Active() != want || !slices.Equal(notifier.events, events) {
			t.Errorf("%s: got exit %q and events %v, want %q and %v", name, got, notifier.events, want, events)
		}
	}

	step("least loaded primary", "a2")
	findNode(nodes, "a2").Load = 0.9
	step("load alone does not move AI traffic", "a2")
	setHealthy("a2", false)
	step("other primary", "a1", "ai_outage/warning")
	setHealthy("a1", false)
	step("fallback", "b1", "ai_outage/warning")
	step("no repetition", "b1")
	setHealthy("b1", false)
	step("nothing left, fail closed", "b1", "ai_outage/critical")
	setHealthy("b1", true)
	step("fallback recovers", "b1", "ai_outage/warning")

	setHealthy("a1", true)
	step("failback waits", "b1")
	clock.advance(AIFailbackDelay - time.Second)
	step("failback still waits", "b1")
	setHealthy("a1", false)
	step("the primary flaps", "b1")
	setHealthy("a1", true)
	step("the delay starts again", "b1")
	clock.advance(AIFailbackDelay)
	step("failback", "a1", "ai_recovered/info")

	f.ReportOutage("a1")
	step("reported outage of a healthy node", "b1", "ai_outage/warning")
	clock.advance(AIOutageCooldown)
	step("the cooldown ended, the delay starts", "b1")
	clock.advance(AIFailbackDelay)
	step("back after a report", "a1", "ai_recovered/info")

	config.PrimaryCountry, config.PrimaryNodeID = "", "b1"
	config.FallbackNodeIDs = []string{"a1"}
	step("a configuration change is no outage", "b1")
	config.Enabled = false
	step("off", "")
}

func TestAIFailoverRetriesNotification(t *testing.T) {
	notifier := &fakeNotifier{err: errors.New("unreachable")}
	f := NewAIFailover(notifier, slog.New(slog.NewTextHandler(io.Discard, nil)))
	nodes := testNodes()
	f.Evaluate(aiConfig(), nodes)
	findNode(nodes, "a2").Healthy = false
	f.Evaluate(aiConfig(), nodes)
	f.Deliver(context.Background())
	notifier.err = nil
	f.Deliver(context.Background())
	f.Deliver(context.Background())
	if !slices.Equal(notifier.events, []string{"ai_outage/warning"}) {
		t.Errorf("got %v, want one event", notifier.events)
	}
}

func TestStickyBalancer(t *testing.T) {
	b, clock, nodes := NewStickyBalancer(), newClock(), testNodes()
	b.now = clock.now
	pick := func(name, user, country, want string) {
		t.Helper()
		if got, ok := b.Pick(user, country, nodes); got != want || ok != (want != "") {
			t.Errorf("%s: got %q, %v, want %q", name, got, ok, want)
		}
	}
	setLoads := func(a1, a2 float64) { findNode(nodes, "a1").Load, findNode(nodes, "a2").Load = a1, a2 }

	pick("least loaded", "u", "aa", "a2")
	setLoads(0.1, 0.9)
	clock.advance(14 * time.Minute)
	pick("pinned despite the load", "u", "AA", "a2")
	clock.advance(14 * time.Minute)
	pick("activity extended the pin", "u", "AA", "a2")
	pick("another user", "v", "AA", "a1")
	pick("another country", "u", "BB", "b1")
	clock.advance(StickyTTL)
	pick("expired", "u", "AA", "a1")

	setLoads(0.9, 0.1)
	pick("pinned again", "u", "AA", "a1")
	b.SelectManually("u")
	pick("manual selection resets", "u", "AA", "a2")

	findNode(nodes, "a2").Healthy = false
	pick("unhealthy exit", "u", "AA", "a1")
	findNode(nodes, "a1").Healthy = false
	pick("no healthy exit", "u", "AA", "")
	pick("unknown country", "u", "ZZ", "")
	pick("empty country", "u", "", "")
}

func TestStickyBalancerSpreadsAndForgets(t *testing.T) {
	b, clock, nodes := NewStickyBalancer(), newClock(), testNodes()
	b.now = clock.now
	findNode(nodes, "a1").Load = 0.2 // like a2
	counts := make(map[string]int)
	for i := range 10 {
		exit, _ := b.Pick(fmt.Sprint(i), "AA", nodes)
		counts[exit]++
	}
	if counts["a1"] != 5 || counts["a2"] != 5 {
		t.Errorf("equally loaded exits got %v", counts)
	}
	clock.advance(StickyTTL)
	b.Pick("new", "BB", nodes)
	if len(b.pins) != 1 || len(b.perExit) != 1 {
		t.Errorf("expired pins remain: %v, %v", b.pins, b.perExit)
	}
}

func TestStickyBalancerConcurrent(t *testing.T) {
	b, nodes := NewStickyBalancer(), testNodes()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			user := fmt.Sprint(i % 4)
			for range 100 {
				if _, ok := b.Pick(user, "AA", nodes); !ok {
					t.Error("no exit")
				}
				if i%5 == 0 {
					b.SelectManually(user)
				}
			}
		}()
	}
	wg.Wait()
	total := 0
	for _, n := range b.perExit {
		total += n
	}
	if total != len(b.pins) {
		t.Errorf("counted %d pins, have %d", total, len(b.pins))
	}
}

func warpConfig(t *testing.T, mode WarpMode, domains ...string) WarpConfig {
	t.Helper()
	config, err := WarpConfig{
		Enabled: true, Mode: mode, Domains: domains, PrivateKey: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)),
	}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func TestCompileWarp(t *testing.T) {
	all := compile(t, newState(t, State{Warp: map[string]WarpConfig{"entry": warpConfig(t, WarpAll)}}), "entry")
	wantRules(t, all, " -> warp")
	var out struct {
		Protocol string
		Settings struct {
			SecretKey, DomainStrategy string
			Address                   []string
			Peers                     []struct{ PublicKey, Endpoint string }
		}
	}
	if err := json.Unmarshal(all.Outbounds[0], &out); err != nil {
		t.Fatal(err)
	}
	if out.Protocol != "wireguard" || out.Settings.SecretKey == "" || out.Settings.DomainStrategy != "ForceIPv4" ||
		len(out.Settings.Address) != 1 || len(out.Settings.Peers) != 1 || out.Settings.Peers[0].Endpoint == "" {
		t.Errorf("unexpected outbound: %s", all.Outbounds[0])
	}

	domains := State{Warp: map[string]WarpConfig{"entry": warpConfig(t, WarpDomains, "Example.com", "example.org")}}
	wantRules(t, compile(t, newState(t, domains), "entry"), "domain=domain:example.com,domain:example.org -> warp")

	disabled := warpConfig(t, WarpAll)
	disabled.Enabled = false
	if c := compile(t, newState(t, State{Warp: map[string]WarpConfig{"entry": disabled}}), "entry"); !reflect.DeepEqual(c, NodeConfig{}) {
		t.Errorf("disabled WARP has an effect: %+v", c)
	}
}

func TestCompileWarpWithOtherRouting(t *testing.T) {
	const ai = "domain=domain:claude.ai,domain:openai.com -> "
	s := newState(t, State{
		Cascades: []Cascade{{EntryNodeID: "entry", ExitNodeIDs: []string{"b1"}}},
		AI:       aiConfig(), ActiveAIExit: "a1",
		Warp: map[string]WarpConfig{
			"entry": warpConfig(t, WarpDomains, "example.com"), "b1": warpConfig(t, WarpDomains, "example.com"), "a1": warpConfig(t, WarpAll),
		},
	})
	wantRules(t, compile(t, s, "entry"), ai+exitTag("a1"), "domain=domain:example.com -> warp", " -> "+exitTag("b1"))
	// The WARP of an exit also applies to traffic from other nodes.
	wantRules(t, compile(t, s, "b1"),
		"domain=domain:example.com in=orbita-service -> warp", "in=orbita-service -> direct",
		ai+exitTag("a1"), "domain=domain:example.com -> warp")
	wantRules(t, compile(t, s, "a1"), "in=orbita-service -> warp", ai+"warp", " -> warp")
}

func TestNormalizeWarp(t *testing.T) {
	if c, err := (WarpConfig{}).Normalize(); err != nil || c.Mode != WarpAll || c.Domains == nil || c.Reserved == nil {
		t.Errorf("the defaults are invalid: %+v, %v", c, err)
	}
	for name, change := range map[string]func(*WarpConfig){
		"mode": func(c *WarpConfig) { c.Mode = "some" }, "no domains": func(c *WarpConfig) { c.Mode = WarpDomains },
		"no key": func(c *WarpConfig) { c.PrivateKey = "" }, "bad key": func(c *WarpConfig) { c.PrivateKey = "secret-value" },
		"peer key": func(c *WarpConfig) { c.PeerPublicKey = "x" }, "endpoint": func(c *WarpConfig) { c.Endpoint = "example.com" },
		"port": func(c *WarpConfig) { c.Endpoint = "example.com:0" }, "address": func(c *WarpConfig) { c.Addresses = []string{"1.2.3.4"} },
		"reserved": func(c *WarpConfig) { c.Reserved = []int{1, 2} }, "byte": func(c *WarpConfig) { c.Reserved = []int{1, 2, 256} },
		"mtu": func(c *WarpConfig) { c.MTU = 9000 },
	} {
		c := warpConfig(t, WarpAll)
		change(&c)
		if _, err := c.Normalize(); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "secret-value") {
			t.Errorf("%s: the error contains the key: %v", name, err)
		}
	}
}
