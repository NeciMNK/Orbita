# Feature Spec: Decoy Site Archive & Node Admins with Own Servers

## 1. Goal

An owner uploads an ordinary web site once, and every node behind Nginx shows it to visitors who know no path of an inbound. A `node_admin` adds their own servers without waiting for an owner and decides who may use them.

## 2. Decoy site archive

### 2.1 Panel API

| Request | Role | Answer |
| --- | --- | --- |
| `GET /api/v1/settings/decoy-site` | `owner`, `operator`, `node_admin` | `{configured, filename, size_bytes, sha256, uploaded_at}`; empty values and `uploaded_at: null` without an archive |
| `POST /api/v1/settings/decoy-site` | `owner` | The same object. `multipart/form-data`, field `file` |
| `DELETE /api/v1/settings/decoy-site` | `owner` | `{"status":"deleted"}`, 404 without an archive |

- Accepted names end in `.tar.gz`, `.tgz` or `.zip`; the format itself is recognized by the content. At most 20 MiB, else 413.
- The whole archive is read before anything is stored, and refused with 400 if it
  - has an entry with a `..` component, an absolute path, a backslash, a colon or control characters,
  - has a symbolic or hard link, a device or an encrypted entry,
  - has the same path twice, or a path that is both a file and a directory,
  - contains no regular file, is truncated or has a wrong checksum,
  - unpacks to more than 200 MiB, 10,000 entries or 32 levels,
  - contains `.orbita-decoy.sha256` at the top, which marks deployed sites.
- The start page is `index.html` at the top of the archive. Without it, `/` shows the built-in page.
- The archive is `<data dir>/decoy-site.archive`, replaced atomically; `decoy_site` in `state.json` describes it. Backups and the snapshot for a new master contain only the description. If the archive is missing or has another SHA-256 at the start, the panel logs a warning and drops the description.

### 2.2 Download for agents

`GET /api/v1/agent/decoy-site` exists only on the mTLS node listener (`NODE_LISTEN_ADDR`) and needs the certificate of a node. The REST listener does not have it: agents have no session there, and a public download would let anybody compare a suspicious server with the panel.

- `200`: the archive, `X-Orbita-Decoy-SHA256` (lower-case hexadecimal), `X-Orbita-Decoy-Filename` (percent-encoded), and the quoted SHA-256 as `ETag`.
- `204`: no archive. `304`: `If-None-Match` names the current one.

### 2.3 Node

- Only agents with `ORBITA_NGINX_ENABLED=true` take part. They ask once a minute, and the masters in order until one answers.
- `204`, `304`, and `404` from an older master change nothing. Deleting the archive on the panel therefore leaves deployed sites in place.
- A new archive is checked against the SHA-256 and by the rules of 2.1 again, unpacked into a directory next to `/var/www/orbita-decoy`, and swapped with it by renaming. Files get mode 0644 and directories 0755. A failure leaves the previous site in place.
- `/var/www/orbita-decoy/.orbita-decoy.sha256` holds the SHA-256 of the deployed archive.
- The service needs write access to `/var/www`, which the systemd drop-in of `install.sh --nginx` grants.

### 2.4 Nginx

Every HTTPS server without a route for `/` serves `/var/www/orbita-decoy`: `/` is `index.html` or else the built-in page (`decoy_html`), a directory is its `index.html`, and everything missing answers 404. Paths with a component that begins with a dot always answer 404, which hides the marker. Routes of inbounds and subscriptions come first. Deploying needs no reload.

## 3. Node admins

- An owner may create or edit a `node_admin` with an empty `allowed_node_ids`. The empty list means no node, never all: `GET /api/v1/nodes` returns `[]` and every existing node answers 403, until the admin adds their first own server.
- `POST /api/v1/nodes` is open to `node_admin`. The new node is added to `allowed_node_ids` of the account in `state.json` and to all its open sessions before the answer is sent. Automatic names and the decoy site work as for other nodes.
- Other roles with a list of nodes still get 403: an owner chose the list, and it does not grow.
- A join token without `node_id` stays forbidden, since nobody would own the node that it creates. The UI registers the node first.
- All other rules for limited admins stay: 403 for other nodes and for settings of the panel, billing, DNS and the decoy site.
- `POST /api/v1/dns/next-subdomain` additionally returns `enabled`, the default for new nodes, because a `node_admin` cannot read the DNS settings.

## 4. Access directory

`GET /api/v1/access-directory` (`owner`, `operator`, `node_admin`) returns exactly `{"users":[{"id","username"}],"squads":[{"id","name"}]}` for choosing who may use a node or host.

## 5. Sources

Nginx documentation (`ngx_http_core_module`: `location`, `root`, `try_files`), RFC 9110 (conditional requests), RFC 7578 (multipart/form-data), POSIX pax and the ZIP application note through the Go standard library.
