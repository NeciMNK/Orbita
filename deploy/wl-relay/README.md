# Allowlist relay

A relay is a small server at a domestic/local cloud provider whose addresses stay reachable while an ISP allowlist is in force. It runs [`realm`](https://github.com/zhboner/realm) (MIT) and forwards TCP ports to an exit node. TLS and Reality end at the exit node, so a relay holds no keys, certificates or user data.

```text
client --TCP 443/8443/9443--> relay (realm) --same port--> exit node (Xray)
```

## Install

1. Pin the checksum. **The script ships without checksums and refuses to install until you provide one.** Download the archive for `REALM_VERSION` on a trusted machine, compare it with the digest on the release page, and compute the value:

   ```bash
   sha256sum realm-x86_64-unknown-linux-musl.tar.gz
   ```

   Enter it in `install-relay.sh` (`REALM_SHA256_X86_64` or `REALM_SHA256_AARCH64`) or pass it with `--sha256`.

2. Run the script as root on the relay:

   ```bash
   EXIT_HOST=exit.example.com ./install-relay.sh --sha256 <hex>
   ```

   It needs a Linux server with systemd. `--ports 443,8443` changes the forwarded ports. If neither `ufw` nor `firewalld` is active, open the ports yourself, also in the firewall of the cloud provider.

3. Create an A record for the relay with **TTL 60** and **without a CDN proxy** ("DNS only").

4. In the panel, create a node with the role `wl_relay`, then a host with `is_whitelist_relay`, the relay's domain name and the inbound of the exit node. Relays need a domain name; IP addresses are refused, because the address must be replaceable.

## Replace a blocked relay

1. Install a new relay as above.
2. Call `POST /api/v1/hosts/{id}/swap-relay-ip` with `{"new_ip": "<address>"}`. The panel updates the A record. This requires `ORBITA_CLOUDFLARE_API_TOKEN` and the host's `dns_zone_id`.
3. Clients follow when the TTL ends. Nobody has to import a subscription again.
4. Delete the old server.

Domains can be blocked too. Register `standby_domains` for the host in advance, ideally in another zone. The panel stores them, but does not switch to them by itself.

## Certificates for `WS + TLS`

`VLESS + XHTTP + Reality` needs no certificate. For `VLESS + WS + TLS`, the **exit node** needs one that covers every name clients connect to: its own, those of all relays, and all standby domains.

Use the ACME **DNS-01** challenge. HTTP-01 and TLS-ALPN-01 connect to the address of the name, which is the relay, and may be blocked there or fail during a swap. DNS-01 needs only the DNS zone, so the certificate can be issued before a relay exists. For example with `acme.sh`:

```bash
export CF_Token=<token limited to these zones>
acme.sh --issue --dns dns_cf \
  -d exit.example.com -d relay-1.example.com -d relay-2.example.com -d relay-1.example.org
```

All names of a certificate appear in public certificate transparency logs. To keep relays from being linked to each other, use a wildcard per zone or separate certificates.

## Security notes

- **Checksum:** never disable the verification, and never load the checksum from the download server at install time.
- **SSH:** allow it only from your own addresses and with keys only. The script does not touch SSH rules.
- **DNS token:** limit it to editing DNS in the relay zones. It belongs on the panel and never on a relay.
- **Exit node:** it sees the relay's address instead of the client's. Do not apply per-IP connection limits to relays there. Restricting ports to relay addresses is possible only if no direct clients use them, and must be updated with each swap.
- **Logs:** the relay logs warnings only, so it keeps no list of user addresses.
- **Cost:** many providers bill outgoing traffic. Set a budget alert at the provider: relays run no agent, so the panel cannot measure their traffic itself.

## Troubleshooting

```bash
systemctl status orbita-relay
journalctl -u orbita-relay
sysctl net.ipv4.tcp_congestion_control net.netfilter.nf_conntrack_max
```

An open port proves only that the relay runs. To test the whole path, connect with a client through the relay and load an HTTPS page.
