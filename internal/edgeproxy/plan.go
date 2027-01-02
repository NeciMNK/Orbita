package edgeproxy

// This file decides which hosts of a node go through Nginx, and how.

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	loopback = "127.0.0.1"

	// Internal ports are taken from this range if the port of an inbound cannot be used.
	firstInternalPort = 20000
	internalPorts     = 10000
)

// Binding is how an Xray inbound must listen behind Nginx, instead of on its public port.
type Binding struct {
	Port int // on 127.0.0.1
	// PlainHTTP means that Nginx has already ended TLS.
	PlainHTTP bool
	// AcceptProxyProtocol means that every connection begins with a PROXY header.
	AcceptProxyProtocol bool
}

// Address returns the listener in the form of an upstream.
func (b Binding) Address() string { return net.JoinHostPort(loopback, strconv.Itoa(b.Port)) }

// Problem is a host that cannot be served as configured. Other hosts are not affected.
type Problem struct {
	HostID  string `json:"host_id"` // empty for the panel and subscription domains
	Name    string `json:"name"`
	Message string `json:"message"`
}

// Input is what Build needs to know about one server.
type Input struct {
	Settings  Settings
	HTTPSPort int             // 0 means DefaultHTTPSPort
	Hosts     []protocol.Host // enabled hosts whose inbound runs on this server, oldest first
	// ReservedPorts are taken by other listeners of the server.
	ReservedPorts []int
	// Panel and Subscription are loopback upstreams. They are empty if the panel runs on another
	// server; the domains in Settings are then not served here.
	Panel, Subscription string
	// SubscriptionPath is the location of the subscriptions with slashes around it. Empty means
	// DefaultSubscriptionPath.
	SubscriptionPath string
	// Certificate returns the files for a domain, or empty strings for the default. Optional.
	Certificate func(domain string) (cert, key string)
}

// Plan is the result of Build.
type Plan struct {
	Config   Config
	Bindings map[string]Binding // by inbound tag
	Problems []Problem

	ports map[string]int // configured port by inbound tag, to detect a tag that is used twice
}

// route is the way of an inbound through Nginx.
type route int

const (
	routeNone        route = iota // not possible: UDP, or nothing that Nginx could route by
	routePassthrough              // Xray ends TLS itself
	routeHTTP                     // Nginx ends TLS
)

func routeOf(in protocol.Inbound) route {
	if !slices.Contains([]string{"vless", "vmess", "trojan"}, in.Protocol) {
		return routeNone
	}
	switch {
	case in.Security == "reality" && slices.Contains([]string{"tcp", "raw", "xhttp"}, in.Network),
		in.Security == "tls" && (in.Network == "tcp" || in.Network == "raw"):
		return routePassthrough
	case in.Security == "tls" && (in.Network == "ws" || in.Network == "xhttp"):
		return routeHTTP
	}
	return routeNone
}

// inboundParams are the parts of an inbound that Nginx needs. The drivers have validated them.
type inboundParams struct {
	host, path        string
	certFile, keyFile string
}

func parseInbound(in protocol.Inbound) (inboundParams, error) {
	var transport struct {
		Server struct {
			Host string `json:"host"`
			Path string `json:"path"`
		} `json:"server"`
	}
	var settings struct {
		Certificates []struct {
			CertificateFile string `json:"certificate_file"`
			KeyFile         string `json:"key_file"`
		} `json:"certificates"`
	}
	for _, part := range []struct {
		data json.RawMessage
		into any
	}{{in.TransportParams, &transport}, {in.Settings, &settings}} {
		if len(part.data) > 0 {
			if err := json.Unmarshal(part.data, part.into); err != nil {
				return inboundParams{}, invalid("inbound %q: %v", in.Tag, err)
			}
		}
	}
	// A query such as "?ed=2048" is an instruction for Xray and no part of the location.
	path, _, _ := strings.Cut(transport.Server.Path, "?")
	p := inboundParams{host: strings.ToLower(transport.Server.Host), path: path}
	if p.path == "" {
		p.path = "/"
	}
	if len(settings.Certificates) > 0 {
		p.certFile, p.keyFile = settings.Certificates[0].CertificateFile, settings.Certificates[0].KeyFile
	}
	return p, nil
}

// port80 reports whether an HTTP inbound is offered without TLS. Trojan is left out: it sends
// its password in every connection and relies on TLS to protect it.
func (s Settings) port80(in protocol.Inbound, path string) bool {
	return in.Protocol != "trojan" && slices.Contains(s.Port80Paths, path)
}

