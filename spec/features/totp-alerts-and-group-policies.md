# Feature Spec: Interactive 2FA Management, Editable Alert Routing & Smart Group Policies

## 1. Interactive 2FA (TOTP) Management (`internal/auth`, `internal/api`, `AccountCard.tsx`)

- Allow enabling and disabling RFC 6238 TOTP 2FA directly from the panel UI (`#settings/account`), persisted in `state.json` (in addition to `ORBITA_ADMIN_TOTP_SECRET` env fallback):
  - `GET /api/v1/auth/totp` (`viewer`+): returns `{"enabled": bool, "source": "store"|"env"|"none", "issuer": "Orbita", "account": "<username>"}` (NEVER returns the secret!).
  - `POST /api/v1/auth/totp/setup` (`owner` / current admin): generates a fresh 20-byte CSPRNG base32 TOTP secret (held as pending until verified), returns `{"secret": "...", "otpauth_uri": "otpauth://totp/Orbita:<user>?secret=...&issuer=Orbita"}`.
  - `POST /api/v1/auth/totp/enable` (`owner` / current admin): verifies a 6-digit TOTP `code` against the pending secret, persists the secret in `state.json`, enables 2FA immediately, writes audit log (`auth.totp.enable`).
  - `POST /api/v1/auth/totp/disable` (`owner` / current admin): verifies a valid 6-digit TOTP `code` (or current password), disables 2FA, clears stored secret in `state.json`, writes audit log (`auth.totp.disable`).
- `AccountCard.tsx`:
  - Displays live 2FA status badge (`Включена` / `Выключена`).
  - "Включить 2FA" button opens setup flow showing `<QRCode value={otpauth_uri} />`, copyable secret key, 6-digit verification code input, and "Подтвердить и включить".
  - "Отключить 2FA" button opens confirmation modal asking for 6-digit TOTP code.

## 2. Editable Alert Routing & Thresholds (`AlertRoutingCard.tsx`)

- Upgrade `AlertRoutingCard.tsx` from read-only to a full interactive editor backed by `GET /api/v1/alerts/config` and `PUT /api/v1/alerts/config` (`owner` only for saving, read-only for `viewer`/`operator`):
  - Editable `InputNumber` fields for: CPU threshold (`%`), RAM threshold (`%`), hold duration (`s`), speed-drop threshold (`%`), speed recheck delay (`s`).
  - Editable per-node override list: add/edit/delete node-specific CPU/RAM/hold thresholds.
  - Editable client/group alert routes list: add/delete routes picking event types, target groups (`squads`), and target users (`users`).
  - "Сохранить" button calling `PUT /api/v1/alerts/config` with success/error toast.

## 3. Auto-Seeded Default Groups (Squads) & Rich Per-Group Policies

### 3.1 Auto-Seeded Default Groups
On fresh boot (when `squads` in `state.json` is empty), automatically seed 4 default groups (all editable by owner):
1. **`Админы`** (`slug: "admins"`, `is_system: true`, `billing_exempt: true`, `hide_billing_ui: true`, `unlimited_while_member: true`, `features: ["all_nodes", "priority_routing", "ai_pin", "home_networks"]`)
2. **`Для сервера`** (`slug: "server"`, `is_system: true`, `billing_exempt: true`, `hide_billing_ui: true`, `unlimited_while_member: true`, `features: ["server_infra", "all_nodes"]`)
3. **`Обычные пользователи`** (`slug: "regular"`, `is_system: true`, `is_default_free: true`, `billing_exempt: false`, `hide_billing_ui: false`, `unlimited_while_member: false`, `monthly_price_cents: 0`, `discount_pct: 0`, `features: []`)
4. **`Платные`** (`slug: "paid"`, `is_system: true`, `billing_exempt: false`, `hide_billing_ui: false`, `unlimited_while_member: false`, `monthly_price_cents: 50000`, `currency: "RUB"`, `discount_pct: 0`, `features: ["all_nodes", "ai_pin", "speed_boost"]`)

