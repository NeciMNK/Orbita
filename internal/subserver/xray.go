package subserver

import (
	"encoding/json"
	"slices"
	"strconv"

	"github.com/NeciMNK/orbita/internal/routingpreset"
)

// xrayProfile is one complete Xray client config. Clients such as Happ and v2rayNG
// import a JSON array of them and show each under its remarks.
type xrayProfile struct {
	Remarks          string            `json:"remarks"`
	Log              map[string]string `json:"log"`
	Inbounds         []any             `json:"inbounds"`
	Outbounds        []map[string]any  `json:"outbounds"`
	Routing          xrayRouting       `json:"routing"`
	BurstObservatory *burstObservatory `json:"burstObservatory,omitempty"`
}

type xrayRouting struct {
	DomainStrategy string                   `json:"domainStrategy"`
	Rules          []routingpreset.XrayRule `json:"rules"`
	Balancers      []xrayBalancer           `json:"balancers,omitempty"`
}

type xrayBalancer struct {
	Tag         string       `json:"tag"`
	Selector    []string     `json:"selector"` // tag prefixes
	FallbackTag string       `json:"fallbackTag"`
	Strategy    xrayStrategy `json:"strategy"`
}

type xrayStrategy struct {
	Type     string             `json:"type"`
	Settings *leastLoadSettings `json:"settings,omitempty"`
}

type leastLoadSettings struct {
	Expected  int        `json:"expected"`
	MaxRTT    string     `json:"maxRTT"`
	Tolerance float64    `json:"tolerance"`
	Costs     []loadCost `json:"costs"`
}

type loadCost struct {
	Regexp bool    `json:"regexp"`
	Match  string  `json:"match"`
	Value  float64 `json:"value"`
}

type burstObservatory struct {
	SubjectSelector []string   `json:"subjectSelector"`
	PingConfig      pingConfig `json:"pingConfig"`
}

type pingConfig struct {
	Destination string `json:"destination"`
	Interval    string `json:"interval"`
	Sampling    int    `json:"sampling"`
	Timeout     string `json:"timeout"`
}

// xrayInbounds are the local proxies of the client. They listen on loopback only,
// or everybody in the same network could use the subscription.
func xrayInbounds() []any {
	// Sniffing recovers the domain names and the BitTorrent protocol that the routing
	// rules match. routeOnly keeps the original destination for the connection.
	sniffing := map[string]any{"enabled": true, "destOverride": []string{"http", "tls", "quic"}, "routeOnly": true}
	return []any{
		map[string]any{
			"tag": "socks-in", "listen": "127.0.0.1", "port": 10808, "protocol": "socks",
			"settings": map[string]any{"auth": "noauth", "udp": true}, "sniffing": sniffing,
		},
		map[string]any{
			"tag": "http-in", "listen": "127.0.0.1", "port": 10809, "protocol": "http", "sniffing": sniffing,
		},
	}
}

// newXrayProfile assembles a config that sends its traffic to target, a balancer if
// one is given and an outbound otherwise.
func newXrayProfile(
	remarks string, preset routingpreset.Preset, proxies []map[string]any, target string, balancer *xrayBalancer,
) xrayProfile {
	profile := xrayProfile{
		Remarks:  remarks,
		Log:      map[string]string{"loglevel": "warning"},
		Inbounds: xrayInbounds(),
		Outbounds: append(proxies,
			map[string]any{"tag": routingpreset.TagDirect, "protocol": "freedom"},
			map[string]any{"tag": routingpreset.TagBlock, "protocol": "blackhole"},
		),
		Routing: xrayRouting{
			// "AsIs" never resolves names on the client, so visited sites do not leak
			// to the local DNS resolver.
			DomainStrategy: "AsIs",
			Rules:          routingpreset.ToXrayRules(preset, target, balancer != nil),
		},
	}
	if balancer != nil {
		profile.Routing.Balancers = []xrayBalancer{*balancer}
	}
	return profile
}

// autoProfile balances over the direct hosts of plan.auto. Relays are excluded, because in
// normal conditions no traffic should pass through them. It needs no entry node or cascade:
// the client itself measures the exits.
func autoProfile(p plan) xrayProfile {
	auto := p.auto()
	proxies := make([]map[string]any, 0, len(auto)+2)
	for _, n := range auto {
		proxies = append(proxies, n.xrayOutbound(n.tag()))
	}
	profile := newXrayProfile(autoName(auto), p.preset, proxies, autoBalancerTag, &xrayBalancer{
		Tag: autoBalancerTag, Selector: []string{directPrefix},
		// Used until the first probes are done. The first host is the winner of the
		// weighted shuffle, which spreads users over the hosts.
		FallbackTag: auto[0].tag(),
		Strategy:    xrayStrategy{Type: "leastPing"},
	})
	profile.BurstObservatory = &burstObservatory{
		SubjectSelector: []string{directPrefix},
		PingConfig:      pingConfig{Destination: probeURL, Interval: "3m", Sampling: 1, Timeout: "5s"},
	}
	if pinned := p.aiPinned(); len(pinned) > 0 {
		addAIPin(&profile, pinned, p.aiDomains, auto[0].tag())
	}
	return profile
}

