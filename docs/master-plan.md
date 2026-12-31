# Orbita — Master Plan (Clean-Room, Apache-2.0)

- **Product Philosophy:** Out-of-the-box ergonomics and rich protocol coverage (fast Go binaries, clear UI, minimal dependencies) combined with a modern Master + Thin Agent architecture (single Master with PostgreSQL, stateless Nodes without DB, single-command node onboarding, Xray Profiles from Master, Squads, Hosts separated from Inbounds, unified user UUID across all nodes, polished subscription web page).
- **License & Openness:** **Apache-2.0** (public repository, strict clean-room implementation without a single line of code from third-party GPL/AGPL panels).
- **Tech Stack:** Go (`panel` + `agent` — two static binaries) + PostgreSQL 17 (`goose` + `sqlc` + `pgx/v5`) + React 19 / TypeScript / Ant Design 6 (MIT) + OpenAPI-first (`api/openapi.yaml`).
- **Detailed Allowlist & Subscriptions Blueprint:** [`allowlist-and-subscriptions-blueprint.md`](allowlist-and-subscriptions-blueprint.md).

---

## 1. Architectural Principles

| Layer | Decision | Rationale |
| --- | --- | --- |
| **Master (`panel`)** | Hosts PostgreSQL DB, UI, REST API, webhooks, subscription server, Telegram bot, health-checker, scheduler. Does **not** proxy user traffic. | Security, fault isolation, clean horizontal scaling |
| **Node (`agent`)** | Thin Go binary without a DB. Connects outbound to the master over **gRPC + mTLS**. Applies versioned desired state and reports idempotent traffic counters + metrics. | No inbound management port required; user traffic survives master downtime |
| **Protocol Driver SDK (`ProtocolDriver`)** | Unified Go interface for Xray-native protocols (`VLESS`, `VMess`, `Trojan`, `SS-2022`, `WireGuard`, `HTTP/SOCKS`, `Tunnel`), managed sidecars (`Hysteria2`, `TUIC`, `AmneziaWG`, `MTProto`), and external `plugins.d` plugins. | Add new protocols without rewriting the core, agent, UI, or subscription engine |
| **Subscriptions** | Dedicated HTTP port / isolated subdomain behind a CDN/edge proxy. In-memory cache keyed by `data_version` + weighted load-aware shuffle + `User-Agent` routing (Full Xray JSON, Sing-box JSON, Clash YAML, base64 URI) + web subscription page. | Isolated from admin UI, resilient under DPI and restrictive networks, universal client support |
| **Allowlist / Restrictive-Network Failover** | Client-side `WL_Balancer` (`proxy-decoy` + `proxy-wl` with latency penalty `cost = 100`, `burstObservatory` 20s HTTPS), dual transports (`XHTTP stream-one + Reality` and `WS+TLS` with DNS-01 multi-domain cert), stateless L4 `realm` relays behind a short-TTL domain (`TTL = 60`, `proxied: false`). | Direct traffic bypasses cloud relays under normal conditions; automatic failover in seconds under allowlist filtering; blocked relay VMs recover via VM replacement + DNS Swap |
| **Live Network Topology (UI)** | Automatic live SVG cluster graph (dark theme with smooth bezier links, CPU/RAM bars, and status dots) driven by DB + live agent telemetry over WebSocket/SSE. | Instant visual awareness of masters, nodes, relays, cascades, and home networks |
| **Multi-Master HA** | 2–3 masters with priorities, shared mTLS CA from day one, PostgreSQL + **Patroni** + `etcd` (with witness for quorum), `keepalived`/DNS, automatic failover (~20s) and failback (~30s) + `panel cluster` CLI and Masters UI page. | Primary master outage does not interrupt panel or subscriptions; primary automatically reclaims leadership on recovery |
| **Extensibility** | OpenAPI-first REST API + HMAC-SHA256 signed webhooks **plus** built-in Telegram bot operating over the same API. | Ready out of the box with built-in bot while supporting any external billing/CRM |

---

## 2. Pluggable Protocol Driver Architecture

Every protocol implements the `ProtocolDriver` contract:

```go
type ProtocolDriver interface {
    ID() string                                          // e.g. "vless", "hysteria2", "my-custom-proto"
    RuntimeKind() RuntimeKind                            // XrayNative | SidecarProcess | ExternalPlugin
    SettingsJSONSchema() []byte                          // JSON Schema -> UI form rendered dynamically
    ValidateInbound(cfg json.RawMessage) error           // strict parameter validation
    RenderServerConfig(in Inbound, users []User) ([]byte, error)
    RenderClient(host Host, user User, format SubFormat) (*ClientOutbound, error)
    HotSyncUsers(ctx context.Context, diff UserDiff) error // gRPC / HTTP API without restart when supported
    CollectTraffic(ctx context.Context) ([]UserTraffic, error)
}
```

