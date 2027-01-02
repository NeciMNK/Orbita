package homenet

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func testKey(b byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32))
}

func testPEM(kind, content string) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: []byte(content)}))
}

func wireGuard(id, node string, subnets ...string) HomeNetwork {
	return HomeNetwork{ID: id, Name: id, NodeID: node, TunnelType: TunnelWireGuard, Subnets: subnets, Config: TunnelConfig{
		Endpoint: "home.example.com:51820", PrivateKey: testKey(1), PeerPublicKey: testKey(2),
		PresharedKey: testKey(3), Addresses: []string{"10.9.0.2/32"},
	}}
}

func openVPN(id, node string, subnets ...string) HomeNetwork {
	return HomeNetwork{ID: id, Name: id, NodeID: node, TunnelType: TunnelOpenVPN, Subnets: subnets, Config: TunnelConfig{
		Endpoint: "home.example.com:1194", CAPEM: testPEM("CERTIFICATE", "ca"),
		ClientCertPEM: testPEM("CERTIFICATE", "cert"), ClientKeyPEM: testPEM("PRIVATE KEY", "key"),
	}}
}

func l2tp(id, node string, subnets ...string) HomeNetwork {
	return HomeNetwork{ID: id, Name: id, NodeID: node, TunnelType: TunnelL2TPIPsec, Subnets: subnets, Config: TunnelConfig{
		Endpoint: "home.example.com", Username: "orbita", Password: "pass-word", IPsecPSK: "pre-shared",
	}}
}

