package subserver

import (
	"encoding/base64"
	"strings"
)

// renderURI returns the base64-encoded list of vless:// and trojan:// links, one per
// line. Links cannot express failover, so relays simply follow the direct hosts, and
// clients that connect to the first entry use a direct one.
func renderURI(p plan) ([]byte, error) {
	var links []string
	for _, n := range p.directs {
		links = append(links, n.uri)
	}
	for _, n := range p.relays {
		links = append(links, n.uri)
	}
	if len(links) == 0 {
		return nil, errNoHosts
	}
	return []byte(base64.StdEncoding.EncodeToString([]byte(strings.Join(links, "\n")))), nil
}