// addAIPin sends the AI domains to the pinned hosts and leaves the rest to the balancer of
// the profile. The hosts get outbounds of their own, because the prefix of the others would
// make them part of the general balancer. While no pinned host answers, fallbackTag carries
// the traffic: the nodes apply the pin as well, so it still leaves at the pinned exit.
func addAIPin(profile *xrayProfile, pinned []*node, domains []string, fallbackTag string) {
	for _, n := range pinned {
		profile.Outbounds = append(profile.Outbounds, n.xrayOutbound(aiPrefix+n.slug))
	}
	matchers := make([]string, len(domains))
	for i, domain := range domains {
		matchers[i] = "domain:" + domain
	}
	// Before the final rule but after those of the preset, which may keep a domain off the
	// tunnel or refuse QUIC.
	rules := profile.Routing.Rules
	profile.Routing.Rules = slices.Insert(rules, len(rules)-1,
		routingpreset.XrayRule{Type: "field", Domain: matchers, BalancerTag: aiBalancerTag})
	profile.Routing.Balancers = append(profile.Routing.Balancers, xrayBalancer{
		Tag: aiBalancerTag, Selector: []string{aiPrefix}, FallbackTag: fallbackTag, Strategy: xrayStrategy{Type: "leastPing"},
	})
	profile.BurstObservatory.SubjectSelector = append(profile.BurstObservatory.SubjectSelector, aiPrefix)
}

// relayName returns the profile name of a relay. Generated names already tell what it is.
func relayName(relay *node) string {
	if relay.named {
		return relay.remark
	}
	return wlBalancerTag + " " + relay.remark
}

// failoverStrategy selects the best direct host and, only while none answers, the best relay.
// The cost does not exclude relays: it makes their measured load count 10 times, the square
// root of the cost, so that practically any reachable direct host wins.
func failoverStrategy() xrayStrategy {
	return xrayStrategy{Type: "leastLoad", Settings: &leastLoadSettings{
		Expected: 1, MaxRTT: "3s", Tolerance: 0.2,
		Costs: []loadCost{{Regexp: true, Match: "^" + relayPrefix, Value: 100}},
	}}
}

// failoverObservatory probes often, because its interval is the time that users wait for the
// failover when filtering sets in.
func failoverObservatory(subjects []string) *burstObservatory {
	return &burstObservatory{
		SubjectSelector: subjects,
		PingConfig:      pingConfig{Destination: probeURL, Interval: "20s", Sampling: 2, Timeout: "4s"},
	}
}

// tierCosts ranks the tiers of a profile that has transit relays. Xray sorts hosts by the
// deviation of their round-trip time times the square root of the cost, and reads a cost of 0
// as 1. Using 0 / 100 / 10000 gives each tier a 10x preference over the next tier (transit 1x,
// direct 10x, allowlist relay 100x), matching failoverStrategy's 10x separation.
func tierCosts(p plan) []loadCost {
	costs := []loadCost{{Regexp: true, Match: "^" + transitPrefix, Value: 0}}
	if len(p.directs) > 0 {
		costs = append(costs, loadCost{Regexp: true, Match: "^" + directPrefix, Value: 100})
	}
	if len(p.relays) > 0 {
		costs = append(costs, loadCost{Regexp: true, Match: "^" + relayPrefix, Value: 10000})
	}
	return costs
}

// smartProfile balances over the hosts of all tiers at once, so that one profile survives the
// failure of any of them. State transitions on the client: transit relays carry the traffic
// while one answers, then the direct hosts, and the allowlist relays once filtering blocks all
// others; when a better tier answers again, traffic returns to it. At least two tiers must
// have a host.
//
// Pins are left to the nodes, which apply them wherever a user enters. A client-side rule for
// them would need a fallback of its own and could keep traffic on a blocked host.
func smartProfile(p plan) xrayProfile {
	proxies := make([]map[string]any, 0, len(p.transits)+len(p.directs)+len(p.relays)+2)
	var selector []string
	for _, tier := range []struct {
		prefix string
		nodes  []*node
	}{{transitPrefix, p.transits}, {directPrefix, p.directs}, {relayPrefix, p.relays}} {
		if len(tier.nodes) > 0 {
			selector = append(selector, tier.prefix)
		}
		for _, n := range tier.nodes {
			proxies = append(proxies, n.xrayOutbound(n.tag()))
		}
	}
	strategy := failoverStrategy()
	if len(p.transits) > 0 {
		// Without transit relays direct hosts stay free of cost. A cost of 50 would shrink
		// their lead over the expensive allowlist relays from 10 times to 1.4 times.
		strategy.Settings.Costs = tierCosts(p)
	}
	// The fallback is used while no probe has succeeded. An allowlist relay is the path most
	// likely to work then; without one, start with the preferred tier.
	tag, fallback := smartBalancerTag, p.transits
	if len(p.relays) > 0 {
		tag, fallback = smartWLBalancerTag, p.relays
	}
	profile := newXrayProfile(tag, p.preset, proxies, tag, &xrayBalancer{
		Tag: tag, Selector: selector, FallbackTag: fallback[0].tag(), Strategy: strategy,
	})
	profile.BurstObservatory = failoverObservatory(selector)
	return profile
}

