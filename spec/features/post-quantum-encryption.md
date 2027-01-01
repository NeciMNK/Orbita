# Feature Spec: Post-Quantum Encryption for VLESS & Reality

## 1. Goal

Protect VLESS connections against attackers who record traffic today to decrypt it with a future quantum computer, and Reality against forged server signatures. Both are optional per inbound and off by default.

## 2. VLESS Encryption (ML-KEM-768 + X25519)

Inbound fields `vless_decryption` (server, secret) and `vless_encryption` (clients). Parts are joined by dots:

`mlkem768x25519plus.<mode>.<rtt>[.<padding>...].<key>`

| Part | Server | Client |
| --- | --- | --- |
| mode | `native`, `xorpub` or `random` | the same as on the server |
| rtt | ticket lifetime: `600s` or `100-500s` | `0rtt` (resume with a ticket) or `1rtt` (always a full handshake) |
| padding | optional, `probability-min-max` | optional, independent of the server |
| key | ML-KEM-768 seed (64 bytes) or X25519 private key (32 bytes) | ML-KEM-768 encapsulation key (1184 bytes) or X25519 public key |

Keys are unpadded base64url. `0rtt` is **not** valid on the server, and `600s` is not valid on a client.

Rules:
- Both empty or `none`: off. Rendered as `none`, because Xray refuses an empty value.
- Only one of them set, different modes, or keys that do not belong together: refused.
- Other protocols than `vless` refuse both fields.

Output: `settings.decryption` of the server inbound; `users[0].encryption` in Xray JSON, `encryption=` in `vless://` links, and `encryption` of Mihomo proxies. Sing-box has no VLESS encryption, so such hosts are left out of its format, as hosts with XHTTP are.

## 3. Reality Signature (ML-DSA-65)

Inbound fields `reality_mldsa65_seed` (server, secret, 32 bytes) and `reality_mldsa65_verify` (clients, 1952 bytes), both unpadded base64url.

- The seed alone is valid: clients without the verify key ignore the signature. The verify key requires the matching seed.
- Both are refused unless `security` is `reality`.
- The certificate of the Reality target must be longer than 3500 bytes. The panel does not check this; the UI says so.

Output: `realitySettings.mldsa65Seed` on the server; `realitySettings.mldsa65Verify` in Xray JSON and `pqv=` in links. Sing-box and Mihomo get no verify key, and connect without checking the signature.

## 4. API

- `POST /api/v1/tools/generate-keys` with `{"type": "vless_pq", "rtt": "0rtt" | "1rtt" | "600s"}` or `{"type": "mldsa65"}`. The server string always has the lifetime `600s`; `rtt` decides about the client string, and `600s` is an alias of `0rtt`. `type` excludes `protocol`.
- `GET /api/v1/hosts` only tells whether the protections are on (`inbound.pq_encryption`, `inbound.pq_signature`), never the keys.

## 5. Sources & Licenses

- https://xtls.github.io/en/config/inbounds/vless.html, https://xtls.github.io/en/config/outbounds/vless.html
- https://xtls.github.io/en/config/transports/reality.html
- https://github.com/XTLS/Xray-core/discussions/716 (share links)
- https://wiki.metacubex.one/en/config/proxies/vless/
- FIPS 203 (ML-KEM) through Go's `crypto/mlkem`; FIPS 204 (ML-DSA) through `github.com/cloudflare/circl` (BSD-3-Clause), because the standard library of Go 1.24 has no ML-DSA.
