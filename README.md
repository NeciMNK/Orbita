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
│   ├── config/          # Environment & file configuration
│   ├── db/              # sqlc-generated PostgreSQL access layer
│   ├── ports/           # Cross-package interfaces (DNS, Notifier, Cache, Metrics)
│   ├── protocol/        # ProtocolDriver SDK & built-in protocol drivers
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

## License

Licensed under the [Apache License, Version 2.0](LICENSE).
