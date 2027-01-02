# Specification: Data Model (PostgreSQL 17)

## 1. Core Entities

- **admins**: `id (uuid)`, `username (unique)`, `password_hash`, `role (owner|operator|viewer)`, `totp_secret`, `totp_enabled`, `created_at`, `updated_at`.
- **users**: `id (uuid)`, `username (unique)`, `vless_uuid (uuid unique)`, `sub_token (text unique, >=128-bit CSPRNG)`, `status (active|disabled|expired|limited)`, `expire_at (timestamptz)`, `traffic_limit_bytes (bigint)`, `traffic_used_bytes (bigint)`, `speed_tier_id`, `is_free_plan`, `is_trusted`, `is_friend`, `is_non_paying`, `grace_days`, `credit_until`, `telegram_id`, `calendar_renew`, `created_at`, `updated_at`.
- **squads**: `id (uuid)`, `name (unique)`, `routing_preset_id (FK -> routing_presets)`, `is_default_free`, `created_at`.
- **nodes**: `id (uuid)`, `name (unique)`, `address`, `country_code`, `role (direct|wl_relay|gaming)`, `status (online|offline|degraded)`, `load_score (real 0.0..1.0)`, `provider_tag`, `daily_egress_alert_gb`, `agent_version`, `desired_config_version`, `applied_config_version`, `last_seen_at`, `created_at`.
- **inbounds**: `id (uuid)`, `node_id (FK -> nodes)`, `tag`, `protocol`, `listen_port`, `network`, `security`, `flow`, `transport_params (jsonb, split into server/client)`, `reality_target`, `reality_xver`, `reality_private_key`, `reality_public_key`, `reality_short_ids (text[])`, `reality_fingerprint`, `reality_mldsa65_seed` / `reality_mldsa65_verify` and `vless_decryption` / `vless_encryption` (so far in `state.json` only), `sni_pool (text[])`, `settings (jsonb)`, `enabled`, `created_at`.
- **hosts**: `id (uuid)`, `inbound_id (FK -> inbounds)`, `name`, `domain (FQDN)`, `port`, `weight (>0)`, `is_whitelist_relay`, `is_transit_relay` (so far in `state.json` only), `relay_node_id (FK -> nodes)`, `exit_inbound_id (FK -> inbounds)`, `decoy_host_id (FK -> hosts, <> id)`, `dns_provider`, `dns_zone_id`, `dns_record_id`, `standby_domains (text[])`, `enabled`, `created_at`.
- **host_health**: composite PK `(host_id, probe_vantage)`, `is_healthy`, `consecutive_failures`, `consecutive_successes`, `last_rtt_ms`, `last_error`, `checked_at`.
- **routing_presets**: `id (uuid)`, `name (unique)`, `block_quic_udp443`, `direct_local_default`, `regional_profile`, `custom_direct_domains (text[])`, `bittorrent_direct`, `updated_at`.
- **sub_settings**: singleton (`id = 1`), `profile_title`, `announce_text`, `support_url`, `web_page_url`, `update_interval_hours`, `shuffle_enabled`, `data_version (bigint)`.
- **audit_logs**: `id (bigserial)`, `admin_id`, `action`, `resource_type`, `resource_id`, `payload (jsonb)`, `ip_address`, `created_at`.

## 2. Integrity Invariants

1. `hosts`: `decoy_host_id IS NULL OR decoy_host_id <> id`.
2. `hosts`: when `is_whitelist_relay = true`, `domain` must match RFC-1123 FQDN (never a raw IPv4/IPv6 address), and both `relay_node_id` and `exit_inbound_id` must be non-null.
3. `hosts`: `is_whitelist_relay` and `is_transit_relay` exclude each other, and `decoy_host_id` must refer to a host with neither.
4. `nodes.load_score` must stay in `[0.0, 1.0]` where `0.0` is idle and `1.0` is saturated.
5. `sub_settings` is strictly a single-row table enforced by `CHECK (id = 1)`.
