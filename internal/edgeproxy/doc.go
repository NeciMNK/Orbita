// Package edgeproxy makes Nginx the only public TCP listener of a server, on ports 443 and 80.
//
// Data flow: Build (plan.go) turns the cluster Settings (settings.go) and the hosts of one node
// into a Config and the loopback Bindings of its Xray inbounds. Render (render.go) turns the
// Config into two Nginx files. Applier (applier.go) installs them on the server. The master runs
// the first two steps; the agent on the node, or the panel for its own server, the last one.
// DecoySync (decoy.go) separately copies the decoy site from the panel to a node.
//
//	client -> :443 (stream, reads the SNI) -> Reality and TLS inbounds of Xray, still encrypted
//	                                       -> 127.0.0.1:4443 (http, ends TLS) -> WS, XHTTP, panel, subscriptions, decoy
//	client -> :80 (http) -> redirect to HTTPS, or the paths in Settings.Port80Paths
//
// Boundaries: everything that ends up in a file passes a strict allowlist first, because Nginx
// has no general way to escape values and its master process runs as root. The package opens no
// listeners and knows neither nodes nor users. The behavior is specified in
// spec/features/nginx-front-multiplexing.md and spec/features/decoy-site-and-node-owners.md.
package edgeproxy
