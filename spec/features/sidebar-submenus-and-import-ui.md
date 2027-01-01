# Feature Spec: Collapsible Panel Settings & Xray Submenus, Migration Import UI & Dashboard Sparklines

## 1. Goal

Organize all panel and Xray settings into clean, collapsible sidebar submenus with a dedicated footer (Logout + GitHub version link), add a browser-based **Migrate / Import** UI (`POST /api/v1/import/dry-run` & `/apply`), and add lightweight live SVG sparkline charts on the Dashboard.

## 2. Sidebar Navigation Redesign (`frontend/src/App.tsx`)

- **Top header:** `<OrbitaLogo />` + collapse/pin button + `RU / EN` toggle + `Поиск... Ctrl+K` search input.
- **Collapsing:** the arrow button switches between pinned and unpinned; the choice is kept in `localStorage`. An unpinned sidebar is a narrow rail. While the pointer is over it or the keyboard focus is inside it, it opens as an overlay above the page with full labels and submenus; the content does not move.
- **Main items:** Дашборд, Входящие / Подключения, Клиенты, Группы, Финансы, Трафик по периодам, Узлы, Топология, Маршрутизация и Домены ИИ, Домашние сети.
- **Collapsible submenu «Настройки панели»** (Ant Design Menu `children`, supports deep hash links like `#settings/panel`, `#settings/import`):
  1. `Панель` — GitHub updates + Panel Outbound Proxy + Edge Proxy (443/80)
  2. `Учётная запись` — current admin username/role, session expiry, 2FA/security status
  3. `SSL-сертификаты` — ACME DNS-01 certificates manager
  4. `Бэкапы` — Scheduled Backups & SHA-256 verification
  5. `Telegram-бот` — bot status, broadcast groups, reminder overview
  6. `Вебхуки и уведомления` — webhooks management & alert routing overview
  7. `Подписка` — `SubSettingsCard` (title, announce, support URL, public URL, update interval, shuffle)
  8. `Форматы подписок` — per-app split tunneling mode (`off` / `direct` / `proxy`) & package list editor + supported formats summary
  9. `Балансировщики` — auto-balancer, allowlist relay failover & sticky-session overview
  10. `Перенести из` — **Migration Import UI**: paste or upload a JSON bundle, run **«Проверить (Dry-Run)»** (`POST /api/v1/import/dry-run`) showing a clear preview table (`create` / `existing` / `conflict` / `invalid`, `parity_ok`), then click **«Импортировать»** (`POST /api/v1/import/apply`)!
- **Collapsible submenu «Конфигурации Xray»:**
  1. `Основное` — per-node inbound summary & core status
  2. `Балансировщик` — Xray balancer & observatory rules overview
  3. `DNS` — Routing Presets manager (DNS/regional profiles, QUIC UDP/443 block, custom direct domains)
  4. `Расширенный шаблон` — Edge Proxy Nginx 443/80 config preview + protocol JSON schemas
- **Pinned Sidebar Footer:**
  - `Документация API`
  - `Выход` (logout action)
  - GitHub icon + clickable current version (`v0.2.0` from `/api/v1/system/metrics`) linking to `https://github.com/NeciMNK/Orbita/releases`, with an update indicator dot when `update_available === true`.
- Update `CommandPalette.tsx` (`Ctrl+K`) so every submenu item is also searchable and jumpable by keyboard!

## 3. Dashboard Live SVG Sparklines (`frontend/src/pages/DashboardPage.tsx`)

- The panel samples its machine every 5 seconds from its start on and keeps 180 samples (15 minutes). The dashboard polls `GET /api/v1/system/metrics` every 5 seconds and draws the returned `history`; it collects nothing itself.
- Render crisp, zero-dependency inline SVG area sparklines (dark blue/cyan gradient fill, peak label, current value) for:
  - **CPU / Нагрузка (`host_cpu_pct` / `host_load1`)**
  - **Память (`host_mem_used_pct` + `mem_alloc_mb`)**
  - **Аптайм и версия панели** (with live update badge if a newer GitHub release is available).

## 4. Constraints

- Zero new npm dependencies, zero new Go dependencies.
- Full Russian (default) and English localization in `frontend/src/i18n/ru.ts` and `en.ts`.
- Clear "what & why" comments per `AGENTS.md` §3.
