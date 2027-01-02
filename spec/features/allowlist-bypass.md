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

Hosts form three tiers:

| Tier | Host | Tag prefix | Xray cost | Used |
| --- | --- | --- | --- | --- |
| 1 | Permanent transit relay (`is_transit_relay`) | `proxy-transit-` | `0` | first, which protects the addresses of the direct hosts |
| 2 | Direct host (neither flag) | `proxy-direct-` | `50` | while no transit relay answers |
| 3 | Allowlist relay (`is_whitelist_relay`) | `proxy-wl-` | `100` | while no other host answers |

Unified failover applies when a user has hosts of at least two tiers that the format supports. Empty tiers are left out everywhere. The per-host entries remain, so that a server can be picked by hand.

- **Xray JSON** — profile `Smart_Auto_WL`, or `Smart_Auto` without allowlist relays. It follows the auto-selector, or precedes it if there are transit relays:
  - Outbounds: every host of every tier.
  - One `leastLoad` balancer with the settings of `WL_Balancer`, the tag prefixes as selector and the costs of the table. `fallbackTag`: the first allowlist relay, else the first transit relay. `burstObservatory` probes the same prefixes with `interval: "20s"`, `sampling: 2`, `timeout: "4s"`.
  - Without transit relays, direct hosts have no cost rule, as in earlier versions.
  - Until the first probes are done, `fallbackTag` applies.
  - Costs are weights, not a strict order: Xray sorts by the deviation of the round-trip time times `sqrt(cost)`, and reads a cost of 0 as 1. Transit relays thus lead direct hosts by a factor of 7.1, and direct hosts lead allowlist relays by 1.4, or by 10 if there are no transit relays.
- **Clash** — `Transit-Auto` (`url-test` over all transit relays, 20 s), `WL-Auto` (`url-test` over all allowlist relays, 20 s) and `Smart-Fallback` (`fallback` over `Transit-Auto`, `Auto`, `WL-Auto`; 20 s, `lazy: false`), which is the first entry of `PROXY`. This order is strict.
- **Sing-box** — `transit-auto` and `wl-auto` (`urltest`, `20s`) before and after `auto` in `select`, also if there is only one tier. Sing-box has no fallback group, so the user switches by hand.
- **URI** — links in the order of the tiers, without failover.

### Transit Relay with a Target

A transit relay may name a direct host as its target (`decoy_host_id`). Users who pick that server by hand then still enter through the relay, and connect directly only while it does not answer. The direct host also keeps an entry of its own.

- **Xray JSON** — profile `Transit <name of the target>`, numbered if several relays share the target: balancer `Transit_Balancer` over `proxy-transit-<slug>` (cost 0) and `proxy-direct-<slug>` (cost 50), `fallbackTag`: the relay.
- **Clash** — group `Fallback-<slug of the relay>` (`fallback`; 20 s, `lazy: false`) over the relay and the target.

If the target is missing or the user may not use it, the relay gets a plain entry. No other host replaces the target, because the name would then be wrong.

### Validation

- `is_transit_relay` and `is_whitelist_relay` exclude each other.
- `relay_node_id` is required for an allowlist relay, optional for a transit relay, and refused for a direct host.
- `decoy_host_id` must refer to a direct host, and is refused for a direct host itself.
- The domain of a transit relay may be an IP address. `standby_domains`, health probes and IP swaps exist for allowlist relays only.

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
