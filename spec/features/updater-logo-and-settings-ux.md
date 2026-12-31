# Feature Spec: GitHub Releases Self-Updater, Orbita SVG Logo & Full Panel Settings UX

## 1. Goal

1. Add a **GitHub Releases Update Checker & Self-Updater** (`internal/updater`) that tracks the latest release on `github.com/NeciMNK/Orbita`, displays version & update availability in the UI, and allows owner-only verified 1-click updates (SHA-256 verified binary + `frontend-dist.tar.gz`).
2. Add a custom **Orbita SVG Logo** (`OrbitaLogo.tsx` + `frontend/public/favicon.svg`) across the sidebar, login page, browser favicon, and HTML subscription page.
3. Complete the familiar full-panel UX: live host telemetry on the Dashboard (CPU/RAM/Uptime/Version/Update badge), a unified **Panel Settings** page with tabs, and quick QR-code + 1-click copy subscription links on Users.

## 2. Clean-Room & Dependency Constraints

- Go stdlib + existing `go.mod` dependencies ONLY (zero new Go deps).
- React 19 + Ant Design 6 (`QRCode` is built right into `antd` v6 — zero new npm deps!).
- Follow `AGENTS.md` §3 ("What & Why" Code Commenting Standard).

## 3. GitHub Releases Updater (`internal/updater`)

### Behavior
- Package `internal/updater` (thread-safe `Manager`):
  - Configured with `Repo` (default `"NeciMNK/Orbita"`), `CurrentVersion` (injected via `-ldflags="-X main.version=..."` in `cmd/panel/main.go` and `.github/workflows/release.yml`), `HTTPClient` (wired through `netproxy.Manager` so Panel Outbound Proxy applies!), `BinaryPath`, `StaticDir`.
  - `Check(ctx)` calls `https://api.github.com/repos/{repo}/releases/latest` (with `Accept: application/vnd.github+json`, 15s timeout, bounded body 1 MiB), parses `tag_name`, `html_url`, `published_at`, `body` (truncated safely), and release `assets` (`orbita-panel-linux-{arch}`, `frontend-dist.tar.gz`, `SHA256SUMS`).
  - Semver comparison (`vX.Y.Z` vs `CurrentVersion`, treating `dev` / `0.1.0-dev` as older than any tagged `vX.Y.Z` release): sets `update_available: true` when latest > current.
  - Background checker runs every 6 hours (cancellable via `context.Context`).
  - `Apply(ctx)` (owner-only):
    1. Downloads `SHA256SUMS`, `orbita-panel-linux-{GOARCH}`, and `frontend-dist.tar.gz` into a temp directory under `ORBITA_DATA_DIR/tmp/`.
    2. Strictly verifies SHA-256 checksums of both files against `SHA256SUMS` — aborts immediately on mismatch.
    3. Atomically replaces the panel binary (`0755`) and extracts `frontend-dist.tar.gz` into `ORBITA_STATIC_DIR` (keeping previous `.prev` backup).
    4. Returns status `"applied_restart_required"` (and optionally triggers graceful exit so systemd `Restart=always` boots the new binary cleanly after HTTP response flushes).
- Also add `GET /api/v1/system/metrics` (`viewer`+) returning lightweight host/process telemetry (`version`, `go_version`, `uptime_seconds`, `goroutines`, `mem_alloc_mb`, `host_mem_used_pct`, `host_cpu_pct`, `host_load1` from `/proc/meminfo`, `/proc/loadavg` on Linux with graceful fallback on non-Linux).
- REST API:
  - `GET /api/v1/system/update` (`viewer`+): returns cached update status (`current_version`, `latest_version`, `update_available`, `release_url`, `published_at`, `release_notes`, `checked_at`, `last_error`).
  - `POST /api/v1/system/update/check` (`operator`+): triggers immediate GitHub release check.
  - `POST /api/v1/system/update/apply` (`owner` only): downloads, SHA-256 verifies, swaps binary & frontend, writes audit log.
- Update `.github/workflows/release.yml` so `go build` injects `-ldflags="-s -w -X main.version=${GITHUB_REF_NAME}"` into both `orbita-panel` and `orbita-agent` binaries.
- Add thorough unit tests in `internal/updater` using local `httptest.Server` (semver compare, valid SHA-256 apply, tampered SHA-256 rejection, proxy-client usage).

## 4. Custom Orbita SVG Logo

- Create `frontend/src/components/OrbitaLogo.tsx`: sleek, modern geometric SVG emblem — a dark-space sphere/node with a tilted luminous electric-blue/cyan orbital ring and a bright satellite dot, supporting `size` prop and optional `"Orbita"` wordmark.
- Create `frontend/public/favicon.svg` with the same emblem and link it in `frontend/index.html`.
- Display `<OrbitaLogo />` in:
  - Sidebar header (`App.tsx`)
  - Login page (`LoginPage.tsx`)
  - Inline SVG in `internal/subserver/web.go` (HTML subscription page header)

## 5. Full Panel UX Polish (RU + EN)

- **Dashboard (`DashboardPage.tsx`):**
  - Live system telemetry cards (CPU / Load, RAM, Uptime, Panel Version + "Доступно обновление vX.Y.Z" badge with 1-click check/update link, Active/Total/Expired/Limited Users, Online Nodes, Registered Protocols).
- **Unified Panel Settings (`PanelSettingsPage.tsx`, «Настройки панели»):**
  - Tabbed settings page grouping: Обновления GitHub (current vs latest version, release notes, «Проверить обновления», «Обновить панель»), Прокси панели (`PanelProxy`), Edge Proxy (Порты 443/80), и Подписки (`SubSettings`).
  - Add «Настройки панели» to the sidebar and `Ctrl+K` palette.
- **Users Page (`UsersPage.tsx`):**
  - Add a QR-code button (using Ant Design's built-in `<QRCode />`) and 1-click copy subscription link button for every user, plus traffic progress bar and inline status toggle.
- Localize all new strings cleanly in both `frontend/src/i18n/ru.ts` and `frontend/src/i18n/en.ts`.