func normalized(t *testing.T, n HomeNetwork) HomeNetwork {
	t.Helper()
	out, err := n.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSubnetValidation(t *testing.T) {
	got := normalized(t, wireGuard("h", "n", "fd00:1::/64", "192.168.10.0/24", " 10.1.0.0/16 "))
	if want := []string{"10.1.0.0/16", "192.168.10.0/24", "fd00:1::/64"}; !slices.Equal(got.Subnets, want) {
		t.Errorf("got subnets %v, want %v", got.Subnets, want)
	}
	for name, subnets := range map[string][]string{
		"none": nil, "no CIDR": {"192.168.1.0"}, "garbage": {"home"}, "bad length": {"192.168.1.0/33"},
		"host bits": {"192.168.1.5/24"}, "default route": {"0.0.0.0/0"}, "IPv6 default route": {"::/0"},
		"public": {"8.8.8.0/24"}, "loopback": {"127.0.0.0/8"}, "metadata service": {"169.254.169.254/32"},
		"wider than the private range": {"192.0.0.0/8"}, "IPv4-mapped": {"::ffff:192.168.1.0/120"},
		"overlap": {"10.0.0.0/8", "10.1.0.0/16"}, "duplicate": {"10.0.0.0/8", "10.0.0.0/8"},
		"too many": slices.Repeat([]string{"10.0.0.0/8"}, maxSubnets+1),
	} {
		if _, err := wireGuard("h", "n", subnets...).Normalize(); err == nil {
			t.Errorf("%s: %v was accepted", name, subnets)
		}
	}
}

func TestOverlaps(t *testing.T) {
	a := wireGuard("a", "n", "192.168.0.0/16")
	if !a.Overlaps(wireGuard("b", "n", "10.0.0.0/8", "192.168.7.0/24")) || a.Overlaps(wireGuard("b", "n", "10.0.0.0/8")) {
		t.Error("wrong overlap")
	}
}

func TestAccessRuleValidation(t *testing.T) {
	network := normalized(t, wireGuard("h", "n", "192.168.1.0/24", "fd00:1::/64"))
	rule := func(cidrs ...string) AccessRule {
		return AccessRule{HomeNetworkID: "h", PrincipalType: PrincipalUser, PrincipalID: "alice", AllowedCIDRs: cidrs}
	}
	got, err := rule("fd00:1::5", "192.168.1.128/25", "192.168.1.10", "192.168.1.10/32").Normalize(network)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"192.168.1.10/32", "192.168.1.128/25", "fd00:1::5/128"}; !slices.Equal(got.AllowedCIDRs, want) {
		t.Errorf("got %v, want %v", got.AllowedCIDRs, want)
	}
	for name, cidrs := range map[string][]string{
		"none": nil, "garbage": {"nas"}, "wider than the subnet": {"192.168.0.0/16"}, "other subnet": {"192.168.2.0/24"},
		"one of two outside": {"192.168.1.0/24", "10.0.0.1"}, "host bits": {"192.168.1.5/25"}, "everything": {"0.0.0.0/0"},
		"zone": {"fd00:1::5%eth0"}, "too many": slices.Repeat([]string{"192.168.1.1"}, maxAllowedCIDRs+1),
	} {
		if _, err := rule(cidrs...).Normalize(network); err == nil {
			t.Errorf("%s: %v was accepted", name, cidrs)
		}
	}
	for name, change := range map[string]func(*AccessRule){
		"unknown type": func(r *AccessRule) { r.PrincipalType = "admin" }, "no principal": func(r *AccessRule) { r.PrincipalID = "" },
		"other network": func(r *AccessRule) { r.HomeNetworkID = "x" },
	} {
		r := rule("192.168.1.1")
		change(&r)
		if _, err := r.Normalize(network); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// xrayRule is the subset of Xray routing rules that this package emits.
type xrayRule struct {
	User        []string `json:"user"`
	IP          []string `json:"ip"`
	Domain      []string `json:"domain"`
	OutboundTag string   `json:"outboundTag"`
}

// route evaluates the rules like Xray: the first rule whose conditions all hold wins.
// domain tells whether the client named a domain that resolves to addr.
func route(t *testing.T, access NodeAccess, user, addr string, domain bool) string {
	t.Helper()
	ip := netip.MustParseAddr(addr)
	for _, doc := range access.Rules {
		var rule xrayRule
		if err := json.Unmarshal(doc, &rule); err != nil {
			t.Fatal(err)
		}
		inside := slices.ContainsFunc(rule.IP, func(cidr string) bool { return netip.MustParsePrefix(cidr).Contains(ip) })
		if (len(rule.User) == 0 || slices.Contains(rule.User, user)) && (len(rule.IP) == 0 || inside) && (len(rule.Domain) == 0 || domain) {
			return rule.OutboundTag
		}
	}
	return "unmatched"
}

func testState(t *testing.T) State {
	return State{
		Networks: []HomeNetwork{
			normalized(t, wireGuard("home", "gw", "192.168.1.0/24")),
			normalized(t, openVPN("office", "gw", "10.5.0.0/16")),
			normalized(t, l2tp("remote", "other", "172.20.0.0/16")),
		},
		Rules: []AccessRule{
			{ID: "1", HomeNetworkID: "home", PrincipalType: PrincipalUser, PrincipalID: "alice", AllowedCIDRs: []string{"192.168.1.10/32"}},
			{ID: "2", HomeNetworkID: "home", PrincipalType: PrincipalSquad, PrincipalID: "family", AllowedCIDRs: []string{"192.168.1.0/25"}},
			{ID: "3", HomeNetworkID: "office", PrincipalType: PrincipalUser, PrincipalID: "alice", AllowedCIDRs: []string{"10.5.0.0/16"}},
			{ID: "4", HomeNetworkID: "office", PrincipalType: PrincipalSquad, PrincipalID: "empty", AllowedCIDRs: []string{"10.5.0.0/16"}},
		},
		SquadMembers: map[string][]string{"family": {"bob", "carol"}},
	}
}

func TestCompileLeastPrivilege(t *testing.T) {
	state := testState(t)
	access, err := CompileAccessRules(state, "gw")
	if err != nil {
		t.Fatal(err)
	}
	home, office := state.Networks[0].outboundTag(), state.Networks[1].outboundTag()
	for _, tt := range []struct {
		user, addr string
		domain     bool
		want       string
	}{
		{"alice", "192.168.1.10", false, home},
		{"alice", "192.168.1.11", false, tagBlock}, // same subnet, but not allowed
		{"alice", "10.5.3.4", false, office},
		{"bob", "192.168.1.11", false, home}, // through the squad
		{"carol", "192.168.1.200", false, tagBlock},
		{"bob", "10.5.3.4", false, tagBlock}, // a rule for one network does not open another
		{"mallory", "192.168.1.10", false, tagBlock},
		{"mallory", "10.5.3.4", false, tagBlock},        // the rule of the empty squad matches nobody
		{"orbita-service", "10.5.3.4", false, tagBlock}, // traffic from other nodes
		{"", "192.168.1.10", false, tagBlock},
		{"alice", "192.168.1.10", true, tagBlock},  // DNS rebinding
		{"alice", "192.0.2.1", false, "unmatched"}, // the internet is not our business
		{"alice", "192.0.2.1", true, "unmatched"},
	} {
		if got := route(t, access, tt.user, tt.addr, tt.domain); got != tt.want {
			t.Errorf("%q to %s (domain %v): got %s, want %s", tt.user, tt.addr, tt.domain, got, tt.want)
		}
	}
	if len(access.Outbounds) != 2 {
		t.Errorf("got %d outbounds, want 2", len(access.Outbounds))
	}
	if text := fmt.Sprintf("%s", access.Rules); strings.Contains(text, "172.20.") {
		t.Errorf("the config contains a network of another node: %s", text)
	}
}

func TestCompileWithoutRulesDeniesEverybody(t *testing.T) {
	state := testState(t)
	state.Rules = nil
	access, err := CompileAccessRules(state, "gw")
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"192.168.1.10", "10.5.0.1"} {
		if got := route(t, access, "alice", addr, false); got != tagBlock {
			t.Errorf("%s: got %s", addr, got)
		}
	}
	if len(access.Outbounds) != 0 {
		t.Errorf("the node received the keys of an unused tunnel: %s", access.Outbounds)
	}
	if access, err := CompileAccessRules(state, "elsewhere"); err != nil || !reflect.DeepEqual(access, NodeAccess{}) {
		t.Errorf("a node without home networks got %+v (%v)", access, err)
	}
}

func TestCompileRefusesInconsistentState(t *testing.T) {
	state := testState(t)
	state.Rules[0].AllowedCIDRs = []string{"10.0.0.0/8"}
	if _, err := CompileAccessRules(state, "gw"); err == nil {
		t.Error("a rule outside of its network was compiled")
	}
}

func TestCompileIsDeterministic(t *testing.T) {
	state := testState(t)
	first, err := CompileAccessRules(state, "gw")
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(state.Networks)
	slices.Reverse(state.Rules)
	slices.Reverse(state.SquadMembers["family"])
	second, err := CompileAccessRules(state, "gw")
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Errorf("the order of the input matters (%v):\n%s\n%s", err, first, second)
	}
}