- **Tier 1 (Xray-native):** `vless` (Reality / XHTTP stream-one / WS+TLS / gRPC), `vmess`, `trojan`, `shadowsocks-2022`, `wireguard`, `http`, `socks`, `tunnel`.
- **Tier 2 (Managed agent sidecars):** `hysteria2`, `tuic`, `amneziawg`, `mtproto`.
- **Tier 3 (External plugins without rebuilding Orbita):** external driver process configured via `plugins.d/<proto>.json` over loopback HTTP or a Unix socket, exporting its own `SettingsJSONSchema` for automatic UI rendering.

---

## 3. Roadmap & Phase Graph

```mermaid
flowchart TD
    M0["Phase 0: Specs (spec/) & Clean-Room Scaffold + Apache-2.0 CI"]
    M1["Phase 1: Master Core, PostgreSQL, RBAC, ProtocolDriver SDK & Xray Core"]
    M2["Phase 2: Thin Agent (gRPC/mTLS), 1-Command Node Join & Node Profiles"]
    M3["Phase 3: Squads, Hosts, Dynamic Subscriptions & Subscription Web Page"]
    M4["Phase 4: Allowlist Failover (WL_Balancer + decoy, realm L4 Relays, HostHealth, DNS Swap)"]
    M5["Phase 5: 2-Click Cascades, Country Balancer, 15m Sticky, Speed Limits (tc), WARP"]
    M6["Phase 6: Full Protocol Parity (Hy2, TUIC, AWG, MTProto, VMess, SS2022, WG) + Plugin SDK"]
    M7["Phase 7: Home Networks (WG/OpenVPN/L2TP) & Multi-Master HA (Patroni + etcd + keepalived)"]
    M8["Phase 8: Billing/Ledger, Built-in Telegram Bot, Webhooks & Zero-Downtime Migration"]
    M9["Phase 9: E2E Testbed, License Audit & Production Cutover"]

    M0 --> M1
    M1 --> M2
    M1 --> M3
    M2 --> M4
    M3 --> M4
    M2 --> M5
    M1 --> M6
    M5 --> M7
    M3 --> M8
    M4 --> M9
    M5 --> M9
    M6 --> M9
    M7 --> M9
    M8 --> M9
```

---

## 4. Detailed Phase Plan

### Phase 0. Specifications & Repository Bootstrap (Apache-2.0)
1. Public repository under **Apache-2.0** with `LICENSE`, `AGENTS.md` (clean-room role separation, `Sources` provenance in every PR).
2. Author `spec/`:
   - `spec/data-model.md`, `spec/protocol-driver.md`, `spec/node-protocol.md`, `spec/xray-config.md`, `spec/subscriptions.md`, `spec/features/allowlist-bypass.md`.
3. Configure CI: `go test -race`, `golangci-lint`, `go-licenses check` (forbid GPL/AGPL; MPL-2.0 only for unmodified `xray-core`), `license-checker` for npm, live PostgreSQL 17 and `xray run -test`.

### Phase 1. Master Core, PostgreSQL, RBAC & `ProtocolDriver` SDK
1. HTTP server `panel` (OpenAPI-first from `api/openapi.yaml`), `goose` migrations, `sqlc` + `pgx/v5`.
2. Admin security: login + TOTP 2FA, RBAC (`owner` / `operator` / `viewer`), CSRF, login rate-limiting, `Host`-only session cookies, `AuditLog`.
3. `ProtocolDriver` SDK + initial drivers: **VLESS** (`TCP+Reality` with exact pre-verified `sni_pool`, `XHTTP stream-one` with split server/client `xmux` + `xPaddingBytes`, `WS+TLS` with `alpn: http/1.1`) and **Trojan**.
4. Local Xray process manager (`xray -test` preflight, rollback on failure, hot user sync & traffic stats via gRPC API).
5. Base React 19 + Ant Design 6 UI: login, dashboard, users, inbounds (dynamic protocol forms from JSON Schema).
6. Flexible subscription lifecycle:
   - Day & month extensions (`+1`, `+3`, `+7`, `+14`, `+30` days, custom `+N`/`-N`, bulk squad extension `POST /api/v1/users/bulk-extend` with `AuditLog`, `calendar_renew`).
   - Free tier (`FreePlan`) with dedicated squad/limits, one-time-per-Telegram-ID anti-abuse, seamless upgrade without changing subscription URL, plus account flags (`Trusted`, `Friend`, `NonPaying`, `GraceDays`, `Credit`, `SpeedTier`).

### Phase 2. Thin Agent (`agent`), One-Command Node Join & Profiles
1. Stateless `agent` binary connecting outbound over **gRPC + mTLS**, applying versioned desired state across all active `ProtocolDriver`s, reporting health, `load_score`, and idempotent traffic counters.
2. One-click "Add Node" flow with one-time join token (`install-node.sh --join <token>`), automatic mTLS certificate issuance, and geo-detection.
3. Master-managed Xray profiles (outbounds, DNS, routing rules).
4. Auto-update with rollback, Node Restore, and event/metric history.
5. Shared mTLS CA + multi-master endpoint list baked in from day one.
6. Live SVG Topology (`GET /api/v1/topology` + WebSocket/SSE telemetry) and `TrafficUsage` analytics.

