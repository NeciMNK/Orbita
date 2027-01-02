# Feature Spec: Automatic Subdomains for Nodes (`internal/dns`)

## 1. Goal

When an admin adds a server, the panel picks the next free host name for its country (`de-node-1.example.com`, then `de-node-2.example.com`) and, if a DNS provider is configured, publishes its addresses. Nobody has to keep a list of used names or open the DNS console.

## 2. Settings

Stored as `dns_provisioning` in `state.json`. A missing section (older files) means the defaults.

| Field | Default | Rule |
| --- | --- | --- |
| `enabled` | `false` | Needs `base_domain` |
| `provider` | `""` | `""` (names only) or `cloudflare` |
| `base_domain` | `""` | FQDN, stored in lower case |
| `zone_id` | `""` | 32 lower-case hexadecimal digits |
| `api_token` | `""` | Printable ASCII without spaces. Write-only |
| `subdomain_template` | `{cc}-node-{n}` | Contains `{n}` exactly once; every result must be an FQDN below `base_domain` |
| `proxied` | `false` | `true` sends traffic through the HTTP proxy of the provider, which breaks most VPN protocols |

- `GET /api/v1/settings/dns-provisioning` (`viewer`+, not for admins limited to nodes) returns `api_token_set` instead of the token.
- `PUT` (`owner`) replaces the settings. A missing `api_token` keeps the stored one, an empty one removes it.
- The token must not appear in any response, log line or audit entry. Like other credentials, it is part of `state.json` and therefore of backups.

## 3. Numbering

- `{cc}` is the lower-case ISO 3166-1 alpha-2 code, `{n}` the smallest positive integer whose complete name is unused. Gaps are filled.
- Used names are the `domain` and `address` of all nodes, those of open join tokens, and the `domain` and `standby_domains` of all hosts. The comparison ignores case.
- `POST /api/v1/dns/next-subdomain` with `{"country_code":"DE"}` returns `{"fqdn","label","number","enabled"}`, where `enabled` is the setting of that name. It needs write permission and is open to `node_admin`. It only previews: nothing is reserved. Without a `base_domain` it answers 409.

## 4. Adding a node

`POST /api/v1/nodes` additionally accepts `domain`, `auto_dns`, `ip` and `ipv6`.

- `address` stays the address that other nodes connect to. If it is empty, it becomes `ip`, else `ipv6`. If `address` is itself an IP address, it stands in for the missing field of its family.
- **Explicit** (`auto_dns: true`): works also while `enabled` is false. 400 without `country_code` or together with `domain`; 409 without `base_domain`.
- **Implicit** (`auto_dns` missing): only if `enabled`, with a `country_code`, without `domain`, and if `address` is not a host name already.
- `auto_dns: false` never assigns a name.

Records are written if the provider is `cloudflare`, token and zone are set, and at least one IP is known: A for IPv4 and AAAA for IPv6, TTL 60 (automatic if proxied). An existing single record of the same name and type is changed, several are an error. Only public unicast addresses are published.

| Situation | Explicit | Implicit |
| --- | --- | --- |
| Provider fails | 502, no node is created | 201 with `dns.warning` |
| Address is not public | 400, no node is created | 201 with `dns.warning` |
| No provider, credentials or IP | 201 with `dns.warning` | 201 with `dns.warning` |

Records are written before the node is registered, and everything that can refuse the node is checked before that. A record left behind by a failed request is harmless: the next attempt gets the same number and overwrites it.

Assigning names is serialized, so two simultaneous requests never get the same one.

The response is the node plus `dns: {fqdn, records, warning}` if a name was assigned. Provider messages are only logged, because they can contain account details.

## 5. Sources

Cloudflare API v4 documentation (DNS records), RFC 1123 (host names), RFC 6890 and the IANA special-purpose address registries.