func TestWireGuardOutbound(t *testing.T) {
	n := normalized(t, wireGuard("home", "gw", "192.168.1.0/24"))
	if n.Config.MTU != defaultMTU || n.Config.PublicKey == "" || n.InterfaceName() != "" {
		t.Errorf("unexpected defaults: %+v", n.Config)
	}
	doc, err := json.Marshal(n.outbound())
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{
		`"protocol":"wireguard"`, `"secretKey":"` + testKey(1) + `"`, `"publicKey":"` + testKey(2) + `"`,
		`"preSharedKey":"` + testKey(3) + `"`, `"allowedIPs":["192.168.1.0/24"]`, `"endpoint":"home.example.com:51820"`,
		`"address":["10.9.0.2/32"]`, `"noKernelTun":true`,
	} {
		if !strings.Contains(string(doc), part) {
			t.Errorf("the outbound lacks %s: %s", part, doc)
		}
	}
	if files, err := n.RenderFiles(); err != nil || files != nil {
		t.Errorf("got files %v (%v)", files, err)
	}

	unset := wireGuard("home", "gw", "192.168.1.0/24")
	unset.Config.PrivateKey = ""
	a, b := normalized(t, unset), normalized(t, unset)
	if a.Config.PrivateKey == "" || a.Config.PrivateKey == b.Config.PrivateKey || a.Config.PublicKey == b.Config.PublicKey {
		t.Error("no fresh key was generated")
	}
}

