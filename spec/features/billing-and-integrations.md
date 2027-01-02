# Specification: Billing, Webhooks, Telegram Bot, Import & Static UI (Phase 8)

## 1. Billing

- **Plan**: `id`, `name` (unique), `price_cents`, `currency`, `duration_days` (1-3650; a free plan also allows 0, which means perpetual), `traffic_limit_bytes` (0 = unlimited), `speed_tier_id` (optional), `is_free_plan`. A free plan has price 0. Deleting a speed tier clears it from plans; deleting a plan keeps the ledger entries that name it.
- **LedgerEntry**: `id`, `kind` (`income`, `expense`), `amount_cents` (positive), `currency`, `user_id`, `plan_id` (both optional), `note`, `created_at`. Entries are never changed or deleted; a mistake is corrected with an opposite entry.
- **Payment of a client** (`POST /billing/payments`): `amount_cents` is what the client paid and decides about the term. `net_amount_cents` (default: `amount_cents`, `0 < net <= amount`) is what was received after fees. The income entry has `amount_cents` = net and `gross_amount_cents` = paid. A repetition with the same `external_ref` may omit the net amount, but a different one is a conflict.
- **ServerCost**: `id`, `kind` (`server`, `domain`; missing or empty means `server`), `name`, `node_id` (optional, always empty for a domain), `monthly_cost_cents`, `currency`, `billing_day` (1-31, shorter months use their last day), `next_payment_date` (first unpaid day), `paid_through` (last paid day), `last_term_months`, `term_discounts` (`min_months`, `discount_pct`; a longer term needs a higher discount). The price of `n` months is `n * monthly_cost_cents`, minus the discount of the longest term reached, with half cents rounded up.
- **Payment of a server or domain** (1-120 months): books an expense of the calculated or an explicitly given amount and moves the dates, or does neither. The new term starts at `next_payment_date`; whole months that passed without a payment are skipped. The payment date may be in the past and becomes the date of the entry. Deleting a server keeps its entries.
- Amounts are integers in the minor unit. Totals are kept per currency and never converted.
- A ledger entry only records money. It does not extend the user.
- **Credit** ("pay later"): extends a user by 3 days, at most once per 30 days and user. Users on a free plan, without an expiry or disabled cannot take credit, and a refused request does not start the cooldown.
- **Free plan**: issued at most once per Telegram ID, forever. The first plan with `is_free_plan` is used. The user joins the squads marked `is_default_free`. A perpetual plan (`duration_days` 0) sets no expiry; the monthly traffic limit and the speed tier of the plan limit its use. The tier of the free plan ends with the next payment, which restores the tier from before a downgrade and charges no surcharge for the free one.
- **Free plan gate** (`free_plan_gate` of the billing settings) protects the free plan against bots. It applies to Telegram users without an account:
  - `none` (default, also for older state files): the plan is issued at once.
  - `admin_approval`: `/start` creates a pending request, at most one per Telegram ID and 1000 pending ones in total. An admin approves it, which issues the plan, or rejects it, which is final for the user; an admin can still approve it. An invite code is used up by the request.
  - `deposit`: the bot names the verification deposit (`free_plan_deposit_cents` > 0, `free_plan_deposit_currency`).
  - `either`: both; whichever comes first issues the plan.
  - An unknown gate in the state file is an error, so that damage does not open the plan.
