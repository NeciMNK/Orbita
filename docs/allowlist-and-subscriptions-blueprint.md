# Blueprint: Allowlist Failover & Dynamic Subscriptions Subsystem

- **Status:** Reviewed & Ready
- **Repository:** `stratum-panel` (Apache-2.0, strict clean-room)
- **External Interfaces (mockable in tests):** `DNSProvider`, `Notifier`, `TrafficReader`, `NodeMetrics`, `CacheInvalidator`.

---

## 1. Version Pin Table

| Component | Target Version | Notes |
| --- | --- | --- |
| Go | `1.24+` | Static `panel` + `agent` binaries |
| PostgreSQL | `17` | `goose` migrations, `sqlc` + `pgx/v5` |
| Xray-core | `>= v25.3.6` (pinned tag in CI) | `XHTTP (stream-one)`, `xmux`, `xPaddingBytes`, `realitySettings.target` |
| Sing-box / Mihomo | Pinned tags in CI | Validation of generated client configs |
| L4 Relay | `realm` (pinned release + SHA256 in `install-relay.sh`) | MIT license, TCP-only stateless forwarder |
| Subscription Cache | In-memory (`sync.Map`/LRU + `data_version`) | No mandatory Redis dependency |
| Frontend | React 19 + Ant Design 6 (MIT) + TypeScript + Vite | Types generated from `api/openapi.yaml` |
| YAML Serializer | `gopkg.in/yaml.v3` (MIT/Apache-2.0) | Strict Clash YAML serialization |

---

## 2. Goals & Global Invariants

### Goals
1. Under normal network conditions, route client traffic directly to the exit node (`proxy-decoy`), avoiding unnecessary cloud relay bandwidth usage.
2. Under ISP allowlist / restrictive filtering, automatically fail over the Xray client to an allowlist relay within 15–60s via `WL_Balancer` (`burstObservatory` over HTTPS + latency penalty `cost = 100`).
3. Recover a blocked cloud relay VM with a single deploy command + DNS A-record update (`TTL = 60`, `proxied: false`) without requiring users to re-import subscriptions (with `standby_domains` if a domain itself is blocked).
4. Serve native client subscription formats by `User-Agent` from an isolated HTTP port/subdomain behind a CDN/edge proxy.

### Global Invariants (Checked in Every PR)
1. **Clean-Room Provenance:** Zero code or internal identifiers copied from third-party panels; every PR lists `Sources` (`spec/...` + official upstream docs).
2. **License Gate:** `go-licenses check` and `license-checker` enforce MIT/Apache-2.0/BSD/ISC (MPL-2.0 only for unmodified `xray-core`); no GPL/AGPL; geodata files are never embedded.
3. **Strict Config Validation:** With `CI=true`, missing `XRAY_BIN` fails tests (`t.Fatal`); all server and client Xray JSON configs pass `xray run -test`.
4. **FQDN-Only Relays:** `is_whitelist_relay = true` rejects raw IPv4/IPv6 addresses in both SQL `CHECK` constraints and Go validation (`netip.ParseAddr`).
5. **Subscription Security:** `sub_token` >= 128-bit CSPRNG, masked in access logs; admin cookies strictly `Host`-only; database UUIDs never exposed in client outbound tags.

---

## 3. Implementation Steps

1. **Step 1 — Specs, PostgreSQL Schema, `sqlc`, OpenAPI & Ports:** `spec/`, `migrations/`, `db/queries/`, `internal/db/`, `api/openapi.yaml`, `internal/ports/`.
2. **Step 2 — Xray Server Config Generator:** `TCP+Reality`, `XHTTP+Reality/TLS` (strict server/client `transport_params` separation), `WS+TLS` (multi-domain DNS-01 certs, `alpn: http/1.1`), exact pre-verified `sni_pool` (no wildcards in Reality).
3. **Step 3 — Client `RoutingPreset` & Rule Emitters:** Configurable regional direct-routing presets (`regional_domains.yaml` + `custom_direct_domains` strict FQDN validation), `UDP/443 -> block`, `bittorrent -> direct`, emitters for Xray, Sing-box, and Clash.
4. **Step 4a — Subscription Server Core (Xray JSON):** Isolated HTTP listener, token/IP rate limiting, in-memory cache by `(user_id, data_version)`, weighted load-aware shuffle, `Auto_Balancer` + `WL_Balancer` (`cost = 100`, `burstObservatory` `20s` HTTPS).
5. **Step 4b — Multi-Format Serializers:** `User-Agent` router + `?format=` override for Sing-box JSON (filtering `XHTTP`), Clash/Mihomo YAML (`gopkg.in/yaml.v3`, native `fallback` group, filtering `XHTTP`), and base64 URI.
6. **Step 5 — Stateless L4 Relay (`realm`), `HostHealth` & DNS Swap:** `deploy/wl-relay/install-relay.sh` (SHA256-verified `realm`, `LimitNOFILE=65535`, `tcp_bbr`), end-to-end VLESS HTTPS probe with `master` + optional `regional` probe vantages, 3/2 hysteresis, last-relay circuit breaker, `POST /api/v1/hosts/{id}/swap-relay-ip` (`TTL = 60`, `proxied = false`, public unicast IP validation, `AuditLog`).
7. **Step 6 — Admin UI & Edge Hardening:** React/AntD editors for Inbounds, Hosts, Routing Presets, and Sub Settings; Nginx/Caddy edge templates for `sub.<domain>` (404 on `/` and `/api/*`, token log masking, CDN header hygiene).
8. **Step 7 — E2E Failover Testbed:** Docker Compose (`panel`, `exit-direct`, `exit-wl`, `wl-relay-1`, `wl-relay-2`, `coredns`) verifying direct routing, automatic `WL_Balancer` failover, and zero-reimport CoreDNS IP swap.
