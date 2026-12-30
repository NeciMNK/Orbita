-- +goose Up
-- Stratum Panel initial PostgreSQL 17 schema (Apache-2.0, clean-room).

CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE TABLE admins (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    username      text NOT NULL UNIQUE,
    password_hash text NOT NULL,
    role          text NOT NULL DEFAULT 'viewer' CHECK (role IN ('owner', 'operator', 'viewer')),
    totp_secret   text NOT NULL DEFAULT '',
    totp_enabled  boolean NOT NULL DEFAULT false,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE routing_presets (
    id                    uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name                  text NOT NULL UNIQUE,
    block_quic_udp443     boolean NOT NULL DEFAULT true,
    direct_local_default  boolean NOT NULL DEFAULT true,
    regional_profile      text NOT NULL DEFAULT 'none',
    custom_direct_domains text[] NOT NULL DEFAULT '{}',
    bittorrent_direct     boolean NOT NULL DEFAULT true,
    updated_at            timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE squads (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name              text NOT NULL UNIQUE,
    routing_preset_id uuid REFERENCES routing_presets(id) ON DELETE SET NULL,
    is_default_free   boolean NOT NULL DEFAULT false,
    created_at        timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE speed_tiers (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name         text NOT NULL UNIQUE,
    min_mbps     int NOT NULL DEFAULT 0 CHECK (min_mbps >= 0),
    max_mbps     int NOT NULL DEFAULT 0 CHECK (max_mbps >= 0),
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE users (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    username            text NOT NULL UNIQUE,
    vless_uuid          uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    sub_token           text NOT NULL UNIQUE,
    status              text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled', 'expired', 'limited')),
    expire_at           timestamptz,
    traffic_limit_bytes bigint NOT NULL DEFAULT 0 CHECK (traffic_limit_bytes >= 0),
    traffic_used_bytes  bigint NOT NULL DEFAULT 0 CHECK (traffic_used_bytes >= 0),
    speed_tier_id       uuid REFERENCES speed_tiers(id) ON DELETE SET NULL,
    is_free_plan        boolean NOT NULL DEFAULT false,
    is_trusted          boolean NOT NULL DEFAULT false,
    is_friend           boolean NOT NULL DEFAULT false,
    is_non_paying       boolean NOT NULL DEFAULT false,
    grace_days          int NOT NULL DEFAULT 0 CHECK (grace_days >= 0),
    credit_until        timestamptz,
    telegram_id         bigint UNIQUE,
    calendar_renew      boolean NOT NULL DEFAULT false,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE user_squads (
    user_id  uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    squad_id uuid NOT NULL REFERENCES squads(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, squad_id)
);

CREATE TABLE nodes (
    id                     uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name                   text NOT NULL UNIQUE,
    address                text NOT NULL,
    country_code           text NOT NULL DEFAULT '',
    role                   text NOT NULL DEFAULT 'direct' CHECK (role IN ('direct', 'wl_relay', 'gaming')),
    status                 text NOT NULL DEFAULT 'offline' CHECK (status IN ('online', 'offline', 'degraded')),
    load_score             real NOT NULL DEFAULT 0.0 CHECK (load_score >= 0.0 AND load_score <= 1.0),
    provider_tag           text NOT NULL DEFAULT '',
    daily_egress_alert_gb  int NOT NULL DEFAULT 0 CHECK (daily_egress_alert_gb >= 0),
    agent_version          text NOT NULL DEFAULT '',
    desired_config_version bigint NOT NULL DEFAULT 1,
    applied_config_version bigint NOT NULL DEFAULT 0,
    last_seen_at           timestamptz,
    created_at             timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE inbounds (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    node_id             uuid NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    tag                 text NOT NULL,
    protocol            text NOT NULL,
    listen_port         int NOT NULL CHECK (listen_port >= 1 AND listen_port <= 65535),
    network             text NOT NULL DEFAULT 'tcp',
    security            text NOT NULL DEFAULT 'reality',
    flow                text NOT NULL DEFAULT '',
    transport_params    jsonb NOT NULL DEFAULT '{}'::jsonb,
    reality_target      text NOT NULL DEFAULT '',
    reality_xver        smallint NOT NULL DEFAULT 0,
    reality_private_key text NOT NULL DEFAULT '',
    reality_public_key  text NOT NULL DEFAULT '',
    reality_short_ids   text[] NOT NULL DEFAULT '{}',
    reality_fingerprint text NOT NULL DEFAULT 'firefox',
    sni_pool            text[] NOT NULL DEFAULT '{}',
    settings            jsonb NOT NULL DEFAULT '{}'::jsonb,
    enabled             boolean NOT NULL DEFAULT true,
    created_at          timestamptz NOT NULL DEFAULT now(),
    UNIQUE (node_id, tag)
);

CREATE TABLE hosts (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    inbound_id         uuid NOT NULL REFERENCES inbounds(id) ON DELETE CASCADE,
    name               text NOT NULL,
    domain             text NOT NULL,
    port               int NOT NULL CHECK (port >= 1 AND port <= 65535),
    weight             int NOT NULL DEFAULT 100 CHECK (weight > 0),
    is_whitelist_relay boolean NOT NULL DEFAULT false,
    relay_node_id      uuid REFERENCES nodes(id) ON DELETE SET NULL,
    exit_inbound_id    uuid REFERENCES inbounds(id) ON DELETE RESTRICT,
    decoy_host_id      uuid REFERENCES hosts(id) ON DELETE SET NULL,
    dns_provider       text NOT NULL DEFAULT '',
    dns_zone_id        text NOT NULL DEFAULT '',
    dns_record_id      text NOT NULL DEFAULT '',
    standby_domains    text[] NOT NULL DEFAULT '{}',
    enabled            boolean NOT NULL DEFAULT true,
    created_at         timestamptz NOT NULL DEFAULT now(),
    CHECK (decoy_host_id IS NULL OR decoy_host_id <> id),
    CHECK (
        NOT is_whitelist_relay OR (
            domain ~ '^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$'
            AND domain !~ '^[0-9.]+$'
            AND relay_node_id IS NOT NULL
            AND exit_inbound_id IS NOT NULL
        )
    )
);

CREATE TABLE host_health (
    host_id               uuid NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
    probe_vantage         text NOT NULL DEFAULT 'master',
    is_healthy            boolean NOT NULL DEFAULT true,
    consecutive_failures  int NOT NULL DEFAULT 0,
    consecutive_successes int NOT NULL DEFAULT 0,
    last_rtt_ms           int,
    last_error            text NOT NULL DEFAULT '',
    checked_at            timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (host_id, probe_vantage)
);

CREATE TABLE sub_settings (
    id                    smallint PRIMARY KEY CHECK (id = 1),
    profile_title         text NOT NULL DEFAULT 'Stratum VPN',
    announce_text         text NOT NULL DEFAULT '',
    support_url           text NOT NULL DEFAULT '',
    web_page_url          text NOT NULL DEFAULT '',
    update_interval_hours int NOT NULL DEFAULT 1 CHECK (update_interval_hours >= 1),
    shuffle_enabled       boolean NOT NULL DEFAULT true,
    data_version          bigint NOT NULL DEFAULT 1
);

INSERT INTO sub_settings (id, profile_title) VALUES (1, 'Stratum VPN') ON CONFLICT (id) DO NOTHING;

CREATE TABLE traffic_reports (
    node_id     uuid NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    boot_id     uuid NOT NULL,
    report_seq  bigint NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (node_id, boot_id, report_seq)
);

CREATE TABLE audit_logs (
    id            bigserial PRIMARY KEY,
    admin_id      uuid REFERENCES admins(id) ON DELETE SET NULL,
    action        text NOT NULL,
    resource_type text NOT NULL,
    resource_id   text NOT NULL DEFAULT '',
    payload       jsonb NOT NULL DEFAULT '{}'::jsonb,
    ip_address    text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_users_status ON users(status);
CREATE INDEX idx_inbounds_node_id ON inbounds(node_id);
CREATE INDEX idx_hosts_inbound_id ON hosts(inbound_id);
CREATE INDEX idx_audit_logs_created_at ON audit_logs(created_at DESC);

-- +goose Down
DROP TABLE IF EXISTS audit_logs;
DROP TABLE IF EXISTS traffic_reports;
DROP TABLE IF EXISTS sub_settings;
DROP TABLE IF EXISTS host_health;
DROP TABLE IF EXISTS hosts;
DROP TABLE IF EXISTS inbounds;
DROP TABLE IF EXISTS nodes;
DROP TABLE IF EXISTS user_squads;
DROP TABLE IF EXISTS users;
DROP TABLE IF EXISTS speed_tiers;
DROP TABLE IF EXISTS squads;
DROP TABLE IF EXISTS routing_presets;
DROP TABLE IF EXISTS admins;