- **Verification deposit** (`POST /billing/free-deposit`): issues the free plan, books an income entry with `is_deposit` (net amount and gross amount as for payments), adds the gross amount to `credit_cents` of the user and approves an open request. A user who already has an account only gets the credit. The same `external_ref` is booked once.
- **Deduction of the credit** (deposit or referral rewards): the first payment whose term is calculated from its amount buys as many days as amount + `credit_cents`, and sets the credit to 0. Price minus deposit therefore buys a full term. The payment reports it as `applied_credit_cents`, the audit log as `credit_applied_cents`; it is not booked as income again. The credit stays if it would have no effect: with explicit `days`, another currency, a user without an expiry, or a result of 0 days.
- **Referral program** (off by default):
  - **Relation**: an account that was created with an invite code stores its inviter (`referred_by_user_id`), also while the program is off. With an approval gate, this happens when the plan is issued. With the deposit gate, the latest valid code that the user sent is used up by the deposit. Deleting the inviter clears the relation.
  - **Level**: the number of existing accounts that a user has referred selects the tier with the highest `min_referrals` that it reaches. The rates of a tier replace the base rates, also if they are 0. At most 20 tiers, each with another `min_referrals`.
  - **Signup reward**: `signup_bonus_cents` of the level, for which the new account counts already.
  - **Payment reward**: `net amount * revenue_share_pct / 100`, rounded down, for each new booking of `POST /billing/payments`. A repeated `external_ref` earns nothing. Deposits and manual ledger entries earn nothing.
  - **Chain** (`max_depth` 1-5, default 1 = direct referrer only): the referrer of a rewarded referrer earns `reward below * sub_referral_pct / 100`, rounded down, for signup and payment rewards alike, and so on upwards. Each referrer's own level decides their `sub_referral_pct`. A tier without the field uses the base value (default 0); a tier with 0 turns it off. The chain ends after `max_depth` referrers, at a user without a referrer, at a reward of 0, or at a user that it has already passed, including the one who paid or signed up. Example with 5% each: C pays 10000, B earns 500, A earns 25.
  - Each event and each audit entry of a reward has its `depth` (1 = direct). `referred_user_id` is the user who paid or signed up, at every depth. In state files from before chains, a missing `max_depth` or `depth` means 1.
  - **Currency**: all rewards have one currency. If the settings name none, the first reward fixes it: that of the payment, or of the oldest paid plan for a signup. Afterwards it cannot change. A payment in another currency earns nothing and leaves an audit entry `referral.skip` for each referrer who would have earned.
  - **Booking**: a reward adds to `referral_earned_cents`, which never falls, and with `credit_to_balance` also to `credit_cents`. A reward is not credited if the user holds a credit in another currency or the credit would exceed the limit for amounts; its event then has `credited: false`. Rewards are no ledger entries.
  - The state file keeps the newest 1000 reward events (`referral_events`); the audit log has `referral.reward`.
- **Grace period**: `grace_days` exists on users and squads, and the largest value counts. Until it is over, an expired user keeps access, is not reported as expired and is not moved to the free plan. Users on a free plan have no grace period.

## 2. Webhooks

- **WebhookEndpoint**: `id`, `url`, `events`, `secret`. The secret has at least 16 characters, is generated if left out, and is returned only by the request that creates the endpoint.
- Events: `user.created`, `user.extended`, `user.expired`, `user.traffic_exceeded`, `payment.succeeded` (each income entry with a user), `relay.down`.
- Body: `{"id", "event", "created_at", "data"}`. `id` stays the same across retries, so receivers can drop duplicates. `data` never contains credentials (`vless_uuid`, `sub_token`).
- Headers: `X-Orbita-Event`, `X-Orbita-Timestamp` (Unix seconds of the attempt) and `X-Orbita-Signature: sha256=<hex>`. The signature is `HMAC-SHA256(secret, timestamp + "." + body)`. Covering the timestamp lets a receiver refuse replayed requests.
- Any 2xx status is a success. Network errors, 408, 429 and 5xx are retried up to 5 attempts with exponentially growing pauses (1 s, doubled, at most 1 min). Other statuses are final. Redirects are not followed.
- Deliveries to one endpoint keep their order. Endpoints do not delay each other. Queues are bounded and in memory.
- **SSRF**: only `https://` URLs without credentials. Loopback, private, link-local, multicast and reserved addresses are refused, both as a literal in the URL and at connect time for the address the name resolved to. Environment proxies are ignored.

## 3. Telegram Bot

