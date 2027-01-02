# Feature Spec: Secret Base Paths for the Panel and Subscriptions

## 1. Settings

- `panel_base_path`: `""` (root, default) or `/<segment>`. `sub_base_path`: `/<segment>`, default `/sub`.
- A segment has 1-64 characters of `[A-Za-z0-9_-]`. Input may have one slash before and after it. `api`, `assets` and `health` are reserved in any case. The two paths must differ, because every user knows the second one.
- Stored in `state.json` as `paths`. While the file has none, `ORBITA_PANEL_PATH` and `ORBITA_SUB_PATH` seed them; afterwards both variables are ignored. An invalid stored path prevents the start instead of falling back to the root.
- `GET` and `PUT /api/v1/settings/paths` are for owners. Missing fields stay unchanged. The audit log records which path changed, but not its value.

## 2. Panel

- Without a base path nothing changes. With one:
  - `<base>` answers 302 to `<base>/`, and `<base>/...` is served with the prefix removed.
  - Everything else answers a plain 404. Exception: `/health` and `/api/v1/health` for programs on the same machine, recognized by a loopback peer, a loopback `Host` and no forwarding header.
- `index.html` gets absolute asset links below the base and `window.__ORBITA_BASE_PATH__`, which the web UI puts before all API paths.
- Cookies keep `Path=/`: browsers refuse the `__Host-` prefix with any other path.
- Install commands for nodes and masters contain the base path. A master that joins copies both paths with the state.

## 3. Subscriptions

- `GET <sub_base_path>/{token}` is served; any other first segment answers 404.
- All links use the path: API (`sub_base_path` of `GET /sub-settings`), web UI, subscription page, `Profile-Web-Page-Url`, Telegram bot, and the location in the Nginx configuration that Orbita manages.

## 4. Limits

- After a change, old subscription links and install commands answer 404. So do heartbeats of masters that have joined, until `leader_url` in their `cluster.json` is changed.
- Nginx managed by Orbita follows within one sync interval. Other reverse proxies must be changed by hand.
