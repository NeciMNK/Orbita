# Edge for the subscription server

Templates that publish `https://sub.<domain>/sub/<token>` and nothing else:

- [`nginx-sub.conf`](nginx-sub.conf)
- [`Caddyfile.sub`](Caddyfile.sub)

Both answer 404 on `/`, `/api/*` and every other path, keep tokens out of the logs, and accept client addresses only from trusted CIDRs. The admin panel belongs on another host name, preferably not behind the same CDN.

## Panel settings

```bash
SUB_LISTEN_ADDR=127.0.0.1:8081
ORBITA_SUB_PUBLIC_URL=https://sub.example.com
ORBITA_TRUSTED_PROXIES=127.0.0.1
```

Without `ORBITA_TRUSTED_PROXIES` all users share one rate limit. List only the proxy itself there, not the CDN: the proxy has already determined the client address.

If the panel uses another subscription path than `/sub` (Panel settings, "Secret paths"), replace `/sub/` in the template, in its log masking and in the rules below. The installer suggests a random path for new panels.

## CDN checklist

Rules apply to `sub.<domain>` with the path `/sub/*`.

- [ ] **Bypass the cache.** A cached subscription would be served to others and hide changes such as a relay swap. Also turn off "cache everything" rules and any option that overrides `Cache-Control`.
- [ ] **Disable Bot Fight Mode, JS challenges and CAPTCHAs.** VPN clients run no JavaScript, so they receive an HTML page instead of their config. Some CDNs can switch bot protection only for a whole zone; use a separate zone for subscriptions then.
- [ ] **Pass the response headers through.** Clients read `profile-title`, `announce`, `subscription-userinfo`, `profile-update-interval`, `support-url` and `profile-web-page-url`. Remove rules that strip unknown headers.
- [ ] **Do not rewrite the body.** Turn off minification, e-mail obfuscation and script injection.
- [ ] **Do not normalize `User-Agent`.** It selects the subscription format.
- [ ] **Encrypt to the origin with certificate validation** ("Full (strict)").
- [ ] **Mask the path in CDN logs** and in log exports, or turn them off. The path contains the token.
- [ ] **List all address ranges of the CDN** in the template and update them when the CDN does.
- [ ] **Allow only these ranges to reach port 443** of the origin in the firewall. Otherwise the origin can be found and used directly.

Relay host names (`deploy/wl-relay`) are the opposite case: they must **not** be proxied by a CDN.

Behind a CDN, Caddy's automatic certificates can fail, because the CDN answers the challenge. Use DNS-01 or a certificate of the CDN for origins, and set it with the `tls` directive.

## Client addresses

The templates read `X-Forwarded-For`. If your CDN sends the client address in a header of its own, name that one in `real_ip_header` or `client_ip_headers`. It is as safe as the CIDR list: from any other peer the header is ignored.

## Check

```bash
nginx -t                                      # or: caddy validate --adapter caddyfile --config Caddyfile.sub
curl -si https://sub.example.com/             # 404
curl -si https://sub.example.com/api/v1/health # 404
curl -si 'https://sub.example.com/sub/<token>?format=uri' # 200, see the headers
```

Expect one `X-Robots-Tag: noindex, nofollow`, a `Strict-Transport-Security` and the profile headers. Then search the log directory for the token: there must be no match.
