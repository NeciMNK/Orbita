# Specification: Allowlist Failover & Dynamic Subscriptions

## 1. Client-Side `WL_Balancer` (Xray JSON)

- Outbounds:
  - `proxy-decoy-<slug>`: direct exit host (preferably on a different exit IP than the relay's exit node).
  - `proxy-wl-<slug>`: allowlist relay host (`is_whitelist_relay = true`).
- Balancer strategy:
  - `type: "leastLoad"`
  - `expected: 1`, `maxRTT: "3s"`, `tolerance: 0.2`
  - `costs: [{"regexp": true, "match": "^proxy-wl-", "value": 100}]` (higher latency multiplier keeps normal traffic on `proxy-decoy`).
  - `fallbackTag: "proxy-wl-<slug>"`
- `burstObservatory`:
  - `Auto_Balancer`: `interval: "3m"`, `sampling: 1`, `timeout: "5s"`.
  - `WL_Balancer`: `interval: "20s"`, `sampling: 2`, `timeout: "4s"`, HTTPS `destination: "https://www.gstatic.com/generate_204"`.

### Unified Failover over All Hosts

Applies when a user has at least one direct host and at least one allowlist relay that the format supports. The per-host entries remain, so that a server can be picked by hand.

- **Xray JSON** — profile `Smart_Auto_WL`, right after the auto-selector:
  - Outbounds: every `proxy-direct-<slug>` and every `proxy-wl-<slug>`.
  - One `leastLoad` balancer with the settings of `WL_Balancer`, selector `["proxy-direct-", "proxy-wl-"]`, `fallbackTag`: the first relay. `burstObservatory` probes both prefixes with `interval: "20s"`, `sampling: 2`, `timeout: "4s"`.
  - The fastest direct host is used while any answers, else the best relay. Until the first probes are done, `fallbackTag` applies.
- **Clash** — `WL-Auto` (`url-test` over all relays, 20 s) and `Smart-Fallback` (`fallback` over `Auto`, `WL-Auto`; 20 s, `lazy: false`), which is the first entry of `PROXY`.
- **Sing-box** — `wl-auto` (`urltest` over all relays, `20s`), right after `auto` in `select`, also if there are only relays. Sing-box has no fallback group, so the user switches by hand.

## 2. Dual Transports

1. **`VLESS + XHTTP (stream-one) + Reality`:**
   - Server config uses `transport_params.server` (`host`, `xPaddingBytes`, `noSSEHeader`, `scMaxEachPostBytes`) and exact `serverNames` from `sni_pool`.
   - Client config uses `transport_params.client` (`extra.xmux`, `xPaddingBytes`) and selects an exact SNI from `sni_pool`.
2. **`VLESS + WS + TLS`:**
   - `alpn: ["http/1.1"]`, DNS-01 multi-domain certificate on exit node covering relay FQDNs, optional Nginx/Caddy fronting.

## 3. Subscription Formats & Headers

- `User-Agent` routing (overridable via `?format=xray|singbox|clash|uri`):
  - `v2rayN`, `v2rayNG`, `Happ`, `v2RayTun` -> `xray`
  - `SFA`, `SFI`, `sing-box`, `Hiddify` -> `singbox` (filters out `XHTTP` hosts; emits allowlist hosts as separate selector entries)
  - `clash`, `mihomo`, `FlClash` -> `clash` (`gopkg.in/yaml.v3`, filters out `XHTTP`, native `fallback` group)
  - `Shadowrocket`, `Streisand`, fallback -> `uri` (base64 `vless://` list)
- Required HTTP response headers: `profile-title` (`base64:...`), `announce` (when set), `subscription-userinfo`, `profile-update-interval`, `support-url`, `profile-web-page-url`, `Vary: User-Agent`, `Cache-Control: private, no-store`, `X-Robots-Tag: noindex, nofollow`.

## 4. Stateless L4 Relays & `HostHealth`

- Relays run `realm` (MIT, SHA256-verified) forwarding TCP ports (`443`, `8443`, `9443`) to the exit node.
- `HostHealth` executes end-to-end VLESS + HTTPS probes from `master` and optional `regional` probe workers without mutating `nodes.status` on the exit node.
- Hysteresis: 3 consecutive failures -> unhealthy; 2 consecutive successes -> healthy. Circuit breaker prevents disabling the last healthy relay in a pool.
- `POST /api/v1/hosts/{id}/swap-relay-ip`: validates public unicast IP, updates DNS A-record with `TTL = 60` and `proxied = false`, writes `AuditLog`, bumps `sub_settings.data_version`.
