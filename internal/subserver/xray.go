package subserver

import (
	"encoding/json"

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

// autoProfile balances over all direct hosts. Relays are excluded, because in normal
// conditions no traffic should pass through them.
func autoProfile(p plan) xrayProfile {
	proxies := make([]map[string]any, 0, len(p.directs)+2)
	for _, n := range p.directs {
		proxies = append(proxies, n.xrayOutbound(n.tag()))
	}
	profile := newXrayProfile(autoBalancerTag, p.preset, proxies, autoBalancerTag, &xrayBalancer{
		Tag: autoBalancerTag, Selector: []string{directPrefix},
		// Used until the first probes are done. The first host is the winner of the
		// weighted shuffle, which spreads users over the hosts.
		FallbackTag: p.directs[0].tag(),
		Strategy:    xrayStrategy{Type: "leastPing"},
	})
	profile.BurstObservatory = &burstObservatory{
		SubjectSelector: []string{directPrefix},
		PingConfig:      pingConfig{Destination: probeURL, Interval: "3m", Sampling: 1, Timeout: "5s"},
	}
	return profile
}

// relayProfile pairs a relay with a direct "decoy" host. State transitions on the
// client: while the decoy answers probes it wins, because the relay's latency counts
// 100 times. When filtering blocks the decoy, its probes fail within about 20
// seconds and only the relay is left. If every probe fails, fallbackTag still
// selects the relay, the path most likely to work. Once the decoy answers again,
// traffic returns to it.
func relayProfile(p plan, relay, decoy *node) xrayProfile {
	decoyTag, relayTag := decoyPrefix+relay.slug, relayPrefix+relay.slug
	proxies := []map[string]any{decoy.xrayOutbound(decoyTag), relay.xrayOutbound(relayTag)}
	profile := newXrayProfile(wlBalancerTag+" "+relay.remark, p.preset, proxies, wlBalancerTag, &xrayBalancer{
		Tag: wlBalancerTag, Selector: []string{decoyTag, relayTag}, FallbackTag: relayTag,
		Strategy: xrayStrategy{Type: "leastLoad", Settings: &leastLoadSettings{
			Expected: 1, MaxRTT: "3s", Tolerance: 0.2,
			Costs: []loadCost{{Regexp: true, Match: "^" + relayPrefix, Value: 100}},
		}},
	})
	profile.BurstObservatory = &burstObservatory{
		SubjectSelector: []string{decoyTag, relayTag},
		PingConfig:      pingConfig{Destination: probeURL, Interval: "20s", Sampling: 2, Timeout: "4s"},
	}
	return profile
}

// renderXray returns the JSON array of profiles: Auto_Balancer first, then one
// profile per direct host, then one WL_Balancer profile per relay.
func renderXray(p plan) ([]byte, error) {
	if len(p.directs)+len(p.relays) == 0 {
		return nil, errNoHosts
	}
	single := func(n *node) xrayProfile {
		return newXrayProfile(n.remark, p.preset, []map[string]any{n.xrayOutbound(n.tag())}, n.tag(), nil)
	}
	var profiles []xrayProfile
	if len(p.directs) > 0 {
		profiles = append(profiles, autoProfile(p))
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