// PublicEndpoint returns the port on which clients reach an inbound behind Nginx, and whether
// they must connect without TLS. ok is false if Nginx cannot serve the inbound, which then keeps
// its own port.
func (s Settings) PublicEndpoint(in protocol.Inbound) (port int, plainHTTP, ok bool) {
	switch routeOf(in) {
	case routePassthrough:
		return PublicHTTPSPort, false, true
	case routeHTTP:
		if p, err := parseInbound(in); err == nil && s.port80(in, p.path) {
			return PublicHTTPPort, true, true
		}
		return PublicHTTPSPort, false, true
	}
	return 0, false, false
}

// Build plans the front end of one server. A host that conflicts with an older one is reported
// and left out, so that one mistake does not take the whole node down.
func Build(in Input) Plan {
	if in.HTTPSPort == 0 {
		in.HTTPSPort = DefaultHTTPSPort
	}
	if in.SubscriptionPath == "" {
		in.SubscriptionPath = DefaultSubscriptionPath
	}
	s := in.Settings
	plan := Plan{Config: Config{
		HTTPSPort: in.HTTPSPort, CertFile: s.CertFile, KeyFile: s.KeyFile, DecoyDomain: s.DecoyDomain, DecoyHTML: s.DecoyHTML,
		ReservedPorts: slices.Clone(in.ReservedPorts), IPv6: s.EnableIPv6,
	}}
	x := newIndex(in.HTTPSPort)

	// The panel comes first: a new host must never be able to take its domain away.
	for _, own := range []struct {
		domain, path, upstream string
		kind                   Kind
	}{{s.PanelDomain, "/", in.Panel, KindPanel}, {s.SubDomain, in.SubscriptionPath, in.Subscription, KindSubscription}} {
		if own.domain == "" || own.upstream == "" {
			continue
		}
		r := HTTPRoute{Domain: own.domain, Path: own.path, Kind: own.kind, Upstream: own.upstream}
		if in.Certificate != nil {
			r.CertFile, r.KeyFile = in.Certificate(own.domain)
		}
		if err := x.checkHTTP(r); err != nil {
			plan.Problems = append(plan.Problems, Problem{Name: string(own.kind), Message: err.Error()})
			continue
		}
		x.addHTTP(r)
		plan.Config.HTTP = append(plan.Config.HTTP, r)
	}

	plan.Bindings = bind(in, &plan)
	for _, h := range in.Hosts {
		if err := plan.addHost(x, s, h); err != nil {
			plan.Problems = append(plan.Problems, Problem{HostID: h.ID, Name: h.Name, Message: err.Error()})
		}
	}
	if _, ok := x.sni[s.DecoyDomain]; ok {
		plan.Config.DecoyDomain = ""
		plan.Problems = append(plan.Problems, Problem{Name: "decoy", Message: "decoy_domain is the server name of an inbound and was ignored"})
	}
	return plan
}

// bind chooses the loopback port of every inbound. The configured port is kept if possible. It
// cannot be used if it is one of Nginx, which occupies it on all addresses, or if another inbound
// has it too: behind Nginx, any number of inbounds may be configured for port 443.
func bind(in Input, plan *Plan) map[string]Binding {
	used := map[int]bool{PublicHTTPPort: true, PublicHTTPSPort: true, in.HTTPSPort: true}
	for _, port := range in.ReservedPorts {
		used[port] = true
	}
	for _, r := range plan.Config.HTTP {
		if addr, err := checkUpstream(r.Upstream); err == nil {
			used[int(addr.Port())] = true
		}
	}
	inbounds := make(map[string]protocol.Inbound)
	var tags []string
	for _, h := range in.Hosts {
		if routeOf(h.Inbound) == routeNone {
			used[h.Inbound.ListenPort] = true
			plan.Config.ReservedPorts = append(plan.Config.ReservedPorts, h.Inbound.ListenPort)
			continue
		}
		if _, ok := inbounds[h.Inbound.Tag]; !ok {
			inbounds[h.Inbound.Tag] = h.Inbound
			tags = append(tags, h.Inbound.Tag)
		}
	}
	slices.Sort(tags) // the result must not depend on the order of the hosts

	bindings := make(map[string]Binding, len(tags))
	plan.ports = make(map[string]int, len(tags))
	var moved []string
	for _, tag := range tags {
		inbound := inbounds[tag]
		plan.ports[tag] = inbound.ListenPort
		b := Binding{Port: inbound.ListenPort, PlainHTTP: routeOf(inbound) == routeHTTP}
		b.AcceptProxyProtocol = !b.PlainHTTP && inbound.RealityXver > 0
		bridge := b.Port >= firstBridgePort && b.Port < firstBridgePort+maxBridges
		if used[b.Port] || b.Port < 1024 || bridge {
			moved = append(moved, tag)
		} else {
			used[b.Port] = true
		}
		bindings[tag] = b
	}
	for _, tag := range moved {
		// Starting at a hash of the tag keeps the ports of most inbounds when others come and go.
		h := fnv.New32a()
		_, _ = h.Write([]byte(tag))
		offset := int(h.Sum32() % internalPorts)
		for i := range internalPorts {
			if port := firstInternalPort + (offset+i)%internalPorts; !used[port] {
				b := bindings[tag]
				b.Port, used[port] = port, true
				bindings[tag] = b
				break
			}
		}
	}
	return bindings
}

