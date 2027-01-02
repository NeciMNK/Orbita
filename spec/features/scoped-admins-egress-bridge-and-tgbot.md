# Feature Spec: Scoped Admin Accounts, Per-Node Access Policy, Auto Egress Bridge, Trusted Users & Interactive Telegram Bot

## 1. Dynamic Admin Accounts & Node-Scoped Admins (`internal/auth`, `internal/api`, `AccountCard.tsx`)

- Support creating, editing, and deleting panel admin accounts from `#settings/account` (persisted in `state.json`, passwords hashed with PBKDF2-HMAC-SHA256; env-configured owner remains a fallback super-admin):
  - `GET /api/v1/admins` (`owner` only)
  - `POST /api/v1/admins` (`owner` only): `{username, password, role, allowed_node_ids}`
  - `PUT /api/v1/admins/{id}` (`owner` only): update role, password (optional), `allowed_node_ids`, `disabled`
  - `DELETE /api/v1/admins/{id}` (`owner` only; cannot delete self)
- **Roles:** `owner`, `operator`, `node_admin`, `viewer`.
- **Node-Scoped Access (`allowed_node_ids`):**
  - When `allowed_node_ids` is non-empty (e.g., a friend who owns one server in the cluster), that admin can ONLY view, edit, and manage the nodes in `allowed_node_ids` and the hosts/inbounds bound to those nodes. Attempts to modify other nodes, global settings, or other admins return `403 Forbidden`.
  - An empty list means all nodes for an `operator` or `viewer`, but none for a `node_admin`.
  - A `node_admin` may add nodes, which then belong to the account; see `decoy-site-and-node-owners.md`.

## 2. Per-Node & Per-Host Client Access Policy (`internal/api`, `internal/subserver`)

- Add `access_policy` on both `Node` and `Host`:
  - `mode`: `"all"` (default — everyone) or `"allowlist"` (restricted)
  - `allowed_user_ids`: `[]string`
  - `allowed_squad_ids`: `[]string`
- Evaluation rule: when `mode == "allowlist"`, a user may use the node/host if their `user.id` is in `allowed_user_ids` **OR** any of their `squad_ids` is in `allowed_squad_ids` (supporting users-only, groups-only, or both simultaneously!).
- Enforced inside `internal/subserver` when generating Xray, Sing-box, Clash, URI, and HTML subscriptions, and configurable in `NodesPage.tsx` and `HostsPage.tsx`.

## 3. Auto Panel Egress Bridge (`internal/netproxy`, `cmd/panel`)

- When the panel host cannot reach Telegram Bot API (or external APIs) directly, allow enabling **Auto Egress Bridge** (`auto_egress_bridge: true` in `PanelProxy` settings):
  - Automatically ensures a hidden technical internal VPN account (`panel-tech`, marked `is_internal: true`, excluded from billing, traffic limits, and normal user tables) exists on healthy external nodes.
  - Selects a healthy external node where `api.telegram.org` is reachable, starts a local loopback SOCKS5 bridge (`127.0.0.1:<ephemeral_port>`) using the configured `xray` binary (or falls back gracefully if no binary/node is available), and routes `internal/tgbot` (and optionally `netproxy`) through it with automatic node failover if connectivity drops.
  - Exposes live bridge status (`active`, `node_name`, `last_check`, `last_error`) on `GET /api/v1/settings/proxy` and in `PanelProxyCard.tsx` + `TelegramBotCard.tsx`.

## 4. Trusted Users (`is_trusted`) & `Доверенные` Group

- Surface the existing `is_trusted` («Доверенный пользователь») flag directly in `UsersPage.tsx` (create/edit user + badge).
- Add a default `Доверенные` (`slug: "trusted"`, `grants_trusted: true`) group alongside `Админы`, `Для сервера`, `Обычные пользователи`, `Платные` (and if a user belongs to any group with `grants_trusted: true`, their effective `is_trusted` is `true`).

## 5. Fixed Exits Traffic Mode UI & Full Interactive Telegram Bot (`RoutingPage.tsx`, `internal/tgbot`)

- **`RoutingPage.tsx` (Fixed Exits card):**
  - Add inline `Трафик` selector (`Весь трафик` / `Только сайты ИИ` -> `traffic_mode: "all" | "ai_only"`) both when creating a pin and inline in the Fixed Exits table, with clear helper text explaining that `Только сайты ИИ` syncs directly with the AI server button in the Telegram bot.
- **Interactive Telegram Bot Menu (`internal/tgbot`):**
  - Clean-room inline-keyboard menu on `/start` and `/menu`:
    - **Home card:** username, status (active / grace period / free plan / expired / …), traffic used and limit, expiry. It lists neither connections nor the subscription link.
    - **User buttons:** «Подписка» (PNG of the URL as a QR code with the URL to copy in the caption, sent as a separate photo), «Выбор сервера ИИ» (lists available countries/nodes, lets user pin/unpin their AI-only exit directly from Telegram!), «Пригласить друга», «В кредит» and «Напоминания» (both hidden when `hide_billing == true`), «Обновить» (reads the account again and edits the card in place), «Помощь».
    - **Admin buttons (for `AdminIDs`):** «Рассылка», «Продлить клиента», «Статус нод».
    - The QR code uses byte mode, versions 1–6, level L (ISO/IEC 18004), so the URL may have at most 134 bytes. A longer one is sent as text only.
  - Preserve full outage prompt (`PromptPinOutage`: "Подождать" / "Переключить пока") when a user's AI-pinned node goes down.

