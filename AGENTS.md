# AGENTS.md — Stratum Panel Clean-Room & Engineering Rules

## 1. Clean-Room Development Policy (Apache-2.0)

Stratum is a clean-room open-source project under **Apache-2.0**. Every contributor and AI agent must follow these rules strictly:

1. **Zero Copied Code:** Never copy code, type names, internal structures, or string literals from 3x-ui, Remnawave, Marzban, Hiddify, or any GPL/AGPL-licensed panel.
2. **Role Separation:**
   - **Analyst role** writes behavioral specifications in `spec/` describing inputs, outputs, wire formats, and edge cases.
   - **Developer role** implements code strictly from `spec/`, `api/openapi.yaml`, and official upstream protocol documentation (Xray-core, Sing-box, Mihomo/Clash, PostgreSQL).
3. **Provenance Log:** Every Pull Request MUST include a `Sources` section listing the `spec/` files and official external specifications used.
4. **License Gate (enforced in CI):**
   - Allowed Go dependencies: `MIT`, `Apache-2.0`, `BSD-2-Clause`, `BSD-3-Clause`, `ISC`.
   - `MPL-2.0` is permitted **only** for unmodified `xray-core`.
   - `GPL` and `AGPL` dependencies are strictly forbidden in both Go (`go-licenses`) and npm (`license-checker`).
   - Geodata files (`geosite.dat`, `geoip.dat`) must never be embedded in binaries; they are external runtime data files only.

## 2. Architecture & Code Standards

- **Backend:** Go 1.24+, PostgreSQL 17 (`goose` migrations + `sqlc` + `pgx/v5`), OpenAPI-first (`api/openapi.yaml`).
- **Frontend:** React 19, TypeScript, Vite, Ant Design 6 (MIT). API types generated from `api/openapi.yaml`.
- **Testing:**
  - Always run `go test -race ./...`.
  - In CI (`CI=true`), missing `XRAY_BIN` must fail Xray config validation tests (`t.Fatal`), never silently skip.
- **Security:**
  - Subscription tokens must be >= 128-bit CSPRNG and masked in reverse-proxy access logs.
  - Admin session cookies must be strictly `Host`-only (never `Domain=.example.com`).
  - Internal database UUIDs must never be exposed in client outbound tags/slugs.
  - Allowlist relay hosts (`is_whitelist_relay = true`) must use valid RFC-1123 FQDNs, never raw IPv4/IPv6 addresses.
- **Commits:** Conventional Commits (`feat(area): ...`, `fix(area): ...`, `docs(spec): ...`, `chore(ci): ...`).
