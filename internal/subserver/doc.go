// Package subserver serves client subscriptions on their own HTTP listener.
//
// Data flow: http.go authenticates GET <base path>/{token}, applies the rate limits and
// picks a format with DetectFormat. On a cache miss, plan.go renders every host
// through its protocol driver, shuffles them (shuffle.go), and one of xray.go,
// singbox.go, clash.go and uri.go serializes the result. Browsers get the page
// from web.go instead.
//
// Formats can be switched off in Settings: asking for one of them is answered with 404, while
// automatic detection falls back to another format.
//
// naming.go names the entries, perapp.go sends the split tunneling of Android apps.
//
// edge.go is the counterpart for edge nodes: it forwards requests to the masters and, while
// none of them answers, serves the last valid responses from an EdgeCache (edge_cache.go).
//
// Boundaries: the package reads all state through the Source interface and never
// writes any. It is isolated from the admin API: it has no other routes, sets no
// cookies, and its responses never contain database IDs or server-side keys. The
// subscription token is a credential and must not be logged.
package subserver
