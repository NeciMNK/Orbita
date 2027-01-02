# Feature Spec: Automatic Nginx 443/80 Front-End Multiplexing (`internal/edgeproxy`)

## 1. Goal

Automatically configure and manage Nginx as a unified front-end multiplexer on every node so that **all public VPN protocols, subscriptions, and panel web traffic enter exclusively through standard ports `443` and `80`**, while internal Xray / protocol listeners bind strictly to loopback (`127.0.0.1:<internal_port>`). Exposing only ports `443` and `80` with realistic HTTPS fallback behavior minimizes traffic-fingerprinting surface and firewall blocking risk.

## 2. Clean-Room & Dependency Constraints

- Implement purely in Go standard library (`internal/edgeproxy`) — zero new external Go dependencies, zero GPL/AGPL dependencies.
- Reuse `internal/atomicfile` for atomic config writes and backup/rollback.
- Follow `AGENTS.md` §3 ("What & Why" Code Commenting Standard) on every package, exported symbol, security invariant, and state transition.

## 3. Architecture

### 3.1 Port `443/tcp` — Nginx `stream` SNI Router (`ssl_preread on`)
- Nginx listens on `0.0.0.0:443`, and with `enable_ipv6` (default `false`, since Nginx refuses the configuration on a kernel without IPv6) also on `[::]:443`, inside a `stream {}` block with `ssl_preread on;` and inspects `$ssl_preread_server_name` without decrypting Reality/passthrough TLS handshakes:
  - **Reality / Passthrough routes:** Every SNI from each active Reality host's `sni_pool` maps to that inbound's loopback target (`127.0.0.1:<internal_port>`). When `proxy_protocol` is enabled for the route (`xver: 1` or `2`), Nginx emits `proxy_protocol on;` so Xray sees the real client IP.
  - **TLS-terminated HTTP/WS/XHTTP/Panel/Sub domains:** Any domain served by Nginx's own HTTPS server (WS+TLS, XHTTP+TLS, subscription domain, panel domain) maps to `127.0.0.1:<internal_https_port>` (default `127.0.0.1:4443`, `proxy_protocol on`).
  - **Default / unknown SNI (active-probe resistance):** Maps to `127.0.0.1:4443`, which serves a clean decoy HTTPS website (or configured decoy response) instead of exposing proxy errors.

### 3.2 Internal HTTPS (`127.0.0.1:4443`) & Port `80/tcp` — Nginx `http` Block
- **Port `80/tcp`:** Listens on `0.0.0.0:80`, and with `enable_ipv6` also on `[::]:80`. Redirects standard web requests to `https://$host$request_uri` (HTTP `301`), while optionally proxying explicitly configured HTTP-80 WebSocket/XHTTP stealth paths (`port80_paths`) to their loopback Xray listeners.
- **Internal HTTPS (`127.0.0.1:4443 ssl proxy_protocol`):**
  - Uses the node/panel's Let's Encrypt ACME certificate (`fullchain.pem` / `privkey.pem`), TLS 1.2 + TLS 1.3, HTTP/2 enabled, `set_real_ip_from 127.0.0.1; real_ip_header proxy_protocol;`.
  - Multiplexes by `server_name` and `location` path:
    - **WebSocket (`ws`):** `location = <ws_path>` checks `Upgrade: websocket` (returns `404` for plain GET probes) and proxies to `http://127.0.0.1:<internal_port>` with `proxy_http_version 1.1`, `Upgrade`/`Connection` headers, `proxy_buffering off`, long read/send timeouts.
    - **XHTTP (`xhttp`):** `location ^~ <xhttp_path>` proxies with `proxy_http_version 1.1` / HTTP/2, `proxy_buffering off`, `proxy_request_buffering off`, `client_max_body_size 0`.
    - **Subscription server:** proxies to `http://127.0.0.1:8081` (only `/sub/` exposed; `/api/` blocked with `404`).
    - **Panel UI/API:** proxies to `http://127.0.0.1:8080` (with SSE/WebSocket support, `proxy_buffering off`).
    - **Default `/` on VPN domains:** serves the uploaded decoy site (see `decoy-site-and-node-owners.md`), or else a clean minimal decoy HTML page (or `404`), never leaking Orbita headers or backend errors.

