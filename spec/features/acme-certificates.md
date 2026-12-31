# Feature Spec: ACME v2 DNS-01 TLS Certificates

## 1. Goal

Provide built-in, automated TLS certificate issuance and renewal using the ACME v2 protocol (RFC 8555) with DNS-01 validation via Cloudflare DNS API, supporting single domains, multi-domain SAN certificates, and wildcard certificates (`*.example.com`) for panel HTTPS endpoints, subscription servers, and `WS+TLS` allowlist relays.

## 2. Clean-Room & Dependency Constraints

- Implement ACME v2 (RFC 8555) directly using Go standard library (`crypto/ecdsa`, `crypto/elliptic`, `crypto/x509`, `encoding/pem`, `encoding/json`, `net/http`) — no GPL/AGPL libraries.
- Reuse the Cloudflare API v4 HTTP pattern (scoped API token, no redirects, never log tokens or private keys).
- All outbound HTTP requests to ACME directory endpoints and Cloudflare DNS API MUST use the panel's configured outbound `http.Client` (so `PanelProxy` applies when enabled).

## 3. Domain Model (`internal/acme`)

### Certificate Record
- `id`: unique identifier (e.g., `cert-<hex>`).
- `domains`: non-empty ordered slice of validated DNS names (RFC 1123 hostnames or single-level wildcard `*.domain.tld`; no IP addresses, no spaces, no control chars, max 20 SANs per cert).
- `provider`: `"cloudflare"` (extensible via `DNSChallengeProvider` interface: `PresentTXT(ctx, zoneID, fqdn, value) (recordID, error)` and `CleanupTXT(ctx, zoneID, recordID) error`).
- `dns_zone_id`: 32-char lowercase hex Cloudflare zone ID.
- `email`: ACME account contact email (optional, validated if non-empty).
- `staging`: boolean — when `true`, uses Let's Encrypt Staging v2 directory (`https://acme-staging-v02.api.letsencrypt.org/directory`); when `false`, uses Production v2 (`https://acme-v02.api.letsencrypt.org/directory`). Also allow overriding `DirectoryURL` in tests.
- `status`: `"pending" | "active" | "renewing" | "error"`.
- `not_before`, `not_after`: parsed from issued leaf X.509 certificate.
- `last_error`: sanitized error message (never contains API tokens or private keys).
- `cert_path`, `key_path`: paths under `ORBITA_DATA_DIR/certs/<id>/fullchain.pem` (`0644`) and `privkey.pem` (`0600`), written atomically (temp file + `Sync` + `Rename`).
- `auto_renew`: boolean (default `true`).

### ACME v2 Flow (RFC 8555)
1. Fetch directory (`newNonce`, `newAccount`, `newOrder`).
2. Generate or load persisted ECDSA P-256 ACME account key (`ORBITA_DATA_DIR/certs/account-{prod|staging}.key`, `0600`).
3. Register/lookup account via JWS (ES256, `jwk` header for `newAccount`, `kid` header thereafter, fresh `Replay-Nonce` per request with 1 retry on `badNonce`).
4. Create `newOrder` with `dns` identifiers for all `domains`.
5. For each authorization:
   - Select the `dns-01` challenge.
   - Compute `keyAuthorization = token + "." + JWKThumbprint(accountKey)`.
   - Compute TXT record value `base64url(sha256(keyAuthorization))`.
   - Create `TXT` record `_acme-challenge.<base-domain>` (strip leading `*.` for wildcards) with `TTL=60` via Cloudflare DNS API.
   - Always `defer` cleanup of the created `TXT` record so stale records are not left behind on failure.
   - Wait for configurable propagation delay (default 10s in prod, 0ms in unit tests) and notify ACME challenge URL (`POST {}`).
   - Poll authorization until `valid` or `invalid` (bounded timeout).
6. Generate leaf ECDSA P-256 private key + X.509 CSR covering all SAN `domains`, POST to order `finalize` URL, poll until `valid`, download `certificate` PEM chain, verify leaf cert parses cleanly and matches private key, and atomically write `fullchain.pem` + `privkey.pem`.

### Scheduled Auto-Renewal
- Background renewer runs periodically (e.g., every 12 hours, cancellable via `context.Context`).
- Any certificate with `auto_renew == true` and `time.Until(not_after) < 30*24*time.Hour` is automatically renewed.
- Failed renewals record `last_error` and preserve the existing valid certificate files on disk until replacement succeeds.

## 4. REST API (`/api/v1/certificates`)

Protected by standard panel auth + CSRF + RBAC:
- `GET /api/v1/certificates` (`viewer`+): list all certificate records (never returns private key PEM or Cloudflare API token).
- `POST /api/v1/certificates` (`operator`+): create and issue a certificate (`domains`, `dns_zone_id`, `cloudflare_api_token` or fallback to `ORBITA_CF_API_TOKEN`, `email`, `staging`, `auto_renew`). Writes audit log entry.
- `POST /api/v1/certificates/{id}/renew` (`operator`+): trigger immediate renewal. Writes audit log entry.
- `DELETE /api/v1/certificates/{id}` (`owner` only): remove record and delete `certs/<id>/` files. Writes audit log entry.

## 5. Frontend UI (`CertificatesPage.tsx`)

- Add **Certificates** navigation item in `App.tsx` (dark theme, matching existing Ant Design 6 pages).
- Table showing: Domains (tags), Environment (`Production` / `Staging`), Status badge (`active` / `pending` / `error`), Expires At (with days remaining), Auto-Renew tag, and Actions (`Renew Now`, `Delete`).
- "Issue Certificate" modal: Domains (comma/newline separated, supports `*.domain.tld`), Cloudflare Zone ID, Cloudflare API Token (optional if set via env), Contact Email, Staging toggle, Auto-Renew toggle.

## 6. Testing Requirements

- Unit tests with a local mock ACME v2 `httptest.Server` + mock Cloudflare DNS API `httptest.Server` verifying:
  - Full DNS-01 issuance for SAN + wildcard domain (`*.example.com` -> `_acme-challenge.example.com`).
  - Automatic TXT cleanup on both success and failure.
  - Auto-renewal triggers when `not_after < 30 days` and skips when `>= 30 days`.
  - Input validation rejects invalid domains, IP literals, and bad zone IDs.
  - Secrets (API tokens, private keys) never appear in API JSON responses or error strings.
