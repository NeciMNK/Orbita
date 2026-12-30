# Specification: ProtocolDriver SDK & External Plugin Contract

## 1. Purpose

`ProtocolDriver` decouples Stratum's control plane, node agent, subscription generator, and React admin UI from protocol-specific details. Built-in Xray protocols, managed sidecars, and third-party external plugins all implement the same contract.

## 2. Runtime Kinds

| `RuntimeKind` | Execution Model | Examples |
| --- | --- | --- |
| `xray_native` | Rendered into node's Xray JSON config; users hot-synced via Xray gRPC API | `vless`, `vmess`, `trojan`, `shadowsocks-2022`, `wireguard`, `http`, `socks`, `tunnel` |
| `sidecar_process` | Supervised child process managed by `agent` | `hysteria2`, `tuic`, `amneziawg`, `mtproto` |
| `external_plugin` | External binary discovered via `plugins.d/<id>.yaml`, invoked over local gRPC/Unix socket | Custom or experimental protocols |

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
  - Non-empty `sni_pool` on `WS + TLS` inbounds.
  - Conflicting `maxConcurrency` and `maxConnections` inside `transport_params.client.xmux`.
- Server config rendering for `XHTTP` must never emit client-only `extra.xmux` fields into the server JSON.