### 3.2 Per-Group Policy Fields (persisted in `state.json`)
Extend `Squad` with:
- `slug` (optional string)
- `is_system` (bool)
- `monthly_price_cents` (int64, `>= 0`)
- `currency` (string, e.g. `"RUB"`, `"EUR"`, `"USD"`)
- `discount_pct` (int, `0..100`)
- `billing_exempt` (bool — members do NOT pay)
- `hide_billing_ui` (bool — hide payment/billing UI & reminders for members)
- `unlimited_while_member` (bool — subscription never expires or downgrades while user stays in this group)
- `features` (`[]string` — extra capabilities unlocked by the group: e.g. `all_nodes`, `priority_routing`, `ai_pin`, `home_networks`, `speed_boost`, `unlimited_traffic`, `server_infra`)

### 3.3 Multi-Group Membership & Billing-Exempt Precedence Rule
- A user may belong to **multiple groups simultaneously** (e.g., `Платные` AND `Админы`).
- Compute `EffectiveGroupPolicy` for any user across all groups they belong to:
  - **`billing_exempt`:** `true` if **ANY** of the user's groups has `billing_exempt == true`. **This strictly overrides paying groups**: if a user is in both a paying group (`Платные`) and a non-paying group (`Админы` / `Для сервера` / custom `billing_exempt` group), the user does NOT pay (`effective_price_cents = 0`) and does NOT see billing/payment UI (`hide_billing = true`)!
  - **`hide_billing`:** `true` if `billing_exempt == true` OR any group has `hide_billing_ui == true`.
  - **`unlimited_while_member`:** `true` if any group has `unlimited_while_member == true` (auto-downgrade to Free Plan MUST skip users with `unlimited_while_member == true`, and subscription expiry check treats them as active!).
  - **`discount_pct`:** `100` if `billing_exempt`, otherwise the highest `discount_pct` among the user's groups.
  - **`effective_price_cents`:** `0` if `billing_exempt`, otherwise the lowest positive `monthly_price_cents` among the user's groups reduced by `discount_pct`.
  - **`features`:** deduplicated sorted union of all `features` across the user's groups.
- **API & Bot Integration:**
  - `GET /api/v1/users` includes `squad_ids` and `effective_policy` (`billing_exempt`, `hide_billing`, `unlimited_while_member`, `discount_pct`, `effective_price_cents`, `currency`, `features`).
  - `PUT /api/v1/users/{id}/squads` (`operator`+): sets the list of `squad_ids` for a single user in one request (persisted in `state.json` + audit log).
  - `GET /api/v1/squads`, `POST /api/v1/squads`, `PUT /api/v1/squads/{id}` expose and update all new group policy fields.
  - Telegram bot & HTML subscription page respect `hide_billing` (hiding `/credit` & payment reminders/prompts when `hide_billing == true`) and `unlimited_while_member` (displaying "Бессрочно" / "Never").
- **Frontend UI (`SquadsPage.tsx` & `UsersPage.tsx`):**
  - `SquadsPage.tsx`: full create/edit modal for every group setting (price, currency, discount %, `Не платит` toggle, `Скрыть оплату` toggle, `Бессрочно пока в группе` toggle, multi-select `Доп. функции`, routing preset, members) + clear badges in the table.
  - `UsersPage.tsx`: show each user's group tags + effective badges (`Без оплаты`, `Бессрочно`, `Скидка X%`) + quick **"Группы"** button/modal to assign a user to one or multiple groups directly from the Users table!

## 4. Constraints
- Zero new Go deps, zero new npm deps.
- Full Russian (default) and English localization in `frontend/src/i18n/ru.ts`.
- Unit tests in `internal/api` verifying: 2FA setup/enable/disable round-trip + login enforcement, auto-seeded 4 default groups, multi-group `billing_exempt` precedence overriding `Платные`, `unlimited_while_member` skipping auto-downgrade, and `PUT /api/v1/users/{id}/squads`.