func TestOpenVPNRendering(t *testing.T) {
	n := openVPN("office", "gw", "10.5.0.0/16", "fd00:5::/64")
	// Text around the PEM blocks would become options of OpenVPN, which runs as root.
	n.Config.CAPEM = "script-security 2\n" + n.Config.CAPEM + "</ca>\nup /tmp/evil\n"
	n = normalized(t, n)
	files, err := n.RenderFiles()
	if err != nil || len(files) != 1 {
		t.Fatalf("got %v (%v)", files, err)
	}
	content, dev := files[0].Content, n.InterfaceName()
	if len(dev) > 15 || !strings.Contains(files[0].Path, dev) {
		t.Errorf("bad device %q or path %q", dev, files[0].Path)
	}
	for _, line := range []string{
		"client", "dev " + dev, "proto udp", "remote home.example.com 1194", "remote-cert-tls server", "route-nopull",
		"route 10.5.0.0 255.255.0.0", "route-ipv6 fd00:5::/64", "<ca>", "</ca>", "<cert>", "<key>", "-----BEGIN PRIVATE KEY-----",
	} {
		if !slices.Contains(strings.Split(content, "\n"), line) {
			t.Errorf("the config lacks %q:\n%s", line, content)
		}
	}
	if strings.Contains(content, "evil") || strings.Contains(content, "script-security") {
		t.Errorf("injected options survived:\n%s", content)
	}
	doc, err := json.Marshal(n.outbound())
	if err != nil || !strings.Contains(string(doc), `"interface":"`+dev+`"`) {
		t.Errorf("the outbound is not bound to %s: %s (%v)", dev, doc, err)
	}
}

func TestL2TPRendering(t *testing.T) {
	n := normalized(t, l2tp("remote", "gw", "172.20.0.0/16"))
	files, err := n.RenderFiles()
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, f := range files {
		all.WriteString(f.Path + "\n" + f.Content)
	}
	dev, table := n.InterfaceName(), n.RoutingTable()
	if table < 28000 || table >= 29000 {
		t.Errorf("unexpected routing table %d", table)
	}
	for _, part := range []string{
		"conn " + dev, "keyexchange=ikev1", "type=transport", "rightprotoport=17/1701", `%any home.example.com : PSK "pre-shared"`,
		"[lac " + dev + "]", "lns = home.example.com", "ifname " + dev, `name "orbita"`, `password "pass-word"`, "nodefaultroute",
		fmt.Sprintf("ip -4 route replace 172.20.0.0/16 dev %s table %d", dev, table),
		fmt.Sprintf("ip -4 rule add fwmark %d lookup %d", table, table),
	} {
		if !strings.Contains(all.String(), part) {
			t.Errorf("the files lack %q:\n%s", part, all.String())
		}
	}
}

func TestIKEv2Rendering(t *testing.T) {
	n := normalized(t, HomeNetwork{
		ID: "ikev2-1", Name: "home-ikev2", NodeID: "gw", TunnelType: TunnelIKEv2IPsec,
		Subnets: []string{"192.168.50.0/24"},
		Config:  TunnelConfig{Endpoint: "home.example.com", IPsecPSK: "secret-psk", LocalID: "@orbita", RemoteID: "home.example.com"},
	})
	files, err := n.RenderFiles()
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, f := range files {
		all.WriteString(f.Path + "\n" + f.Content)
	}
	dev, table := n.InterfaceName(), n.RoutingTable()
	for _, part := range []string{
		"conn " + dev, "keyexchange=ikev2", "type=tunnel", "leftid=@orbita", "right=home.example.com",
		"rightsubnet=192.168.50.0/24", `@orbita home.example.com : PSK "secret-psk"`,
		fmt.Sprintf("ip -4 route replace 192.168.50.0/24 dev %s table %d", dev, table),
		fmt.Sprintf("ip -4 rule add fwmark %d lookup %d", table, table),
	} {
		if !strings.Contains(all.String(), part) {
			t.Errorf("the files lack %q:\n%s", part, all.String())
		}
	}
}

