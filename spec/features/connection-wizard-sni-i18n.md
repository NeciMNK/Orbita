# Feature Spec: Tabbed Connection Wizard, Auto-Random Defaults, Reality SNI Scanner & RU/EN i18n

## 1. Goal

Make creating VPN connections effortless, fast, and accessible in both **Russian (`ru`)** and **English (`en`)**:
- 6-tab "Create Connection" modal with automatic cryptographically random defaults for every protocol.
- Built-in **Reality SNI Scanner** ("Scan" and "Find Targets") that verifies TLS 1.3, HTTP/2, X25519 key exchange, and valid certificates on candidate domains directly from the panel.
- Sleek dark sidebar with `Ctrl+K` quick search and full `RU` / `EN` localization switcher across every page.

## 2. Backend Tools API (`internal/api/tools.go`, `internal/sniscan`)

All endpoints require authenticated `operator`+ role and use Go stdlib only (`crypto/ecdh`, `crypto/tls`, `crypto/rand`, `net`):

1. **`POST /api/v1/tools/generate-keys`** (`operator`+):
   - Generates fresh cryptographic defaults for a requested protocol:
     - `vless` / `vmess`: UUID v4, random unused port (`10000–60000`), X25519 Reality keypair (`private_key`, `public_key`), 8 random hex `short_ids` (4–16 hex chars), random `spider_x` (`/<12-char>`), random WS/XHTTP path (`/<12-char>`).
     - `trojan` / `hysteria2` / `tuic`: 24-char random URL-safe password + random port.
     - `shadowsocks`: base64 16/32-byte key + random port.
     - `wireguard` / `amneziawg`: X25519 keypair + preshared key + random port.
     - `mtproto`: 32-hex-char secret + random port.

2. **`POST /api/v1/tools/scan-sni`** (`operator`+):
   - Input: `{"target": "example.com:443"}` (validated public FQDN, SSRF-protected — rejects private/loopback/link-local/metadata IPs!).
   - Performs a real TLS 1.3 handshake (`MinVersion: tls.VersionTLS13`, `NextProtos: ["h2", "http/1.1"]`, 5s timeout) and inspects:
     - `tls13`: boolean
     - `h2`: boolean (`NegotiatedProtocol == "h2"`)
     - `x25519`: boolean (`CurveID == tls.X25519` or `X25519MLKEM768`)
     - `cert_valid`: boolean + `issuer`, `san_domains` (DNS names from leaf cert), `latency_ms`
     - `reality_suitable`: boolean (`tls13 && h2 && cert_valid`)

3. **`POST /api/v1/tools/find-sni`** (`operator`+):
   - Input: optional `{"candidates": [...]}` (or uses a curated built-in neutral global list of high-availability TLS 1.3 + H2 CDN/cloud domains such as `www.microsoft.com`, `www.apple.com`, `www.cloudflare.com`, `aws.amazon.com`, `dl.google.com`, `cdn.jsdelivr.net`, `www.oracle.com`, `www.nvidia.com`, `www.amd.com`, `www.cisco.com`).
   - Probes candidates concurrently (bounded to 6 workers, 4s timeout per host) and returns results sorted by `reality_suitable DESC, latency_ms ASC` so the operator can click one target to auto-fill `Target` and `SNI`.

## 3. Frontend: 6-Tab Connection Creation Modal

Upgrade the Host/Connection creation modal (in `HostsPage.tsx` / reusable `ConnectionWizardModal.tsx`) with 6 clean dark-theme tabs:
1. **Basic (`Основное`):** Enable toggle, Remark, Deploy On (node selector), Protocol (all 12 protocols), Listen address, Link address strategy, Subscription order, Exclude from subscriptions, Port (auto-randomized, with note that Nginx 443/80 multiplexing advertises `443` externally), Traffic limit, Reset schedule, Expiry date.
2. **Protocol (`Протокол`):** Protocol-specific fields pre-filled automatically from `/api/v1/tools/generate-keys` on open and on protocol switch, with 1-click regenerate buttons.
3. **Stream (`Поток`):** Network (`tcp`, `ws`, `xhttp`, `grpc`), auto-generated stealth path, host header.
4. **Security (`Безопасность`):** Segmented control `None | TLS | Reality`:
   - `Reality`: Show toggle, `Xver`, `uTLS` fingerprint (`chrome`, `firefox`, `safari`, `ios`, `android`, `edge`, `random`), `Target` (`Цель`) with inline **Scan (`Сканировать`)** and **Find Targets (`Найти цели`)** buttons (opens/shows scored SNI results table with latency & TLS 1.3/H2 badges — clicking a row fills `Target` + `SNI`), `SNI` tag selector, `Short IDs` tag list (8 auto-generated + regenerate icon button), `SpiderX` (auto-generated + regenerate icon button), `Public Key` + `Private Key` (auto-generated + regenerate button).
5. **Sniffing (`Сниффинг`):** Enabled toggle + `http`, `tls`, `quic`, `fakedns` checkboxes.
6. **Advanced Template (`Расширенный шаблон`):** Live JSON preview of the inbound config.

## 4. Frontend: Sidebar Quick Search (`Ctrl+K`) & Full Russian + English i18n

- Create a lightweight, zero-dependency i18n module `frontend/src/i18n/` (`en.ts`, `ru.ts`, React context `useI18n()`):
  - Language switcher (`RU` / `EN`) in the header, persisted in `localStorage` (default `ru` if browser language starts with `ru`, else `en`).
  - Translate sidebar navigation, page titles, table columns, buttons, modals, status badges, and forms cleanly into natural Russian and English.
  - Also pass Ant Design `ConfigProvider` locale (`ruRU` / `enUS` from `antd/locale/*`) so date pickers, tables, and pagination localize automatically!
- Add a **`Поиск... Ctrl+K`** quick-search input at the top of the sidebar that opens a fast keyboard-navigable command palette to jump to any page or setting instantly.

## 5. Additional Pages & Navigation Parity

- **Sidebar Navigation Structure (matching familiar dark-theme workflow):**
  - Top bar: App title (`Orbita`), pin/collapse button, theme/language toggle (`RU` / `EN`), `Поиск... Ctrl+K` search box.
  - Items: Дашборд (`Dashboard`), Входящие / Подключения (`Hosts & Inbounds`), Клиенты (`Users`), Группы (`Squads`), Финансы (`Ledger`), Домены ИИ (`AI Domains`), Трафик по периодам (`Traffic History`), Узлы (`Nodes`), Топология (`Topology`), Маршрутизация (`Routing`), Домашние сети (`Home Networks`), Сертификаты & Nginx 443/80 (`Certificates & Edge Proxy`), Кластер & Бэкапы (`Cluster & Backups`), Конфигурации Xray (`Xray Config`), Журнал аудита (`Audit Logs`), Документация API (`API Docs`).
- **`TrafficHistoryPage.tsx` («Трафик по периодам»):**
  - Displays monthly period traffic history across users (table + summary bar/cards by month `YYYY-MM`, upload/download/total bytes) backed by `GET /api/v1/users/{id}/traffic-history` and an owner-only "Reset Monthly Traffic" action (`POST /api/v1/traffic/reset-monthly`).
- **`XrayConfigPage.tsx` («Конфигурации Xray»):**
  - Displays the rendered Xray JSON configuration preview per node + Edge Proxy Nginx 443/80 preview (`GET /api/v1/settings/edge-proxy/preview`) with copy & syntax-formatted view.
- **API Docs modal/page:** Quick link/viewer for `api/openapi.yaml` endpoints summary.

