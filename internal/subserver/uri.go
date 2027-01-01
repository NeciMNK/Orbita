package subserver

import (
	"encoding/base64"
	"net/url"
	"slices"
	"strings"
)

// renderURI returns the base64-encoded list of vless:// and trojan:// links, one per
// line. Links cannot express failover, so relays simply follow the direct hosts. The external
// links of the user come last.
//
// A list has no groups either. If there is a choice, its first entry therefore repeats the
// host that the server selected for this update, under the name of the auto-selector. The
// weighted shuffle decides anew with each update, which spreads users over the hosts.
func renderURI(p plan) ([]byte, error) {
	var links []string
	if auto := p.auto(); len(p.directs) > 1 {
		link, _, _ := strings.Cut(auto[0].uri, "#")
		links = append(links, link+"#"+url.PathEscape(autoName(auto)))
	}
	for _, n := range p.directs {
		links = append(links, n.uri)
	}
	for _, n := range p.relays {
		links = append(links, n.uri)
	}
	for _, link := range p.external {
		if !slices.Contains(links, link) {
			links = append(links, link)
		}
	}
	if len(links) == 0 {
		return nil, errNoHosts
	}
	return []byte(base64.StdEncoding.EncodeToString([]byte(strings.Join(links, "\n")))), nil
}