func TestTunnelConfigRejects(t *testing.T) {
	const subnet = "192.168.1.0/24"
	for name, tt := range map[string]struct {
		network HomeNetwork
		change  func(*TunnelConfig)
	}{
		"WG endpoint without port": {wireGuard("h", "n", subnet), func(c *TunnelConfig) { c.Endpoint = "home.example.com" }},
		"WG bad private key":       {wireGuard("h", "n", subnet), func(c *TunnelConfig) { c.PrivateKey = "hunter2" }},
		"WG bad peer key":          {wireGuard("h", "n", subnet), func(c *TunnelConfig) { c.PeerPublicKey = "" }},
		"WG bad preshared key":     {wireGuard("h", "n", subnet), func(c *TunnelConfig) { c.PresharedKey = "hunter2" }},
		"WG no address":            {wireGuard("h", "n", subnet), func(c *TunnelConfig) { c.Addresses = nil }},
		"WG bad MTU":               {wireGuard("h", "n", subnet), func(c *TunnelConfig) { c.MTU = 100 }},
		"WG with foreign field":    {wireGuard("h", "n", subnet), func(c *TunnelConfig) { c.Password = "hunter2" }},
		"OpenVPN bad transport":    {openVPN("h", "n", subnet), func(c *TunnelConfig) { c.Transport = "udp\nup x" }},
		"OpenVPN host injection":   {openVPN("h", "n", subnet), func(c *TunnelConfig) { c.Endpoint = "a.example.com\nup x:1194" }},
		"OpenVPN key as cert":      {openVPN("h", "n", subnet), func(c *TunnelConfig) { c.ClientCertPEM = c.ClientKeyPEM }},
		"OpenVPN no key":           {openVPN("h", "n", subnet), func(c *TunnelConfig) { c.ClientKeyPEM = "hunter2" }},
		"L2TP endpoint with port":  {l2tp("h", "n", subnet), func(c *TunnelConfig) { c.Endpoint = "home.example.com:1701" }},
		"L2TP quote in password":   {l2tp("h", "n", subnet), func(c *TunnelConfig) { c.Password = `hunter2"` }},
		"L2TP line break in PSK":   {l2tp("h", "n", subnet), func(c *TunnelConfig) { c.IPsecPSK = "hunter2\nx" }},
		"L2TP no username":         {l2tp("h", "n", subnet), func(c *TunnelConfig) { c.Username = "" }},
	} {
		tt.change(&tt.network.Config)
		if _, err := tt.network.Normalize(); err == nil {
			t.Errorf("%s was accepted", name)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: the error reveals a credential: %v", name, err)
		}
	}
	unknown := wireGuard("h", "n", subnet)
	unknown.TunnelType = "gre"
	if _, err := unknown.Normalize(); err == nil {
		t.Error("an unknown tunnel type was accepted")
	}
	if _, err := unknown.RenderFiles(); err == nil {
		t.Error("an unknown tunnel type was rendered")
	}
}

func TestRedacted(t *testing.T) {
	key := openVPN("a", "n", "10.0.0.0/8").Config.ClientKeyPEM
	for _, n := range []HomeNetwork{wireGuard("a", "n", "10.0.0.0/8"), openVPN("a", "n", "10.0.0.0/8"), l2tp("a", "n", "10.0.0.0/8")} {
		c := normalized(t, n).Redacted().Config
		text := fmt.Sprintf("%+v", c)
		for _, secret := range []string{testKey(1), testKey(3), strings.TrimSpace(key), "pass-word", "pre-shared"} {
			if strings.Contains(text, secret) {
				t.Errorf("%s reveals %q", n.TunnelType, secret)
			}
		}
	}
}