### Phase 3. Squads, Hosts, Dynamic Subscriptions & Subscription Web Page
1. Squads and Hosts decoupled from Inbounds.
2. Client `RoutingPreset`: `UDP/443 -> block`, configurable regional direct-routing domain lists (`direct_local_default` + `custom_direct_domains`), `bittorrent` toggle; emitters for Xray, Sing-box, and Clash.
3. Dedicated subscription server + Sub-Edge nodes (`sub_edge` + DNS):
   - Full Xray JSON (`Auto_Balancer` + Entryless Auto-Select, weighted shuffle, exact `sni_pool` selection);
   - Sing-box JSON & Clash/Mihomo YAML (`gopkg.in/yaml.v3`, automatic filtering of unsupported `XHTTP`);
   - base64 URI fallback + `?format=` override;
   - Standard client headers (`profile-title`, `announce`, `subscription-userinfo`, `support-url`, `profile-web-page-url`, `Vary: User-Agent`, `Cache-Control: private, no-store`).
4. User-facing subscription web page (QR code, remaining traffic/expiry, one-tap import buttons, setup guide).

### Phase 4. Allowlist / Restrictive-Network Failover Subsystem
1. Client-side `WL_Balancer` + `decoy` (`proxy-decoy` + `proxy-wl` with `cost = 100`, `expected: 1`, `fallbackTag`, `burstObservatory` every `20s` over HTTPS).
2. Dual transports: `VLESS + XHTTP (stream-one) + Reality` and `VLESS + WS + TLS` (DNS-01 multi-domain cert on exit node + Nginx/Caddy fronting).
3. Stateless L4 relays using `realm` (`deploy/wl-relay/install-relay.sh` with SHA256 verification, `LimitNOFILE=65535`, `tcp_bbr`) for local cloud providers, strictly bound to short-TTL FQDNs (`TTL = 60`, `proxied: false`) with `standby_domains`.
4. End-to-end `HostHealth` VLESS probes + optional regional probe worker (`regional` vantage) + circuit breaker + one-click **Swap Relay IP (DNS Swap)** + daily egress alerts.

### Phase 5. Cascades, AI Domains, Country Balancer, 15m Sticky, Speed Limits, WARP & Full Topology
1. Two-click Cascades (`entry -> exits`) + `FixedExits`.
2. Dedicated `AI Domains` routing with automatic failover (`ai_outage`).
3. Country auto-balancer + 15-minute sticky exit sessions via Xray gRPC API.
4. Per-user & per-group speed limits (`SpeedTiers`, `GroupSpeed`) enforced via `tc` on agent + automated speedtests (`SpeedTestHistory`, `speed_drop`).
5. One-toggle WARP per node/profile ("all traffic" / "selected domains").
6. Automated Let's Encrypt DNS-01 issuance/renewal + "panel outbound via own VPN" mode.
7. Full topology graph including relays, cascades, AI exits, WARP exits, and live edge bandwidth.

### Phase 6. Full Protocol Parity & External Plugin SDK
1. Xray drivers: `VMess`, `Shadowsocks-2022`, `WireGuard`, `HTTP/SOCKS`, `Tunnel`.
2. Managed sidecar drivers: `Hysteria2` (with HTTP auth + Salamander), `TUIC v5`, `AmneziaWG`, `MTProto` (`mtg-multi`).
3. External Plugin Loader (`plugins.d`) + reference custom protocol plugin.

### Phase 7. Home Networks & Multi-Master HA
1. Home networks: `WireGuard` (native Xray), `OpenVPN`, `L2TP/IPsec` + per-user/squad subnet/IP access rules + topology integration.
2. Multi-Master HA: 2–3 prioritized masters + lightweight witness (`etcd` quorum) + PostgreSQL Patroni replication, priority leader election (~20s failover, ~30s automatic failback), `keepalived`/DNS VIP switching, Masters UI page + `panel cluster` CLI.

### Phase 8. Billing/Ledger, Built-in Telegram Bot, Webhooks & Migration
1. `LedgerPage` + `BillingService`: income/expense ledger, plans, duration discounts, `SpeedTiers`, online payment providers, `GraceDays`, `Credit`, `FreePlan`, `Friend`/`Trusted`/`NonPaying`.
2. Signed HMAC-SHA256 webhooks with retries (`user.*`, `payment.succeeded`, `relay.down`).
3. Built-in Telegram bot over the public REST API (with VPN fallback): one-tap free tier, payments, `+N` day extensions, invites, broadcasts, expiry reminders, traffic reports, AI-exit controls.
4. Zero-downtime importer preserving `vless_uuid`, protocol credentials, and `sub_token` so user subscription URLs never change.

### Phase 9. E2E Testbed, License Audit & Production Cutover
1. Full Docker Compose E2E suite (`realm` + CoreDNS + `WL_Balancer` failover + `XHTTP`/`WS+TLS` + cascades + 15m sticky).
2. Final clean-room and license audit (`go-licenses`, `license-checker`, PR provenance check).
3. Staged node migration and DNS cutover with read-only rollback window.
