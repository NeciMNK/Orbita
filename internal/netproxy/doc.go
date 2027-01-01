// Package netproxy routes the panel's own outbound requests through an HTTP, HTTPS or
// SOCKS5 proxy, for servers from which a certificate authority, Cloudflare or Telegram
// cannot be reached directly.
//
// Data flow: Manager holds the current Config. Transport and Client look it up for every new
// connection, so a change applies at once to all packages that were given a client, without a
// restart. If the panel has a data directory, changes are also saved to a file, which from
// then on replaces the values of the environment.
//
// Bridge (bridge.go) is the way out without a foreign proxy: it runs a local Xray client that
// connects to one of the nodes and offers it as a SOCKS5 listener on loopback. Only requests over
// BridgedTransport use it, and they fall back to the normal route while it is down.
//
// Boundaries: loopback, private and link-local destinations never use the proxy, so cluster
// and LAN traffic cannot loop through it. Traffic of VPN users and of nodes does not pass
// through this package. Proxy URLs may contain a password: it leaves the package only towards
// the proxy itself and the state file. See spec/features/persistence-proxy-and-backups.md.
package netproxy
