# Feature Spec: Xray Protocol, Transport & Sniffing Parity

Extends `spec/protocol-driver.md`. Inbound documents from before stay valid and render as before, except that VMess and Shadowsocks hosts now also appear in Sing-box and Clash subscriptions.

## 1. Protocols

- **`mixed`**: HTTP and SOCKS5 proxy on one port, always with `auth: password`. Settings: `udp`, `allow_transparent` (rendered as `allowTransparent` only if on). Xray has no outbound of this name, so clients get a `socks` one. No share link.
- **`shadowsocks-2022`** (the ID is historic): besides the `2022-blake3-*` methods also `aes-256-gcm`, `aes-128-gcm`, `chacha20-ietf-poly1305`, `xchacha20-ietf-poly1305` and `none`.
  - Classic methods take any non-empty password without control characters.
  - Server: one entry in `clients` per user, each with `method`. `none` has no multi-user mode and uses the top-level password. It neither encrypts nor authenticates.
  - Links: `ss://` + unpadded base64url of `method:password` (SIP002); percent-encoded for the 2022 methods.
- **`vmess`**: `settings.cipher` (alias `security`) is `auto` (default), `aes-128-gcm`, `chacha20-poly1305`, `none` or `zero`. It goes to `scy`, `users[0].security`, Clash `cipher` and Sing-box `security`.

## 2. `security: none`

For `vless`, `vmess` and `trojan`, behind a reverse proxy that ends TLS, or if the protocol encrypts by itself. Certificates, Reality settings and `sni_pool` are refused; XTLS Vision still needs TLS or Reality. An IP address is a valid host domain. Links carry `security=none`, and `tls: ""` in base64 VMess links.

## 3. Transports

All options live in `transport_params.server`. Options of another transport are refused.

| | `grpc` | `httpupgrade` | `kcp` |
| --- | --- | --- | --- |
| Options | `service_name` (required, `[A-Za-z0-9._~-]{1,128}`), `multi_mode`, `authority` | `path` (default `/`), `host` | `mtu` 576-1460 (1350), `tti` 10-100 (50), `uplink_capacity` (5), `downlink_capacity` (20), `congestion`, `header_type` (`none`), `seed` |
| Security | none, tls, reality | none, tls | none, tls |
| Xray key | `grpcSettings` | `httpupgradeSettings` | `kcpSettings` |
| Link | `serviceName`, `mode=gun\|multi`, `authority` | `path`, `host` | `headerType`, `seed` |
| Base64 VMess link | `path` = name, `type` = mode, `host` = authority | `path`, `host` | `path` = seed, `type` = header |
| Clash | `grpc-opts`; left out without TLS | `network: ws` with `v2ray-http-upgrade` | left out |
| Sing-box | `type: grpc` | `type: httpupgrade` | left out |

- Clash also leaves out Trojan without TLS, which it cannot express.
- mKCP runs over UDP: allowlist relays refuse it, and Nginx cannot front it. `grpc` and `httpupgrade` inbounds keep their own port next to Nginx, too.
- **mKCP compatibility:** recent Xray versions refuse a config with `kcpSettings.header` or `kcpSettings.seed` (replaced by `finalmask`). Both are therefore left out unless set to something other than the default. The UI warns about it and generates a seed only on request.

## 4. Sniffing

`enabled`, `dest_override` (`http`, `tls`, `quic`, `fakedns`, `fakedns+others`), `metadata_only`, `route_only` and `domains_excluded` (FQDN, or `regexp:` with a pattern that compiles). Nothing is rendered unless `enabled` is set, and the last three only if they are not empty.