### 3.3 Loopback Binding & Public Port `443`/`80` Advertising
- When Nginx front-end multiplexing is enabled (`EdgeProxyConfig.Enabled = true`):
  - Internal Xray inbounds bind to `127.0.0.1:<internal_port>` (automatically allocated in a dedicated loopback range, e.g., `20000–29999`, or using the inbound's `listen_port` on `127.0.0.1` instead of `0.0.0.0`).
  - Subscription generators (`internal/subserver`) automatically advertise public port **`443`** (or **`80`** for explicit HTTP-80 routes) to VPN clients regardless of the internal loopback port, so every client connects strictly on `443`/`80`.
- **Conflict detection:** `Render()` MUST validate and reject:
  - Duplicate SNI entries pointing to two different upstreams.
  - Duplicate `(domain, path)` routes in the HTTP block.
  - Invalid hostnames, paths containing whitespace/CR/LF/semicolons/braces (preventing Nginx config injection!).
  - Non-loopback internal upstream targets (all internal upstreams must be `127.0.0.1:<port>` or `[::1]:<port>`).

## 4. Safe Atomic Applier & Zero-Downtime Reload (`internal/edgeproxy/applier.go`)

- Writes rendered `orbita-stream.conf` and `orbita-http.conf` atomically via `internal/atomicfile`.
- Runs `nginx -t` (preflight syntax validation) BEFORE reloading.
- If `nginx -t` succeeds: runs `nginx -s reload` (zero downtime for active connections).
- If `nginx -t` fails: automatically restores the previous valid config files and returns a clear error without touching the running Nginx process.

## 5. Control Plane, Agent, Installer & UI Integration

- **Config (`internal/config`):** `ORBITA_NGINX_ENABLED` (bool), `ORBITA_NGINX_BIN` (default `nginx`), `ORBITA_NGINX_STREAM_CONF` (default `/etc/nginx/streams-enabled/orbita-stream.conf`), `ORBITA_NGINX_HTTP_CONF` (default `/etc/nginx/conf.d/orbita-http.conf`), `ORBITA_NGINX_HTTPS_INTERNAL_PORT` (default `4443`).
- **REST API (`internal/api`):**
  - `GET /api/v1/settings/edge-proxy` (`viewer`+): returns current Nginx 443/80 multiplexing settings + status.
  - `PUT /api/v1/settings/edge-proxy` (`owner` only): updates settings, persists in `state.json`, writes audit log, triggers node reconcile.
  - `GET /api/v1/settings/edge-proxy/preview` (`viewer`+): returns rendered `stream_conf` and `http_conf` preview for inspection before enabling.
- **Agent (`internal/nodecontrol` + `cmd/agent`):** When `ORBITA_NGINX_ENABLED=true`, applies rendered Nginx configs via `edgeproxy.Applier` during reconcile alongside Xray config updates.
- **Installer (`deploy/install.sh`):** Adds an option when installing Master or Node to enable automatic Nginx 443/80 multiplexing (installs `nginx` + `libnginx-mod-stream` on Debian/Ubuntu, ensures `stream { include /etc/nginx/streams-enabled/*.conf; }` is present in `nginx.conf`).
- **Frontend UI:** Add an **"Edge Proxy (Ports 443 / 80)"** settings card on `CertificatesPage.tsx` (or `ClusterPage.tsx`) with Enable toggle, Decoy domain/HTML option, Public Panel/Sub domains, and "Preview Nginx Config" modal.

## 6. Testing Requirements

- Unit tests in `internal/edgeproxy`:
  - Renders valid `stream` SNI map + `http` WS/XHTTP/Sub/Panel/Decoy blocks for mixed Reality + WS+TLS + XHTTP+TLS hosts.
  - Rejects SNI collisions, duplicate `(domain, path)`, non-loopback upstreams, and Nginx config injection payloads (`;`, `{`, `}`, `\n`, `\r`).
  - `Applier` preflight test with a fake `nginx` runner: verifies atomic write + `nginx -t` + `nginx -s reload` on success, and automatic rollback to previous config when `nginx -t` fails.
- API tests in `internal/api`: `GET/PUT /api/v1/settings/edge-proxy`, RBAC (`owner` only for `PUT`), persistence in `state.json`, and `GET /preview`.
- Subscription tests: verify hosts advertise port `443` when edge-proxy mode is active while internal inbound listens on loopback.
