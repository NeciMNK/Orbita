package subserver

// This file renders the subscription page for browsers. It is a single document
// without external resources, so it also works where only this host is reachable.

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// importLink opens a client application with the subscription.
type importLink struct {
	Name string
	URL  template.URL
}

// importLinks builds the deep links. subURL consists of a validated host and a
// base64url token, so it contains no character that needs escaping in a path.
//
// template.URL turns off the scheme filter of html/template, which knows only web
// schemes. That is safe because all schemes are constants and the rest is escaped.
func importLinks(subURL, title string) []importLink {
	query := "?url=" + url.QueryEscape(subURL) + "&name=" + url.PathEscape(title)
	return []importLink{
		{"Happ", template.URL("happ://add/" + subURL)},
		{"v2rayNG", template.URL("v2rayng://install-sub" + query)},
		{"v2RayTun", template.URL("v2raytun://import/" + subURL)},
		{"Hiddify", template.URL("hiddify://import/" + subURL + "#" + url.PathEscape(title))},
		{"Clash Verge", template.URL("clash://install-config" + query)},
	}
}

type pageData struct {
	Nonce, Title, Announce, Status string
	Active                         bool
	Used, Limit, Remaining         string // Limit is empty if unlimited
	Expires, ExpiresIn             string // Expires is empty if never
	SubURL, SupportURL             string
	Links                          []importLink
}

var pageTemplate = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<title>{{.Title}}</title>
<style nonce="{{.Nonce}}">
:root { color-scheme: light dark; --line: #8884; --accent: #2563eb; }
body { font: 16px/1.5 system-ui, sans-serif; max-width: 34rem; margin: 0 auto; padding: 1.5rem 1rem; }
h1 { font-size: 1.5rem; margin: 0 0 1rem; overflow-wrap: anywhere; }
h2 { font-size: 1.1rem; margin: 1.5rem 0 .5rem; }
dl { display: grid; grid-template-columns: auto 1fr; gap: .5rem 1rem; margin: 0; padding: 1rem; border: 1px solid var(--line); border-radius: .5rem; }
dt { opacity: .7; } dd { margin: 0; text-align: right; }
.notice { white-space: pre-line; padding: .75rem 1rem; border-left: 4px solid var(--accent); margin: 0 0 1rem; overflow-wrap: anywhere; }
.links { display: grid; grid-template-columns: repeat(auto-fit, minmax(9rem, 1fr)); gap: .5rem; }
.links a, button { display: block; padding: .7rem; border: 0; border-radius: .5rem; background: var(--accent); color: #fff; font: inherit; text-align: center; text-decoration: none; cursor: pointer; }
input { box-sizing: border-box; width: 100%; padding: .6rem; margin-bottom: .5rem; font: inherit; border: 1px solid var(--line); border-radius: .5rem; }
button { width: 100%; }
</style>
</head>
<body>
<h1>{{.Title}}</h1>
{{if .Announce}}<p class="notice">{{.Announce}}</p>{{end}}
<dl>
<dt>Status</dt><dd>{{.Status}}</dd>
<dt>Traffic used</dt><dd>{{.Used}}{{if .Limit}} of {{.Limit}}{{end}}</dd>
<dt>Traffic remaining</dt><dd>{{.Remaining}}</dd>
<dt>Expires</dt><dd>{{if .Expires}}{{.Expires}} ({{.ExpiresIn}}){{else}}Never{{end}}</dd>
</dl>
{{if .Active}}
<h2>Import into an app</h2>
<div class="links">{{range .Links}}<a href="{{.URL}}">{{.Name}}</a>{{end}}</div>
<h2>Subscription link</h2>
<input id="link" readonly value="{{.SubURL}}" aria-label="Subscription link">
<button id="copy" type="button">Copy link</button>
<p>This link is personal. Anyone who has it can use your subscription.</p>
{{end}}
{{if .SupportURL}}<p><a href="{{.SupportURL}}" rel="noopener noreferrer">Contact support</a></p>{{end}}
<script nonce="{{.Nonce}}">
(function () {
  var button = document.getElementById('copy'), link = document.getElementById('link');
  if (!button) return;
  function done() { button.textContent = 'Copied'; setTimeout(function () { button.textContent = 'Copy link'; }, 2000); }
  // The clipboard API is missing in some in-app browsers; selecting the text and
  // using the old command still works there.
  function legacy() { link.focus(); link.select(); if (document.execCommand('copy')) done(); }
  button.addEventListener('click', function () {
    if (navigator.clipboard) navigator.clipboard.writeText(link.value).then(done, legacy); else legacy();
  });
})();
</script>
</body>
</html>
`))

// formatBytes renders a byte count with binary units.
func formatBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", max(n, 0))
	}
	value, unit := float64(n)/1024, 0
	for value >= 1024 && unit < 5 {
		value /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f %ciB", value, "KMGTPE"[unit])
}

// formatRemaining renders the time until expiry in whole days, or hours on the last
// day.
func formatRemaining(d time.Duration) string {
	plural := func(n int, unit string) string {
		if n == 1 {
			return fmt.Sprintf("1 %s left", unit)
		}
		return fmt.Sprintf("%d %ss left", n, unit)
	}
	switch {
	case d <= 0:
		return "expired"
	case d < time.Hour:
		return "less than an hour left"
	case d < 24*time.Hour:
		return plural(int(d.Hours()), "hour")
	default:
		return plural(int(d.Hours()/24), "day")
	}
}

// wantsPage reports whether the request comes from a browser. Known VPN clients are
// excluded even if they accept HTML, as some do because they embed a web view.
func wantsPage(r *http.Request) bool {
	if r.URL.Query().Has("format") || !strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html") {
		return false
	}
	_, isClient := matchClient(r.UserAgent())
	return !isClient
}

// servePage writes the subscription page. It is also shown to users who are expired or
// disabled, since it tells them why their connection stopped.
func (h *handler) servePage(w http.ResponseWriter, account Account, settings Settings, subURL string) {
	data := pageData{
		// The nonce allows exactly the inline style and script above and nothing that
		// might be injected.
		Nonce: rand.Text(),
		Title: settings.ProfileTitle, Announce: settings.AnnounceText, Status: account.Status, Active: account.Active(),
		Used: formatBytes(account.TrafficUsedBytes), Remaining: "Unlimited",
		SubURL: subURL, SupportURL: settings.SupportURL, Links: importLinks(subURL, settings.ProfileTitle),
	}
	if limit := account.TrafficLimitBytes; limit > 0 {
		data.Limit = formatBytes(limit)
		data.Remaining = formatBytes(max(limit-account.TrafficUsedBytes, 0))
	}
	if account.ExpireAt != nil {
		data.Expires = account.ExpireAt.UTC().Format("2 Jan 2006 15:04 UTC")
		data.ExpiresIn = formatRemaining(account.ExpireAt.Sub(h.now()))
	}
	var b bytes.Buffer
	if err := pageTemplate.Execute(&b, data); err != nil {
		h.Logger.Error("render subscription page", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Content-Security-Policy", fmt.Sprintf(
		"default-src 'none'; style-src 'nonce-%[1]s'; script-src 'nonce-%[1]s'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
		data.Nonce))
	h.write(w, b.Bytes())
}
