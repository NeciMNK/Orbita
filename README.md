# Orbita

[English](README.md) | [Русский](README.ru.md)

**Orbita** is an open-source, clean-room multi-node VPN control plane licensed under **Apache-2.0**.

It combines an out-of-the-box single-binary master (`panel`) and thin stateless node agent (`agent`) architecture with a pluggable protocol driver SDK (`ProtocolDriver`), PostgreSQL 17 storage, OpenAPI-first REST API, and a modern React 19 + Ant Design 6 web UI.

## Quick Install (1 Command)

In a root shell (`sudo -i`) on a Linux server with systemd (amd64 or arm64):

```bash
bash <(curl -Ls https://raw.githubusercontent.com/NeciMNK/Orbita/main/deploy/install.sh)
```

The installer asks what the server should be: **master panel**, **standby master**, **proxy node** or **L4 relay**. For a master it asks for ports, admin account, two-factor login, node address and HTTPS mode, verifies the downloads with SHA-256, starts the panel and prints the URL and credentials.

> The panel keeps its state in `$ORBITA_DATA_DIR/state.json` and not in PostgreSQL yet, see [State & Backups](#state--backups).

Then manage the panel with the `orbita` command:

```text
  1) Status & health                    6) Cluster status
  2) Start / restart / stop             7) Back up CA & configuration
  3) Live logs                          8) Update Orbita
  4) Reset admin password               9) Uninstall Orbita
  5) Change panel / subscription ports  0) Exit
```

Every entry is also a direct command, for example `orbita status`, `orbita restart` or `orbita logs`; see `orbita help`.

For automation, pass everything as flags (`--help` lists them). Without a password in `ORBITA_ADMIN_PASS` or `--admin-pass-file`, one is generated and printed:

```bash
bash deploy/install.sh --role master --non-interactive \
  --master-address panel.example.com --public-url https://panel.example.com
```

`--local-bin <dir>` and `--local-dist <dir>` install your own build instead of a release. A relay also needs the checksum of `realm`, see [`deploy/wl-relay`](deploy/wl-relay/README.md).

## Key Capabilities

- **Master + Thin Agent Architecture:** `panel` stores state in PostgreSQL 17, serves the admin UI, REST API, webhooks, and isolated subscription server. `agent` is a stateless Go binary that connects outbound to the master over **gRPC + mTLS** and applies versioned desired state.
- **Pluggable Protocol Drivers (`ProtocolDriver`):** Unified Go interface for Xray-native protocols (`VLESS`, `VMess`, `Trojan`, `Shadowsocks` classic and 2022, `WireGuard`, `HTTP/SOCKS/Mixed`, `Tunnel`), managed sidecars (`Hysteria2`, `TUIC`, `AmneziaWG`, `MTProto`), and external `plugins.d` drivers with automatic JSON Schema UI forms.
- **Squads, Hosts & Multi-Format Subscriptions:** Dedicated subscription HTTP server with weighted load-aware shuffling, `User-Agent` routing (Full Xray JSON, Sing-box JSON, Clash/Mihomo YAML, base64 URI), and user subscription web page.
- **Allowlist & Restrictive-Network Failover:** Client-side `WL_Balancer` (`proxy-decoy` + `proxy-wl` with latency cost penalty), dual transports (`VLESS + XHTTP stream-one + Reality` and `VLESS + WS + TLS`), stateless L4 `realm` relays with short-TTL DNS swap, and end-to-end `HostHealth` probing.
- **Multi-Master HA & Live Topology:** Automatic live SVG cluster topology, PostgreSQL + Patroni + `etcd` leader election with automatic failover/failback.

## Repository Layout

```text
orbita/
├── api/                 # OpenAPI 3.1 contract (openapi.yaml)
├── cmd/
│   ├── panel/           # Master control plane binary
│   └── agent/           # Thin node agent binary
├── db/queries/          # sqlc SQL queries
├── deploy/              # Installer, management menu & deployment templates
├── docs/                # Architecture roadmap & blueprints
├── frontend/            # React 19 + TypeScript + Ant Design 6 + Vite
├── internal/
│   ├── api/             # HTTP router, handlers & access policy
│   ├── auth/            # Password hashing, TOTP, sessions, CSRF, rate limiting & RBAC
│   ├── billing/         # Plans, ledger, credit, free-plan & referral rules, hosting provider APIs
│   ├── cluster/         # Leader election among masters
│   ├── config/          # Environment & file configuration
│   ├── db/              # sqlc-generated PostgreSQL access layer
│   ├── dns/             # Automatic host names of nodes
│   ├── homenet/         # Home networks, access rules & tunnel configuration
│   ├── importer/        # User import that keeps UUIDs & subscription tokens
│   ├── netguard/        # Address rules against server-side request forgery
│   ├── nodecontrol/     # Master-side node hub & node-side sync agent
│   ├── pki/             # Cluster CA & mTLS configuration
│   ├── ports/           # Cross-package interfaces (DNS, Notifier, Cache, Metrics)
│   ├── protocol/        # ProtocolDriver SDK & built-in protocol drivers
│   ├── tgbot/           # Built-in Telegram bot
│   ├── webhooks/        # Signed webhook delivery
│   ├── wlrelay/         # Relay health monitor & Cloudflare DNS provider
│   └── xrayproc/        # Local Xray-core process manager
├── migrations/          # Numbered goose PostgreSQL migrations
└── spec/                # Clean-room behavioral specifications
```

## Deployment

[`deploy/panel`](deploy/panel) contains a `Dockerfile`, a hardened systemd unit and a documented environment file; the usage is described at the top of each file. Go through [`docs/verification-checklist.md`](docs/verification-checklist.md) before a release: it also lists what still prevents production use.

## Admin Login

The panel creates one `owner` account at startup, configured by environment variables:

| Variable | Meaning |
| --- | --- |
| `ORBITA_ADMIN_USER` | Username, default `admin` |
| `ORBITA_ADMIN_PASS` | Password, at least 12 characters. If unset, a random one is generated and logged once per start |
| `ORBITA_ADMIN_TOTP_SECRET` | Base32 secret of at least 128 bits, also added to an authenticator app. If unset, 2FA is off |
| `ORBITA_TRUSTED_PROXIES` | IPs or CIDRs of reverse proxies whose `X-Forwarded-For` is believed. Set it behind a proxy; otherwise all clients share one login rate limit |
| `ORBITA_INSECURE_COOKIES` | `true` allows login over plain HTTP if the browser rejects `Secure` cookies on localhost. Development only |

## Secret Paths

The panel can run below a secret path such as `/k9m2x7p4q1w8/`. Every other address then answers a plain 404, except for the health check of programs on the server itself. Subscription links can get a path of their own instead of `/sub`. The installer suggests random paths for a new panel; an owner changes them under Panel settings, "Secret paths", without a restart.

- The variables `ORBITA_PANEL_PATH` and `ORBITA_SUB_PATH` only apply until the panel has stored its paths at the first start.
- `orbita status` shows the path if you have lost it.
- After a change, old subscription links and install commands stop working. On masters that joined this panel, change `leader_url` in `$ORBITA_DATA_DIR/cluster.json` and restart them.
- A reverse proxy of your own must forward the new subscription path. The Nginx that Orbita manages follows within about ten seconds.
- The panel must serve the web UI itself (`ORBITA_STATIC_DIR`).

## Adding Nodes

1. Set `MASTER_ENDPOINTS` on the panel to the public `host:port` of its node listener, for example `panel.example.com:8443`. With several masters, list all of them and copy `$ORBITA_DATA_DIR/pki` to each one.
2. Open "Nodes", choose "Add node" and run the generated command on the server.

| Variable | Used by | Meaning |
| --- | --- | --- |
| `MASTER_ENDPOINTS` | both | Node listeners of all masters in failover order. Without it the panel accepts no nodes; on an agent it overrides the list received when joining |
| `NODE_LISTEN_ADDR` | panel | mTLS listener for agents, default `:8443`. A proxy in front must pass TCP through and not terminate TLS |
| `ORBITA_PUBLIC_URL` | panel | `https://` URL in install commands. Default: the address in the admin's browser |
| `ORBITA_PANEL_PATH`, `ORBITA_SUB_PATH` | panel | Initial secret base paths of the panel (default `/`) and of subscription links (default `/sub`). See [Secret Paths](#secret-paths) |
| `ORBITA_DATA_DIR` | both | State and private keys, default `data`. On the panel it also contains the cluster CA: back it up, all nodes must join again if it is lost |
| `XRAY_BIN` | agent, panel | Path of the `xray` executable, default `xray`. The panel needs it only for the auto egress bridge |

Joined nodes, their configs and traffic totals survive a restart of the panel; open join tokens do not.

With "Automatic subdomains" under "Panel settings", new nodes get the next free name of their country, for example `de-node-1.example.com`. With a Cloudflare API token and zone ID, the panel also creates the A and AAAA records. An existing record with that name is overwritten, so use a template that no other servers follow. The token is stored in `state.json` and its backups. See [`spec/features/dns-auto-provisioning.md`](spec/features/dns-auto-provisioning.md).

An owner can upload a web site as `.tar.gz` or `.zip` under "Panel settings" → "Decoy site archive". Nodes that were installed with `--nginx` deploy it to `/var/www/orbita-decoy` within about a minute. Nodes installed by an older version first need `-/var/www` at the end of `ReadWritePaths` in `/etc/systemd/system/orbita-agent.service.d/nginx.conf`, then `systemctl daemon-reload` and a restart of `orbita-agent`. The archive is not part of the backups. See [`spec/features/decoy-site-and-node-owners.md`](spec/features/decoy-site-and-node-owners.md).

If a server is lost, choose "Restore Bundle" on the "Nodes" page (owners only) and run the command on the replacement. It takes over the ID, settings and config of the node. The bundle contains no private keys; the command contains a single-use token that is valid for one hour.

## State & Backups

The panel writes users, hosts, settings, nodes, billing and the newest 1000 audit entries to `$ORBITA_DATA_DIR/state.json` (mode `0600`) before it answers a change. Traffic counters and logins follow within about two seconds. If the file is damaged, the panel refuses to start instead of replacing it.

Every 24 hours, and with "Create Backup Now" on the "Cluster" page, it saves a verified copy as `backups/orbita-backup-YYYYMMDD-HHMMSS.json` with a `.sha256` file. To restore one, stop the panel, copy the backup over `state.json`, keep the owner and mode of the file, and start the panel.

A backup contains credentials of users and hosts in clear text. It does **not** contain `pki/` (cluster CA), `certs/` (TLS keys) and `proxy.json`; save these with `orbita backup`. The checksum detects damage, not a deliberate forgery.

| Variable | Meaning |
| --- | --- |
| `ORBITA_BACKUP_KEEP` | Number of backups kept, default `14` |
| `ORBITA_BACKUP_SFTP_URL` | Copies each backup to `sftp://user@host:port/directory` with the `sftp` program of OpenSSH. The directory must exist; passwords are not supported |
| `ORBITA_BACKUP_SFTP_KEY` | Private key file for the SFTP target |
| `ORBITA_BACKUP_SFTP_KNOWN_HOSTS` | File with the host key of the SFTP target. Unknown hosts are refused |
| `ORBITA_BACKUP_COMMAND` | Alternative to SFTP: a program with arguments, separated by spaces and run without a shell. The paths of the backup and its checksum file are appended. It does not see variables that start with `ORBITA_` |

## Allowlist Relays

Install relays with [`deploy/wl-relay`](deploy/wl-relay/README.md). Publish the subscription server with the templates in [`deploy/reverse-proxy`](deploy/reverse-proxy/README.md).

| Variable | Meaning |
| --- | --- |
| `ORBITA_CLOUDFLARE_API_TOKEN` | API token that may edit DNS records in the relay zones. Without it, `swap-relay-ip` answers 503 |

## TLS Certificates & Outbound Proxy

"Certificates" in the web UI issues Let's Encrypt certificates, including wildcards, through Cloudflare DNS and renews them 30 days before they expire. The files are written to `$ORBITA_DATA_DIR/certs/<id>/` as `fullchain.pem` and `privkey.pem`. The panel does not reload a web server that uses them. A Cloudflare token entered with a certificate is stored in the same directory with mode `0600`, because renewals need it.

With `"apply_to_sub": true` in `POST /api/v1/certificates` or `POST /api/v1/certificates/{id}/renew`, the subscription server uses the certificate as soon as it is issued, and follows its renewals without a restart. This needs the additional HTTPS listener below; the plain listener for a reverse proxy stays as it is.

| Variable | Meaning |
| --- | --- |
| `ORBITA_SUB_TLS_LISTEN_ADDR` | Address of an HTTPS listener for subscriptions, for example `:8444`. Default: none. Without an assigned certificate its handshakes fail |
| `ORBITA_CF_API_TOKEN` | Default Cloudflare token for certificates. It needs permission to edit DNS records |
| `ORBITA_OUTBOUND_PROXY` | `http`, `https`, `socks5` or `socks5h` URL for the panel's own requests to Let's Encrypt, Cloudflare and Telegram |
| `ORBITA_OUTBOUND_NO_PROXY` | Comma-separated CIDRs and host names that are reached directly. Private networks always are |

A proxy saved in the web UI is kept in `$ORBITA_DATA_DIR/proxy.json` and wins over both variables. `ORBITA_TG_PROXY` wins over it for the bot.

## Home Networks

A home network connects a private LAN to a node through WireGuard, OpenVPN or L2TP/IPsec. Nobody can reach it until an access rule allows a user or squad. See [`spec/features/home-networks-and-ha.md`](spec/features/home-networks-and-ha.md).

## Multiple Masters

Templates for two masters and a witness are in [`deploy/ha`](deploy/ha/README.md), together with the current limits. `panel cluster status` prints the masters; it reads the same environment variables as the panel and needs `ORBITA_ADMIN_PASS`.

| Variable | Meaning |
| --- | --- |
| `ORBITA_MASTER_PRIORITY` | Rank in the leader election from 0 to 10000, default `100`. The lowest number is preferred |

## Web UI, Telegram Bot & Import

| Variable | Meaning |
| --- | --- |
| `ORBITA_STATIC_DIR` | Directory of the built UI (`frontend/dist`), which the panel then serves on `/`. If unset, a separate web server must do so |
| `ORBITA_TG_BOT_TOKEN` | Enables the Telegram bot. Set it on one panel only |
| `ORBITA_TG_ADMIN_IDS` | Comma-separated Telegram user IDs that may use `/extend` |
| `ORBITA_TG_PROXY` | `http`, `https`, `socks5` or `socks5h` URL for all bot traffic if Telegram cannot be reached directly |

The bot shows subscription links only if `ORBITA_SUB_PUBLIC_URL` is set, and issues the free plan only if a plan marked as free exists.

To move users from another installation, convert them to the [bundle format](spec/features/billing-and-integrations.md#4-import), send the bundle to `POST /api/v1/import/dry-run`, check the report, and send it to `/api/v1/import/apply`. UUIDs and subscription tokens stay the same.

## Protocol Plugins

At startup, the panel loads external protocol drivers from the manifests in `ORBITA_PLUGINS_DIR` (default `plugins.d`). See [`docs/plugin-sdk.md`](docs/plugin-sdk.md).

## License

Licensed under the [Apache License, Version 2.0](LICENSE).
