# Specification: ProtocolDriver SDK & External Plugin Contract

## 1. Purpose

`ProtocolDriver` decouples Orbita's control plane, node agent, subscription generator, and React admin UI from protocol-specific details. Built-in Xray protocols, managed sidecars, and third-party external plugins all implement the same contract.

## 2. Runtime Kinds

| `RuntimeKind` | Execution Model | Examples |
| --- | --- | --- |
| `xray_native` | Rendered into node's Xray JSON config; users hot-synced via Xray gRPC API | `vless`, `vmess`, `trojan`, `shadowsocks-2022`, `wireguard`, `http`, `socks`, `mixed`, `tunnel` |
| `sidecar_process` | Supervised child process managed by `agent` | `hysteria2`, `tuic`, `amneziawg`, `mtproto` |
| `external_plugin` | External process described by a `plugins.d/*.json` manifest, invoked over loopback HTTP or a Unix socket | Custom or experimental protocols |

## 3. Go Interface Contract

```go
type ProtocolDriver interface {
    ID() string
    DisplayName() string
    RuntimeKind() RuntimeKind
    SettingsJSONSchema() []byte
    ValidateInbound(cfg json.RawMessage) error
    RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error)
    RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error)
    HotSyncUsers(ctx context.Context, diff UserDiff) error
    CollectTraffic(ctx context.Context) ([]UserTraffic, error)
}
```

## 4. Validation & Schema Rules

- `ID()` must be lowercase ASCII matching `^[a-z0-9][a-z0-9-]{1,31}$`.
- `SettingsJSONSchema()` returns a valid JSON Schema Draft 2020-12 document used by the frontend to render protocol configuration forms dynamically.
- `ValidateInbound` must reject:
  - `flow: "xtls-rprx-vision"` unless `network IN ("tcp", "raw")` and `security IN ("tls", "reality")`.
  - Wildcards (`*`) inside Reality `sni_pool` (stock Xray Reality matches exact `serverNames` only).
  - Non-empty `sni_pool` on `WS + TLS` and `HTTPUpgrade + TLS` inbounds, and with `security: none`.
  - Transport options that do not belong to the chosen `network`, see `spec/features/xray-parity.md`.
  - Conflicting `maxConcurrency` and `maxConnections` inside `transport_params.client.xmux`.
  - Post-quantum fields that are malformed, incomplete, or do not match each other, see `spec/features/post-quantum-encryption.md`.
- Server config rendering for `XHTTP` must never emit client-only `extra.xmux` fields into the server JSON.

## 5. Rules for Protocols without Xray Stream Settings

- `security` is `none` (`tls` for `hysteria2` and `tuic`). `flow`, `transport_params`, Reality fields and `sni_pool` are rejected.
- UDP-based protocols (`wireguard`, `amneziawg`, `hysteria2`, `tuic`) reject allowlist relay hosts, which forward only TCP.
- Keys missing from the data model are derived with HMAC-SHA256 from the server key and the user credential, so that server and client rendering agree without stored state:
  - `shadowsocks-2022`: user PSK, unless the password already is a PSK of the right length. `2022-blake3-chacha20-poly1305` and `none` have no multi-user mode; all users share the server key. With the other classic methods every user has a password of their own and there is no server key on the wire.
  - `wireguard`, `amneziawg`: private key, unless the password already is one. The tunnel address is derived from the public key; two users with the same address are an error.
  - `mtproto`: FakeTLS secret `ee` + 16 key bytes + domain, in hex.
- `http`, `socks` and `mixed` send credentials in clear text and therefore use a derived name and password, never the user's UUID.
- `shadowsocks-2022`, `http`, `socks` and `mixed` listen on loopback while they have no users. Xray would otherwise accept the server key alone, or no authentication at all.
- `amneziawg`: `Jmin < Jmax <= 1280`, `S1 + 56 != S2`, `H1`..`H4` distinct and `>= 5`.

## 6. External Plugin Contract

- Manifest: `id`, `display_name`, `endpoint`, optional `auth_token_env` (must match `^ORBITA_PLUGIN_[A-Z0-9_]+$`). Unknown fields are errors.
- `endpoint` is `http://<loopback IP literal>:<port>[/path]` or `unix:///<absolute path>`. Host names (including `localhost`), other addresses and other schemes are rejected. Redirects and proxy variables are ignored.
- Routes: `GET /schema`, `POST /validate`, `POST /render-server`, `POST /render-client`. `docs/plugin-sdk.md` describes the messages.
- Plugins never receive database IDs, and receive user emails only for server rendering. Orbita sets outbound tags itself.
- A plugin cannot replace a registered driver. A plugin that fails to load does not affect the others.