// transitProfile pairs a transit relay with its target, for users who pick a country by hand:
// they still enter through the relay, and connect directly only while it does not answer.
func transitProfile(remarks string, p plan, transit, target *node) xrayProfile {
	pair := plan{transits: []*node{transit}, directs: []*node{target}}
	selector := []string{transit.tag(), target.tag()}
	strategy := failoverStrategy()
	strategy.Settings.Costs = tierCosts(pair)
	profile := newXrayProfile(remarks, p.preset,
		[]map[string]any{transit.xrayOutbound(transit.tag()), target.xrayOutbound(target.tag())},
		transitBalancerTag, &xrayBalancer{
			// If every probe fails, prefer the path that does not reveal the target.
			Tag: transitBalancerTag, Selector: selector, FallbackTag: transit.tag(), Strategy: strategy,
		})
	profile.BurstObservatory = failoverObservatory(selector)
	return profile
}

// transitName returns the name of a transit profile. Several relays may lead to one target,
// but clients need distinct names, so later ones get a number.
func transitName(target *node, used map[string]int) string {
	name := "Transit " + target.remark
	used[name]++
	if n := used[name]; n > 1 {
		name += " " + strconv.Itoa(n)
	}
	return name
}

// relayProfile pairs a relay with a direct "decoy" host. State transitions on the
// client: while the decoy answers probes it wins, because of the relay's cost
// (see failoverStrategy). When filtering blocks the decoy, its probes fail within about 20
// seconds and only the relay is left. If every probe fails, fallbackTag still
// selects the relay, the path most likely to work. Once the decoy answers again,
// traffic returns to it.
func relayProfile(p plan, relay, decoy *node) xrayProfile {
	decoyTag, relayTag := decoyPrefix+relay.slug, relayPrefix+relay.slug
	proxies := []map[string]any{decoy.xrayOutbound(decoyTag), relay.xrayOutbound(relayTag)}
	profile := newXrayProfile(relayName(relay), p.preset, proxies, wlBalancerTag, &xrayBalancer{
		Tag: wlBalancerTag, Selector: []string{decoyTag, relayTag}, FallbackTag: relayTag, Strategy: failoverStrategy(),
	})
	profile.BurstObservatory = failoverObservatory([]string{decoyTag, relayTag})
	return profile
}

// renderXray returns the JSON array of profiles. The auto-selector over the direct hosts comes
// first, followed by the smart profile if there are at least two tiers. With transit relays
// they swap places, because clients tend to preselect the first entry and the auto-selector
// would expose the direct hosts. Then follows one profile per host for users who pick a server
// by hand: transit relays and allowlist relays with failover, direct hosts on their own.
func renderXray(p plan) ([]byte, error) {
	if p.tiers() == 0 {
		return nil, errNoHosts
	}
	single := func(n *node) xrayProfile {
		return newXrayProfile(n.remark, p.preset, []map[string]any{n.xrayOutbound(n.tag())}, n.tag(), nil)
	}
	var profiles []xrayProfile
	if len(p.directs) > 0 {
		profiles = append(profiles, autoProfile(p))
	}
	if p.tiers() > 1 {
		at := len(profiles)
		if len(p.transits) > 0 {
			at = 0
		}
		profiles = slices.Insert(profiles, at, smartProfile(p))
	}
	names := make(map[string]int, len(p.transits))
	for _, transit := range p.transits {
		if target := p.target(transit); target != nil {
			profiles = append(profiles, transitProfile(transitName(target, names), p, transit, target))
		} else {
			profiles = append(profiles, single(transit))
		}
	}
	for _, n := range p.directs {
		profiles = append(profiles, single(n))
	}
	for _, relay := range p.relays {
		if decoy := p.decoy(relay); decoy != nil {
			profiles = append(profiles, relayProfile(p, relay, decoy))
		} else {
			// Without any direct host there is nothing to balance.
			profiles = append(profiles, single(relay))
		}
	}
	return json.Marshal(profiles)
}