// addHost adds the routes of a host, or none of them if one is refused.
func (plan *Plan) addHost(x *index, s Settings, h protocol.Host) error {
	kind := routeOf(h.Inbound)
	if kind == routeNone {
		tcp := h.Inbound.Network != "udp" && h.Inbound.Network != "kcp" && !slices.Contains([]string{"hysteria2", "tuic", "wireguard", "amneziawg"}, h.Inbound.Protocol)
		if port := h.Inbound.ListenPort; tcp && (port == PublicHTTPSPort || port == PublicHTTPPort) {
			return invalid("%s cannot share port %d with Nginx, choose another port", h.Inbound.Protocol, port)
		}
		return nil // keeps its own port
	}
	params, err := parseInbound(h.Inbound)
	if err != nil {
		return err
	}
	binding := plan.Bindings[h.Inbound.Tag]
	if plan.ports[h.Inbound.Tag] != h.Inbound.ListenPort || binding.PlainHTTP != (kind == routeHTTP) ||
		binding.AcceptProxyProtocol != (kind == routePassthrough && h.Inbound.RealityXver > 0) {
		return invalid("the inbound tag %q is used for different inbounds", h.Inbound.Tag)
	}

	// Without a pool, clients send the domain of the host as server name.
	names := make([]string, 0, len(h.Inbound.SNIPool)+1)
	for _, name := range h.Inbound.SNIPool {
		names = append(names, strings.ToLower(name))
	}
	domain := strings.ToLower(h.Domain)
	if len(names) == 0 {
		if !protocol.IsFQDN(domain) {
			return invalid("the domain must be a host name, because Nginx selects the inbound by it")
		}
		names = append(names, domain)
	}

	if kind == routePassthrough {
		var routes []Passthrough
		for _, name := range names {
			r := Passthrough{SNI: name, Upstream: binding.Address(), ProxyProtocol: binding.AcceptProxyProtocol}
			if err := x.checkPassthrough(r); err != nil {
				return err
			}
			if _, ok := x.sni[name]; !ok { // hosts may share an inbound, as relays do
				routes = append(routes, r)
			}
		}
		for _, r := range routes {
			x.sni[r.SNI] = r
		}
		plan.Config.Passthrough = append(plan.Config.Passthrough, routes...)
		return nil
	}

	// Nginx selects the server by the Host header, for which clients use one of these names.
	if protocol.IsFQDN(domain) {
		names = append(names, domain)
	}
	if params.host != "" {
		names = append(names, params.host)
	}
	slices.Sort(names)
	var routes []HTTPRoute
	for _, name := range slices.Compact(names) {
		r := HTTPRoute{
			Domain: name, Path: params.path, Kind: Kind(h.Inbound.Network), Upstream: binding.Address(),
			Port80: s.port80(h.Inbound, params.path), CertFile: params.certFile, KeyFile: params.keyFile,
		}
		if other, ok := x.routes[r.key()]; ok && other == r {
			continue // of another host with the same inbound
		}
		if err := x.checkHTTP(r); err != nil {
			return err
		}
		routes = append(routes, r)
	}
	for _, r := range routes {
		x.addHTTP(r)
	}
	plan.Config.HTTP = append(plan.Config.HTTP, routes...)
	return nil
}

// ProblemFor returns the message for a host, or an empty string.
func (plan Plan) ProblemFor(hostID string) string {
	for _, p := range plan.Problems {
		if p.HostID == hostID {
			return p.Message
		}
	}
	return ""
}

// String implements fmt.Stringer for log messages.
func (p Problem) String() string { return fmt.Sprintf("%s: %s", p.Name, p.Message) }
