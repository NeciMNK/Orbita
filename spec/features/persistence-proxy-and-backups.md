# Feature Spec: Persistence, Scheduled Backups, Outbound Proxy, Legacy Tokens & Release CI

## 1. Legacy 16-Character Subscription Tokens

- Existing deployments migrating to Orbita may have 16-character subscription tokens (`^[A-Za-z0-9_-]{16,128}$`).
- Update `internal/importer` (`tokenPattern`) and `internal/subserver` (token validation) to accept `16` to `128` characters of `[A-Za-z0-9_-]`.
- Newly generated tokens for brand-new users created via `POST /api/v1/users` MUST remain ≥ 22 characters (128-bit CSPRNG).
- Update unit tests in `internal/importer` and `internal/subserver` to verify 16-char tokens are accepted and 15-char tokens are rejected.

## 2. Panel Outbound Proxy (`internal/netproxy`)

### Purpose
Allow operators to route the panel's own outbound HTTPS requests (ACME Let's Encrypt, Cloudflare DNS API, Telegram Bot API, update/version checks) through an HTTP/HTTPS or SOCKS5 proxy (for example, a local VPN client outbound) without touching inbound VPN client traffic or local/LAN node communication.

### Requirements
- Package `internal/netproxy` with thread-safe `Manager`:
  - Config struct `Config`:
    - `Enabled bool` (`json:"enabled"`)
    - `URL string` (`json:"url"`): supports `http://`, `https://`, `socks5://`, `socks5h://` (optional `user:pass@host:port`).
    - `NoProxy []string` (`json:"no_proxy"`): additional CIDR/host suffixes bypassed; private/loopback ranges (`127.0.0.0/8`, `::1/128`, `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `localhost`) are ALWAYS bypassed automatically so cluster/LAN traffic never loops through the proxy.
  - Initialize default config from `ORBITA_OUTBOUND_PROXY` env var (if set, `Enabled = true`) and `ORBITA_OUTBOUND_NO_PROXY`.
  - Implement minimal RFC 1928 SOCKS5 (`socks5://` and `socks5h://`) dialer using Go stdlib `net` (supporting no-auth `0x00` and username/password RFC 1929 `0x02`) + standard `http.ProxyURL` for `http://`/`https://`, so zero external dependencies are needed.
  - Provide `Transport() *http.Transport` and `Client(timeout time.Duration) *http.Client` that dynamically read the current `Config` under `sync.RWMutex`, so toggling the proxy at runtime immediately affects ACME, Cloudflare, and Telegram outbound calls without restarting the panel.
  - Never leak proxy credentials (passwords) in API responses (`GET /api/v1/settings/proxy` masks any password in `url` as `***`) or logs.
- REST API:
  - `GET /api/v1/settings/proxy` (`viewer`+): returns current proxy config (password masked).
  - `PUT /api/v1/settings/proxy` (`owner` only): validates and updates proxy config, persists state, writes audit log entry.
- Wire `netproxy.Manager` into `internal/acme`, `internal/wlrelay` (Cloudflare), and `internal/tgbot`.
- Add a clean "Panel Outbound Proxy" settings card in the UI (e.g., on `ClusterPage.tsx` or `CertificatesPage.tsx` or a dedicated `Settings` section) with Enable toggle, Proxy URL input, No-Proxy list, and Save button.

## 3. Atomic Persistent Storage (`ORBITA_DATA_DIR`)

### Purpose
Ensure all panel state survives process restarts and container reboots without requiring an external database on small single-node or test deployments, while keeping the persistence interface clean for future PostgreSQL wiring.

### Requirements
- New env var `ORBITA_DATA_DIR` (default `/var/lib/orbita` in systemd/installer, or empty for pure in-memory mode in unit tests).
- When `ORBITA_DATA_DIR` is non-empty, `api.Store` loads `<ORBITA_DATA_DIR>/state.json` on startup (if present) and atomically writes `<ORBITA_DATA_DIR>/state.json` after every state-mutating operation (write to temp file in same dir, `Sync()`, `Close()`, `os.Rename()` with `0600` permissions).
- Persisted snapshot (`state.json`, versioned `schema_version: 1`) MUST include:
  - `users`, `hosts` (including `Inbound` config), `squads`, `routing_presets`, `sub_settings`
  - `routing_rules` / `cascades` / `ai_policy` / `warp_policy` / `speed_tiers`
  - `home_networks`, `billing_plans`, `ledger_entries`, `webhooks`
  - `certificates` metadata, `proxy_config`
  - `nodes` (registered agent metadata in `nodecontrol.Registry` so joined nodes remain known across master restarts!)
  - `audit_logs` (capped at most recent 1000 entries to bound file size)
- Must be strictly thread-safe (snapshot marshaled cleanly without holding locks during disk `fsync` if possible, or serialized via a dedicated persist mutex so snapshots are always ordered and never corrupted).
- Graceful handling: if `state.json` does not exist yet on first boot, initialize defaults cleanly. If `state.json` is corrupt, return a clear startup error rather than silently wiping data.

## 4. Scheduled Backups & Restore Verification (`internal/backup`)

- Package `internal/backup` managing timestamped snapshots under `<ORBITA_DATA_DIR>/backups/`:
  - File name format: `orbita-backup-YYYYMMDD-HHMMSS.json` (`0600`), accompanied by SHA-256 checksum verification.
  - Configurable retention (default keep last 14 backups; older backups pruned automatically).
  - Background scheduler (default every 24h when `ORBITA_DATA_DIR` is set, cancellable via `context.Context`).
  - `Verify(backupPath)` reads the snapshot, verifies JSON structure + schema version + SHA-256 checksum, and returns summary counts (users, hosts, nodes, certificates).
- REST API:
  - `GET /api/v1/backups` (`viewer`+): list available backups (id/filename, created_at, size_bytes, sha256, verified).
  - `POST /api/v1/backups` (`operator`+): trigger an immediate backup snapshot + audit log.
  - `POST /api/v1/backups/{id}/verify` (`viewer`+): run integrity verification on a backup and return counts.
- Surface backup list + "Create Backup Now" + "Verify" buttons in the UI (e.g., on `ClusterPage.tsx`).

## 5. GitHub Actions Release Workflow (`.github/workflows/release.yml`)

- Trigger on tag push `v*` (and `workflow_dispatch`).
- Build static Go binaries (`CGO_ENABLED=0`) for:
  - `orbita-panel-linux-amd64`
  - `orbita-panel-linux-arm64`
  - `orbita-agent-linux-amd64`
  - `orbita-agent-linux-arm64`
- Build frontend (`npm ci && npm run build`) and package `frontend-dist.tar.gz`.
- Generate `SHA256SUMS` covering all 5 artifacts.
- Publish a GitHub Release via `softprops/action-gh-release@v2` (using `permissions: contents: write`) matching the exact artifact names expected by `deploy/install.sh`.
