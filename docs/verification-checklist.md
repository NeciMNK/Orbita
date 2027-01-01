# Release Verification Checklist

Work through this list for every release candidate. Copy it into the release issue, tick only what was actually run, and link the evidence (CI run, command output, screenshot).

## 1. Known blockers

Each item prevents a production cutover. Remove it here when it is fixed.

- [ ] **Database:** the panel ignores `DATABASE_URL` and keeps its state in `ORBITA_DATA_DIR/state.json`, which several masters cannot share.
- [ ] **Relay health:** `cmd/panel` does not start the `HostHealth` monitor, so failing relays stay in subscriptions until someone swaps them.
- [ ] **Speed limits:** the `tc` commands and the output of `xray api statsonlineiplist -all` are only covered by unit tests. On a Linux node installed with `--speed-limits`, connect two devices of one user and check that upload and download stay below the limit together.
- [ ] **Relay checksums:** `deploy/wl-relay/install-relay.sh` has no pinned SHA-256 for `realm` and needs `--sha256`.

## 2. Automated checks

- [ ] `go vet ./...` and `go vet -tags e2e ./tests/...`
- [ ] `go test -race -count=1 ./...` with `CI=true`
- [ ] `go build ./cmd/panel ./cmd/agent`
- [ ] In `frontend/`: `npm ci && npm run typecheck && npm run build`
- [ ] `docker build -f deploy/panel/Dockerfile -t orbita-panel .`
- [ ] `systemd-analyze verify deploy/panel/orbita-panel.service` on a Linux host with the binary installed
- [ ] `go test -tags e2e -count=1 -timeout 30m -v ./tests/e2e` passes all three scenarios. Note the failover time from the log; the target is 15–60 s.

## 3. Clean room

- [ ] Every merged PR has a `Sources` section that names `spec/` files and official upstream documentation only.
- [ ] No code, type names, internal structures or string literals from third-party panels (`AGENTS.md`, section 1).
- [ ] New behavior is described in `spec/` before or together with the code.
- [ ] No personal IP addresses, real domains or credentials. Examples use `example.com`, `*.test` and documentation ranges. The only exception is the AS112 range in `tests/e2e`, explained there.
- [ ] No country-specific names or domain lists in code, defaults or documentation.

## 4. License audit

- [ ] Go: `go-licenses check ./... --allowed_licenses=MIT,Apache-2.0,BSD-2-Clause,BSD-3-Clause,ISC`
- [ ] npm, in `frontend/`: `npx --yes license-checker --production --excludePrivatePackages --onlyAllow "MIT;Apache-2.0;BSD-2-Clause;BSD-3-Clause;ISC"`. An allowlist is stricter than the denylist in CI, which can miss variants of a license name.
- [ ] `MPL-2.0` appears only for unmodified `xray-core`.
- [ ] No `geosite.dat` or `geoip.dat` in the repository, binaries or panel image.
- [ ] The panel image contains `/usr/share/licenses/orbita/LICENSE`.
- [ ] Images used only by the E2E testbed are not redistributed.

## 5. Security

- [ ] Session cookies are `Secure`, `HttpOnly` and have no `Domain` attribute. `ORBITA_INSECURE_COOKIES` is not set.
- [ ] Ports 8080 and 8081 are reachable only through the TLS reverse proxy.
- [ ] The subscription host answers `/` and `/api/*` with 404, and the proxy log masks subscription tokens.
- [ ] A downloaded subscription contains no database UUID. The user's own VLESS UUID is expected.
- [ ] `/etc/orbita/panel.env` has mode 0600. `ORBITA_DATA_DIR/state.json` and the files in `backups` have mode 0600. `pki`, `certs` and `state.json` are in the archive of `orbita backup`.

## 6. Client import

Prepare one user with a direct TCP + Reality host, an XHTTP + Reality host, a WS + TLS host and a WS + TLS relay. Test the current release of each client, and record its version and platform.

| Client | Format by `User-Agent` | XHTTP hosts | Relay | Result |
| --- | --- | --- | --- | --- |
| Happ | `xray` | present | `WL_Balancer` profile | |
| v2rayN | `xray` | present | `WL_Balancer` profile | |
| v2rayNG | `xray` | present | `WL_Balancer` profile | |
| v2RayTun | `xray` | present | `WL_Balancer` profile | |
| Hiddify / Sing-box | `singbox` | left out | separate selector entry | |
| Clash Verge | `clash` | left out | native `fallback` group | |

For each client:

- [ ] Import by URL works, and by QR code where the client supports it.
- [ ] Profile title, traffic, expiry date and announcement are shown, if the client supports them.
- [ ] Each listed server loads an HTTPS page. The exit address is that of the expected node.
- [ ] Without filtering, traffic uses the direct host and not the relay.
- [ ] With the direct host blocked: Xray clients and Clash Verge switch by themselves; in Hiddify / Sing-box, selecting the relay by hand works.
- [ ] After `swap-relay-ip`, the relay works again without a new import, once the DNS TTL of 60 seconds has passed.
- [ ] Updating the subscription creates no duplicates. An expired user gets an error, and the client keeps its servers.

If a client gets the wrong format, compare with `?format=xray|singbox|clash|uri` and record its `User-Agent`.

## 7. Cutover

- [ ] A backup of the old installation exists, and restoring it was tested.
- [ ] `POST /api/v1/import/dry-run` reports no errors; UUIDs and subscription tokens stay the same.
- [ ] The DNS TTL of the affected names was lowered at least one old TTL in advance.
- [ ] Nodes are migrated in stages, starting with one that few users depend on.
- [ ] The old installation stays available read-only until the rollback window ends.
