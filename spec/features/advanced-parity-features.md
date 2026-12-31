# Feature Spec: Advanced Operational Parity (Sub-Edge, Smart Alerts, Traffic History, Billing & Node Restore)

## 1. Entryless Auto-Select, Smart Naming & Native Subscription UX (`internal/subserver`, `internal/routing`)

- **Entryless Auto-Select:** Even when no dedicated entry/cascade server is configured, generate an auto-select profile across all active external exit hosts (compatible with Xray JSON, Sing-box, Clash, and client apps like Happ, v2rayN/v2rayNG, and INCY).
  - Honor per-user pinned exits (`FixedExit`), including AI-only pins (restricting the pin strictly to AI domain routes while keeping general traffic on the auto-selector).
  - Auto-name subscription entries cleanly from node country codes + emoji flags + role (e.g., `🇩🇪 DE · Auto`, `🇳🇱 NL · Direct`, `🛡 Relay`).
  - Default `SubSettings.UpdateIntervalHours` to `1` (hourly refresh).
  - Guard oversized per-app split-tunneling HTTP headers on both JSON and URI responses (truncate/omit safely if exceeding header budget rather than failing the response).
  - Enrich the HTML subscription web page (`/sub/{token}?format=html` or browser `Accept: text/html`) with a built-in native connection guide, one-click routing export links, and per-app split-tunneling list.

## 2. Subscription Edge Cache & DNS Failover (`internal/subserver`, `internal/wlrelay`)

- **Edge Subscription Cache (`internal/subserver/edge_cache.go`):**
  - Thread-safe bounded cache allowing edge nodes to store the last valid subscription response per `(token, format)` with TTL and serve cached responses when all masters are unreachable (`X-Orbita-Edge-Cache: hit`).
- **Subscription Domain DNS Failover:**
  - Extend Cloudflare DNS manager with a subscription-domain failover controller: keeps edge nodes OUT of the subscription DNS record while at least one master is healthy, and switches to healthy edge nodes only when all masters fail.
  - Fall back to the ACME certificate Cloudflare API token if no dedicated subscription-DNS token is configured.
  - Enforce strict HTTP timeouts so Cloudflare API stalls never block the control loop.

## 3. Anti-False-Positive Node Health, Peer Probing & Smart Alerts (`internal/nodecontrol`, `internal/alerts`)

- **Peer Probing & Hold Time (`internal/nodecontrol`):**
  - Before marking an unreachable node `offline` / emitting `node.down`, wait a configurable hold time (default `60s`) AND optionally ask healthy peer nodes to probe the suspect node (`POST /api/v1/nodes/{id}/probe-peer`). Only declare `node.down` if the node stays unreachable past the hold window and peer probes fail.
  - Record and display each node's real remote IP address after `--join`.
- **Per-Node Resource Alerts & Speed Drop Recheck (`internal/alerts`):**
  - Configurable per-node CPU% and RAM% thresholds (default e.g. `90%` / `90%`) with configurable `hold_seconds` (default `120s`) before alerting.
  - Speed-drop detection: when a measured speed sample falls significantly below the rolling average, schedule an automatic recheck before firing a `speed_drop` alert.
  - Alert routing: allow dispatching selected alert types not only to admins, but also to targeted client groups or individual users (via Telegram bot / webhooks).

## 4. Traffic History, Monthly Reset & Enhanced Billing (`internal/billing`, `internal/api`, `internal/shaper`)

- **Monthly Traffic Reset & Period History:**
  - Automatic monthly traffic reset for all users, archiving each user's `(period_ym, upload_bytes, download_bytes, total_bytes)` into `traffic_history` before zeroing current period counters.
  - REST API `GET /api/v1/users/{id}/traffic-history` (`viewer`+) and `POST /api/v1/traffic/reset-monthly` (`owner` only).
- **Auto-Downgrade to Free Plan:**
  - Background sweep (and API trigger) moving users whose paid term expired (past `grace_days`) onto the Free Plan (`is_free_plan = true`, default free squad) instead of hard-locking them out when configured.
- **Speed Tiers as Monthly Surcharge & Group Speed Limits:**
  - Allow attaching a `SpeedTier` as a monthly surcharge on a user's billing plan.
  - Support group-level speed limits (`guaranteed_mbps` + `floating_cap_mbps`) and faster speed-cap push interval (`5s` instead of `30s`) in `internal/shaper`.
- **Client Payments API:**
  - `POST /api/v1/billing/payments` (`operator`+) accepting external/client payment records (idempotent by `external_ref`), crediting the ledger, and extending the user's term automatically.
- **Telegram Bot Extensions (`internal/tgbot`):**
  - Broadcast workflow allowing admin to pick target client groups BEFORE composing the message (and clearing input state on publish).
  - Per-client configurable payment reminders (`remind_days_before`).
  - Interactive prompt for users with a pinned AI exit when their pinned server goes down (wait vs. temporary switch).

## 5. Home Network Route Table Isolation (`internal/homenet`)

- For OpenVPN / L2TP home-network gateways, place tunnel routes into a dedicated Linux routing table (`28000 + networkIndex`) used only by the proxy core so the gateway host preserves its own local network routing even when CIDR ranges overlap.
- Generate proxy routing rules that allow explicitly permitted home-network CIDRs to bypass the default private-IP block on `freedom` outbounds, while keeping all other private IPs blocked.

## 6. Off-Site Backup & 1-Step Node Restore (`internal/backup`)

- Extend `internal/backup` with an pluggable `OffsiteUploader` interface (supporting SFTP/command upload configuration without leaking credentials in API responses) and a 1-step node restore bundle generator (`POST /api/v1/nodes/{id}/restore-bundle`) that exports the node's config, mTLS identity metadata, and rejoin command.
- Automatically wire newly issued ACME certificates (`cert_path`, `key_path`) into subscription TLS settings when requested (`apply_to_sub: true`).
