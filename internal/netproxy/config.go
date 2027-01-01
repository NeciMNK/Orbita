package netproxy

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	// maskedPassword replaces the password in everything that is shown to admins.
	maskedPassword = "***"

	maxURLLength      = 2048
	maxNoProxyEntries = 100
	maxSOCKSField     = 255 // RFC 1929 encodes the length in one byte
)

// Config is the proxy setting and the ProxyConfig schema of api/openapi.yaml.
type Config struct {
	Enabled bool `json:"enabled"`
	// URL is scheme://[user:password@]host[:port] with the scheme http, https, socks5 or
	// socks5h. It may contain a password: show only the result of Manager.GetRedacted.
	URL string `json:"url"`
	// NoProxy lists further destinations that are reached directly: CIDRs, IP addresses, and
	// host names, which include their subdomains.
	NoProxy []string `json:"no_proxy"`
	// AutoEgressBridge lets the panel reach Telegram through one of its own nodes; see Bridge.
	AutoEgressBridge bool `json:"auto_egress_bridge"`
}

// ErrInvalid is wrapped by all errors about the content of a Config. Their texts may be shown
// to admins and never quote the URL.
var ErrInvalid = errors.New("invalid proxy setting")

// defaultPorts also serves as the list of supported schemes.
var defaultPorts = map[string]string{"http": "80", "https": "443", "socks5": "1080", "socks5h": "1080"}

// alwaysDirect lists the networks that never use the proxy: loopback, RFC 1918, unique local
// (ULA) and link-local addresses.
var alwaysDirect = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
}

var hostPattern = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?)*$`)

// route is a validated Config in the form that connections need. It is never changed after
// creation, so it can be used without a lock.
type route struct {
	proxy    *url.URL // nil if there is none; set even if the proxy is disabled
	enabled  bool
	prefixes []netip.Prefix
	suffixes []string // lower-case host names without leading dot
}

// parse validates a Config. It returns the normalized form together with its route.
func parse(cfg Config) (Config, *route, error) {
	out := Config{Enabled: cfg.Enabled, URL: strings.TrimSpace(cfg.URL), NoProxy: []string{}, AutoEgressBridge: cfg.AutoEgressBridge}
	r := &route{enabled: cfg.Enabled}
	if out.URL == "" {
		if cfg.Enabled {
			return Config{}, nil, fmt.Errorf("%w: url is required if the proxy is enabled", ErrInvalid)
		}
	} else {
		proxy, err := parseURL(out.URL)
		if err != nil {
			return Config{}, nil, err
		}
		r.proxy = proxy
	}
	if len(cfg.NoProxy) > maxNoProxyEntries {
		return Config{}, nil, fmt.Errorf("%w: no_proxy has more than %d entries", ErrInvalid, maxNoProxyEntries)
	}
	for _, text := range cfg.NoProxy {
		entry := strings.ToLower(strings.TrimSpace(text))
		if entry == "" || slices.Contains(out.NoProxy, entry) {
			continue
		}
		if prefix, ok := parsePrefix(entry); ok {
			r.prefixes = append(r.prefixes, prefix)
		} else {
			// "*.example.com", ".example.com" and "example.com" are in use elsewhere for
			// the same purpose, so accept all of them.
			suffix := strings.TrimPrefix(strings.TrimPrefix(entry, "*"), ".")
			if len(suffix) > 253 || !hostPattern.MatchString(suffix) {
				return Config{}, nil, fmt.Errorf("%w: no_proxy entry %q is not a CIDR, IP address or host name", ErrInvalid, text)
			}
			r.suffixes = append(r.suffixes, suffix)
		}
		out.NoProxy = append(out.NoProxy, entry)
	}
	return out, r, nil
}

// parsePrefix accepts a CIDR or a single address.
func parsePrefix(text string) (netip.Prefix, bool) {
	if prefix, err := netip.ParsePrefix(text); err == nil {
		return prefix.Masked(), true
	}
	addr, err := netip.ParseAddr(text)
	if err != nil {
		return netip.Prefix{}, false
	}
	addr = addr.Unmap().WithZone("")
	return netip.PrefixFrom(addr, addr.BitLen()), true
}

// parseURL validates a proxy URL. Errors never quote it, because it may contain a password;
// for the same reason the error of url.Parse is dropped.
func parseURL(text string) (*url.URL, error) {
	u, err := url.Parse(text)
	if err != nil || len(text) > maxURLLength {
		return nil, fmt.Errorf("%w: url cannot be parsed", ErrInvalid)
	}
	if defaultPorts[u.Scheme] == "" {
		return nil, fmt.Errorf("%w: url must start with http://, https://, socks5:// or socks5h://", ErrInvalid)
	}
	host := u.Hostname()
	if _, err := netip.ParseAddr(host); err != nil && !hostPattern.MatchString(strings.ToLower(host)) {
		return nil, fmt.Errorf("%w: url needs a valid host", ErrInvalid)
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, fmt.Errorf("%w: url has an invalid port", ErrInvalid)
		}
	}
	// A path would be ignored. Refusing it reveals a URL that was meant for something else.
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: url must not have a path, query or fragment", ErrInvalid)
	}
	if u.User != nil {
		name := u.User.Username()
		password, _ := u.User.Password()
		if name == "" || len(name) > maxSOCKSField || len(password) > maxSOCKSField {
			return nil, fmt.Errorf("%w: url needs a user name in front of the password, each of at most %d bytes", ErrInvalid, maxSOCKSField)
		}
	}
	u.Path = ""
	return u, nil
}

// hostPort returns the address of the proxy with the default port of its scheme.
func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = defaultPorts[u.Scheme]
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// redact masks the password of a valid proxy URL.
func redact(text string) string {
	u, err := url.Parse(text)
	if err != nil {
		return "" // cannot happen for a validated URL; showing nothing is the safe answer
	}
	if _, ok := u.User.Password(); !ok {
		return text
	}
	// Not set as the password of u, because String would encode the asterisks. An "@"
	// within the user name is encoded, so the first one ends the user name.
	u.User = url.User(u.User.Username())
	return strings.Replace(u.String(), "@", ":"+maskedPassword+"@", 1)
}

// restorePassword replaces a masked password in next by the one of current. This lets an
// admin change other settings without entering the password again. The rest of the URL must
// be the same: otherwise anyone who may edit the setting could have the hidden password sent
// to a server of their own.
func restorePassword(next, current string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(next))
	if err != nil {
		return next, nil // parse reports it
	}
	if password, _ := u.User.Password(); password != maskedPassword {
		return next, nil
	}
	if strings.TrimSuffix(strings.TrimSpace(next), "/") != strings.TrimSuffix(redact(current), "/") {
		return "", fmt.Errorf("%w: enter the password again, because the proxy URL has changed", ErrInvalid)
	}
	return current, nil
}

// direct reports whether a destination host bypasses the proxy. Host names are not resolved:
// that would reveal them to the local DNS server, which socks5h is meant to avoid. Names of
// LAN servers must therefore be listed in NoProxy.
func (r *route) direct(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if addr, err := netip.ParseAddr(host); err == nil {
		// ::ffff:10.0.0.1 reaches the same machine as 10.0.0.1.
		addr = addr.Unmap().WithZone("")
		contains := func(p netip.Prefix) bool { return p.Contains(addr) }
		return slices.ContainsFunc(alwaysDirect, contains) || slices.ContainsFunc(r.prefixes, contains)
	}
	matches := func(suffix string) bool { return host == suffix || strings.HasSuffix(host, "."+suffix) }
	return matches("localhost") || slices.ContainsFunc(r.suffixes, matches)
}
