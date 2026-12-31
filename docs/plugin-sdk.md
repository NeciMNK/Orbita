# External Protocol Plugins

A plugin adds a protocol to Orbita without rebuilding it. It is a separate process, in any language, that answers four local HTTP requests. The panel wraps it as a `ProtocolDriver` with the runtime kind `external_plugin`, and the admin UI builds its form from the plugin's JSON Schema.

A complete example is in [`examples/custom-protocol-plugin`](../examples/custom-protocol-plugin).

## Try the Example

```sh
export ORBITA_PLUGIN_DEMO_TOKEN="$(openssl rand -hex 32)"
mkdir -p plugins.d
cp examples/custom-protocol-plugin/plugin.json plugins.d/demo.json
go run ./examples/custom-protocol-plugin &
go run ./cmd/panel
```

"Demo protocol" then appears on the Protocols page.

## Manifest

The panel reads all `*.json` files in `ORBITA_PLUGINS_DIR` (default `plugins.d`) once at startup. Start plugins before the panel, and restart the panel after changing a manifest or a schema. A plugin that fails to load is logged and skipped.

| Field | Meaning |
| --- | --- |
| `id` | Protocol ID, `^[a-z0-9][a-z0-9-]{1,31}$`. It must not be the ID of a built-in protocol or another plugin |
| `display_name` | Name in the UI |
| `endpoint` | `http://127.0.0.1:<port>`, `http://[::1]:<port>` (both with an optional path), or `unix:///absolute/path.sock` |
| `auth_token_env` | Optional. Environment variable of the panel with a token, which is sent as `Authorization: Bearer <token>`. The name must start with `ORBITA_PLUGIN_` |

## Security

- Requests contain user credentials and server keys. The panel therefore refuses every endpoint that is not a literal loopback address or a Unix socket, including `localhost`, and does not follow redirects or use proxies.
- Use a token with TCP endpoints: every local user can connect to a loopback port, and any process can take the port while the plugin is down.
- Only trusted administrators may write to `plugins.d`.
- Never put secrets into error messages. The panel logs them and shows them to admins.

## Routes

Requests and responses are JSON. Each request must be answered within 5 seconds and with at most 4 MiB.

Any status other than `200` is an error, with the body `{"error": "message", "code": "..."}`. The only defined `code` is `unsupported_format`.

### `GET /schema`

Returns a JSON Schema for the inbound. `$schema` must be `https://json-schema.org/draft/2020-12/schema` and `type` must be `object`. Describe `tag`, `listen_port` and your own options below `settings`. Other top-level properties must be fields of the Orbita inbound, as unknown ones are rejected.

### `POST /validate`

```json
{"inbound": {"tag": "in-1", "protocol": "demo-protocol", "listen_port": 9000, "network": "", "security": "", "settings": {"greeting": "hi"}}}
```

Returns `{"valid": true}` or `{"valid": false, "error": "settings.greeting: must not be empty"}`. The panel has already checked `tag`, `listen_port` and `protocol`, and removes database IDs. It validates again before each rendering.

### `POST /render-server`

```json
{"inbound": {}, "users": [{"email": "label", "uuid": "...", "password": "..."}]}
```

Returns `{"config": ...}`: an object or array for JSON configs, a string for any other format. Users are sorted by `email`, the label under which to count traffic. `password` is omitted if the user has none. The output must be the same for the same input.

### `POST /render-client`

```json
{
  "host": {"name": "NL 1", "tag": "proxy-direct-nl-1", "domain": "nl.example.net", "port": 443, "is_whitelist_relay": false, "inbound": {}},
  "user": {"uuid": "...", "password": "..."},
  "format": "uri"
}
```

Returns the one field that belongs to the format:

| `format` | Response |
| --- | --- |
| `xray`, `singbox`, `clash` | `{"json": {...}}`; the panel sets `tag` itself |
| `uri` | `{"uri": "demo://..."}`, without spaces and line breaks |
| `wgconf` | `{"config": "..."}` |

For other formats, answer with status `422` and the code `unsupported_format`.

## Current Limits

The panel renders configs through plugins, but agents do not start plugin processes on nodes yet. Traffic counters and changing users without a new config are not part of the contract yet either.
