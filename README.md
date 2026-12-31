# Orbita

**Orbita** is an open-source, clean-room multi-node VPN control plane licensed under **Apache-2.0**.

It combines an out-of-the-box single-binary master (`panel`) and thin stateless node agent (`agent`) architecture with a pluggable protocol driver SDK (`ProtocolDriver`), PostgreSQL 17 storage, OpenAPI-first REST API, and a modern React 19 + Ant Design 6 web UI.

## Key Capabilities

- **Master + Thin Agent Architecture:** `panel` stores state in PostgreSQL 17, serves the admin UI, REST API, webhooks, and isolated subscription server. `agent` is a stateless Go binary that connects outbound to the master over **gRPC + mTLS** and applies versioned desired state.
- **Pluggable Protocol Drivers (`ProtocolDriver`):** Unified Go interface for Xray-native protocols (`VLESS`, `VMess`, `Trojan`, `Shadowsocks-2022`, `WireGuard`, `HTTP/SOCKS`, `Tunnel`), managed sidecars (`Hysteria2`, `TUIC`, `AmneziaWG`, `MTProto`), and external `plugins.d` drivers with automatic JSON Schema UI forms.
- **Squads, Hosts & Multi-Format Subscriptions:** Dedicated subscription HTTP server with weighted load-aware shuffling, `User-Agent` routing (Full Xray JSON, Sing-box JSON, Clash/Mihomo YAML, base64 URI), and user subscription web page.
- **Allowlist & Restrictive-Network Failover:** Client-side `WL_Balancer` (`proxy-decoy` + `proxy-wl` with latency cost penalty), dual transports (`VLESS + XHTTP stream-one + Reality` and `VLESS + WS + TLS`), stateless L4 `realm` relays with short-TTL DNS swap, and end-to-end `HostHealth` probing.
- **Multi-Master HA & Live Topology:** Automatic live SVG cluster topology, PostgreSQL + Patroni + `etcd` leader election with automatic failover/failback.

## Repository Layout

```text
orbita/
├── api/                 # OpenAPI 3.1 contract (openapi.yaml)
├── cmd/
│   ├── panel/           # Master control plane binary
│   └── agent/           # Thin node agent binary
├── db/queries/          # sqlc SQL queries
├── deploy/              # Reverse-proxy & stateless relay deployment templates
├── docs/                # Architecture roadmap & blueprints
├── frontend/            # React 19 + TypeScript + Ant Design 6 + Vite
├── internal/
│   ├── api/             # HTTP router, handlers & access policy
│   ├── auth/            # Password hashing, TOTP, sessions, CSRF, rate limiting & RBAC
│   ├── cluster/         # Leader election among masters
│   ├── config/          # Environment & file configuration
│   ├── db/              # sqlc-generated PostgreSQL access layer
│   ├── homenet/         # Home networks, access rules & tunnel configuration
│   ├── nodecontrol/     # Master-side node hub & node-side sync agent
│   ├── pki/             # Cluster CA & mTLS configuration
│   ├── ports/           # Cross-package interfaces (DNS, Notifier, Cache, Metrics)
│   ├── protocol/        # ProtocolDriver SDK & built-in protocol drivers
│   ├── wlrelay/         # Relay health monitor & Cloudflare DNS provider
│   └── xrayproc/        # Local Xray-core process manager
├── migrations/          # Numbered goose PostgreSQL migrations
└── spec/                # Clean-room behavioral specifications
```

## Admin Login

The panel creates one `owner` account at startup, configured by environment variables:

| Variable | Meaning |
| --- | --- |
| `ORBITA_ADMIN_USER` | Username, default `admin` |
| `ORBITA_ADMIN_PASS` | Password, at least 12 characters. If unset, a random one is generated and logged once per start |
| `ORBITA_ADMIN_TOTP_SECRET` | Base32 secret of at least 128 bits, also added to an authenticator app. If unset, 2FA is off |
| `ORBITA_TRUSTED_PROXIES` | IPs or CIDRs of reverse proxies whose `X-Forwarded-For` is believed. Set it behind a proxy; otherwise all clients share one login rate limit |
| `ORBITA_INSECURE_COOKIES` | `true` allows login over plain HTTP if the browser rejects `Secure` cookies on localhost. Development only |

## Adding Nodes

1. Set `MASTER_ENDPOINTS` on the panel to the public `host:port` of its node listener, for example `panel.example.com:8443`. With several masters, list all of them and copy `$ORBITA_DATA_DIR/pki` to each one.
2. Open "Nodes", choose "Add node" and run the generated command on the server.

| Variable | Used by | Meaning |
| --- | --- | --- |
| `MASTER_ENDPOINTS` | both | Node listeners of all masters in failover order. Without it the panel accepts no nodes; on an agent it overrides the list received when joining |
| `NODE_LISTEN_ADDR` | panel | mTLS listener for agents, default `:8443`. A proxy in front must pass TCP through and not terminate TLS |
| `ORBITA_PUBLIC_URL` | panel | `https://` URL in install commands. Default: the address in the admin's browser |
| `ORBITA_DATA_DIR` | both | Private keys, default `data`. On the panel it contains the cluster CA: back it up, all nodes must join again if it is lost |
| `XRAY_BIN` | agent | Path of the `xray` executable, default `xray` |

The panel keeps nodes in memory for now. After a restart, joined nodes reappear by themselves and keep running their config; open join tokens and node traffic totals are lost.

## Allowlist Relays

Install relays with [`deploy/wl-relay`](deploy/wl-relay/README.md). Publish the subscription server with the templates in [`deploy/reverse-proxy`](deploy/reverse-proxy/README.md).

| Variable | Meaning |
| --- | --- |
| `ORBITA_CLOUDFLARE_API_TOKEN` | API token that may edit DNS records in the relay zones. Without it, `swap-relay-ip` answers 503 |

## Home Networks

A home network connects a private LAN to a node through WireGuard, OpenVPN or L2TP/IPsec. Nobody can reach it until an access rule allows a user or squad. See [`spec/features/home-networks-and-ha.md`](spec/features/home-networks-and-ha.md).

## Multiple Masters

Templates for two masters and a witness are in [`deploy/ha`](deploy/ha/README.md), together with the current limits. `panel cluster status` prints the masters; it reads the same environment variables as the panel and needs `ORBITA_ADMIN_PASS`.

| Variable | Meaning |
| --- | --- |
| `ORBITA_MASTER_PRIORITY` | Rank in the leader election from 0 to 10000, default `100`. The lowest number is preferred |

## Protocol Plugins

At startup, the panel loads external protocol drivers from the manifests in `ORBITA_PLUGINS_DIR` (default `plugins.d`). See [`docs/plugin-sdk.md`](docs/plugin-sdk.md).

## License

Licensed under the [Apache License, Version 2.0](LICENSE).