- Enabled by `ORBITA_TG_BOT_TOKEN`. Uses long polling, so it needs no public URL. Only one panel may poll with a token.
- `ORBITA_TG_PROXY` (`http`, `https`, `socks5`, `socks5h`) carries all bot traffic if the Bot API is not reachable directly.
- The bot answers in private chats only, because replies contain subscription links. The sender ID supplied by Telegram is the identity.
- `/start [code]`: issues the free plan, or shows the existing account. With a free plan gate (section 1), it says what to do first. A valid invite code is consumed and the inviter noted in the audit log. An invalid code is refused, so that a typing mistake does not lose the invite.
- `/status`: status, remaining traffic, expiry. `/credit`: see section 1. `/invite`: a single-use code, valid 7 days, at most 5 open codes per account. While the referral program is on, the level, the number of friends, the rates (that for sub-referrals only if it is above 0 and `max_depth` above 1), the earnings and the distance to the next level stand above the code, also if no further code can be created. Users with hidden billing see the code only.
- `/extend <user> <days>`: only for the IDs in `ORBITA_TG_ADMIN_IDS`. As with `POST /api/v1/users/{id}/extend`, positive days move a user from the free plan to a paid term that starts now. The plan, speed tier and groups from before a downgrade return, and the traffic limit of the free plan ends. Disabled users stay disabled.

- All texts for users are in Russian, including refusals and reminders.
- «Как подключить» (`m:guide`, for users with an account): recommended apps for iOS, Android, Windows and macOS and three steps (install the app, add the link or scan the QR code, connect). The subscription message mentions it.
- «Подписка» (`m:sub`; `m:qr` from older keyboards does the same): one photo with the QR code, whose caption contains the link as a `code` entity, so that a tap copies it. «Назад» deletes the message. If the link does not fit into the QR code or the upload fails, the link is shown as text.
- Choosing an AI server that is no longer available shows the reason above a fresh list of servers.

## 4. Import

- Bundle: `{"version": 1, "users": [...]}`. User: `username`, `vless_uuid`, `sub_token`, `status` (default `active`), `expire_at` (null = never), `traffic_limit_bytes`, `traffic_used_bytes`, `is_free_plan`, `is_trusted`, `is_friend`, `is_non_paying`, `grace_days`, `telegram_id` (0 = none). Unknown fields are an error: a misspelled `expire_at` would otherwise create a user who never expires.
- `vless_uuid` and `sub_token` are stored verbatim. Tokens need 16-128 base64url characters, the form the subscription server accepts. 16 characters occur in older installations; tokens created by the panel itself have at least 22, which hold 128 bits.
- Result per user: `create`, `exists` (same username, UUID and token; the stored user is not changed), `conflict` (shares only some identifiers with another user), `invalid`. Only `create` changes anything, so an import can be repeated.
- Dry run and apply use the same code. Parity compares UUID, token, expiry, limits and flags with the account behind the token: the projected one in a dry run, the one found through the token index of the subscription server after applying.
- An import sends no webhooks. Free-plan users with a Telegram ID count as having used their free plan.

## 5. Static UI

- With `ORBITA_STATIC_DIR` the panel serves that directory on `/`. Unknown paths outside `/api/` return `index.html`. The directory must contain `index.html`, else the panel does not start. Files outside the directory are not reachable, not even through symbolic links. `index.html`, also as the answer to an unknown path, is sent with `Cache-Control: no-cache, no-store, must-revalidate`, so that an update shows up at once; the hashed files below `assets/` are immutable.

## 6. API

- `/plans` (GET, POST), `/plans/{id}` (DELETE), `/ledger` (GET, POST), `/ledger/servers` (GET, POST), `/ledger/servers/{id}` (PUT, DELETE), `/ledger/servers/{id}/pay` (POST), `/billing/payments` (POST), `/billing/settings` (GET, PUT), `/billing/free-requests` (GET), `/billing/free-requests/{id}/approve` and `/reject` (POST), `/billing/free-deposit` (POST): writing needs owner or operator.
- `/settings/referrals` (GET, PUT): owner only. `/referrals/stats` (GET): owner and operator.
- `/webhooks` (GET, POST), `/webhooks/{id}` (DELETE): owner and operator, also for reading, as URLs often contain tokens.
- `/import/dry-run`, `/import/apply` (POST): owner only, up to 32 MiB.
