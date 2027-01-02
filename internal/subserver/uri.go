package subserver

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
)

// renameLink returns a share link under another display name.
func renameLink(link, name string) string {
	// The base64 form of VMess has the name inside. An appended fragment would spoil the base64.
	if encoded, ok := strings.CutPrefix(link, "vmess://"); ok {
		var fields map[string]string
		if raw, err := base64.StdEncoding.DecodeString(encoded); err == nil && json.Unmarshal(raw, &fields) == nil {
			fields["ps"] = name
			if raw, err = json.Marshal(fields); err == nil {
				return "vmess://" + base64.StdEncoding.EncodeToString(raw)
			}
		}
	}
	base, _, _ := strings.Cut(link, "#")
	return base + "#" + url.PathEscape(name)
}

// renderURI returns the base64-encoded list of share links, one per line. Links cannot express
// failover, so the hosts are only listed in the order of preference: transit relays, direct
// hosts, allowlist relays. The external links of the user come last.
//
// A list has no groups either. If there is a choice, an entry before the direct hosts therefore repeats the
// one that the server selected for this update, under the name of the auto-selector. The
// weighted shuffle decides anew with each update, which spreads users over the hosts.
func renderURI(p plan) ([]byte, error) {
	var links []string
	for _, n := range p.transits {
		links = append(links, n.uri)
	}
	if auto := p.auto(); len(p.directs) > 1 {
		links = append(links, renameLink(auto[0].uri, autoName(auto)))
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