## 6. Full User Editing & Free Plan Settings UX (`internal/api`, `UsersPage.tsx`, `LedgerPage.tsx`)

- **Edit & Delete User API:**
  - `PUT /api/v1/users/{id}` (`operator`+): updates `username`, `status` (`active` / `disabled`), `expire_at` (or clear to never), `traffic_limit_bytes`, optional `reset_traffic: true` (zeroes `traffic_used_bytes`), `is_free_plan`, `is_trusted`, `is_friend`, `is_non_paying`, `grace_days`, `telegram_id`, `squad_ids`, optional `regenerate_sub_token: true`. Persists in `state.json` and writes audit log (`user.update`).
  - `DELETE /api/v1/users/{id}` (`owner` only): removes user, persists in `state.json`, writes audit log (`user.delete`).
- **`UsersPage.tsx`:**
  - Add inline **«Редактировать»** button (opens full Edit User modal with all fields above + multi-select groups + inline enable/disable toggle) and owner-only **«Удалить»** button with confirmation.
- **Free Plan Settings Card (`LedgerPage.tsx` + `#settings/subscription`):**
  - Add a dedicated, easy-to-find **«Бесплатный тариф»** card in `LedgerPage.tsx` (Plans tab) showing and allowing 1-click editing of the Free Plan (`duration_days`, `traffic_limit_gb`, `speed_tier_id`, `is_free_plan: true`, plus `auto_downgrade_to_free` toggle) so operators immediately see where the Free Plan is configured.

## 7. Per-Group Bound Connections («Привязанные входящие») with Strict Deduplication

- Add `bound_host_ids: []string` to `Squad` (persisted in `state.json`, exposed in `GET/POST/PUT /api/v1/squads`) and optional per-user `bound_host_ids: []string` on `User` (`PUT /api/v1/users/{id}`).
- **Deduplicated Union Rule (`internal/api/subscriptions.go` & `internal/subserver`):**
  - If a user belongs to one or more groups that specify `bound_host_ids` (or has direct `bound_host_ids`), compute the **deduplicated union** of allowed `host.id` values across all of the user's groups and user overrides — **a connection MUST NEVER appear twice** even when multiple groups bind the same host.
  - If a group has empty `bound_host_ids` and no other group restricts hosts, the user receives all enabled hosts permitted by each host/node's `access_policy`.
- **`SquadsPage.tsx` & `UsersPage.tsx` UI:**
  - Add the **«Привязанные входящие»** multi-select tag picker with **«Выбрать всё»** and **«Очистить всё»** buttons right inside the Group create/edit modal (and optionally in the User edit modal).

## 8. Subscription Format Toggles (SUB / JSON / Clash / HTML) & Rich Client Info / Edit Modals

- **Subscription Format Switches (`SubSettings` + `internal/subserver` + `SubFormatsCard.tsx`):**
  - Add boolean toggles to `SubSettings` (default all `true`, persisted in `state.json`):
    - `enable_uri` (`SUB` base64 URI)
    - `enable_json` (`JSON` — Xray / Sing-box JSON)
    - `enable_clash` (`CLASH` — Clash / Mihomo YAML)
    - `enable_html` (HTML subscription page)
  - `internal/subserver` rejects explicitly requested disabled formats with `404` and skips disabled formats during auto-detection (falling back to an enabled format).
  - Surface these 4 switches clearly in `#settings/sub-formats` (`SubFormatsCard.tsx`).
- **3-Tab «Изменить клиента» Modal (`UsersPage.tsx`):**
  - Tab 1 (**Основные**): Username, Traffic limit (GB), IP limit, HWID limit, Expiry date, Comment (`comment`), Multi-select Groups, Telegram ID, and flags (`Бесплатный`, `Доверенный`, `Друг`, `Не платит`).
  - Tab 2 (**Учётные данные**): `UUID`, `ID подписки` (`sub_token`), with 1-click regenerate icons + «Сбросить трафик» button.
  - Tab 3 (**Ссылки**): Optional `external_links: []string` (extra proxy URIs appended to that user's subscription) and `external_sub_urls: []string`.
- **«Информация о клиенте» Modal (`UsersPage.tsx`):**
  - Clean dark-theme detail modal showing: Status, Username, copyable `ID подписки` & `UUID`, Traffic, Expiry, Groups, Comment, Bound Connections summary, plus:
    - **«Информация о подписке»:** rows for each **enabled** format (`SUB`, `JSON`, `CLASH`) with Copy, Download, and QR-code buttons.
    - **«Копировать ссылку»:** list of each bound connection with protocol/transport/security badges + Copy and QR-code buttons.



