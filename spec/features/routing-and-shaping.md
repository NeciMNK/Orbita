# Specification: Server-Side Routing & Speed Limits (Phase 5)

Server-side routing decides where traffic leaves the cluster. It is independent of the client routing presets.

## 1. Service Links

- Every node that serves as an exit for other nodes gets one service link: an internal `VLESS + TCP + Reality` inbound (tag `orbita-service`) with its own X25519 key pair, short ID, UUID and port. It is generated on first use and stays stable afterwards.
- Any node may connect to any exit through this link. The API shows port, server name, public key and short ID, never the private key or the UUID.
- Traffic arriving through a service link always leaves at that node (directly or through its WARP). It is never forwarded again, so two nodes can be each other's exit, and a config rollout in progress cannot create a loop.
- An exit needs a known `address`. Without a usable link, traffic meant for it is blocked rather than sent out elsewhere.

## 2. Rule Order on a Node

1. Block private and local networks. Domains are resolved for this check, because the rules below may match a domain first.
2. Traffic from the service link: WARP if it applies, else direct.
3. `FixedExit` of a user, then of a squad.
4. AI domains to the active AI exit.
5. WARP for selected domains.
6. Cascade of this entry node.
7. WARP for all traffic.
8. Direct.

If this node is itself the active AI exit, rule 5 comes before rule 4. Domain rules match only connections for which the client sent a domain name.

## 3. Resources

- **Cascade**: `id`, `name` (unique), `entry_node_id` (at most one cascade per entry), `exit_node_ids` (1-16, distinct, without the entry). Several exits are balanced by latency (`leastPing` with `observatory`); if all fail, traffic is blocked. A new cascade that closes a cycle of any length (`A -> B -> A`, `A -> B -> C -> A`) is refused with `400` and `cascade would create a routing cycle`. Cycles stored by older versions keep working, see section 1.
- **FixedExit**: `id`, exactly one of `user_id` and `squad_id` (each pinned at most once), `exit_node_id`. It applies on every node.
- **AIDomainConfig**: `enabled`, `domains`, exactly one of `primary_node_id` and `primary_country`, `fallback_node_ids` in order of preference.
- **WarpConfig** per node: `enabled`, `mode` (`all`, `domains`), `domains`, and WireGuard parameters. `private_key` is write-only; if a request omits it, the stored key remains.

## 4. AI Exit Failover

- Usable exits are online and not reported as failing. The least loaded usable primary is preferred, then the fallbacks in order. The active exit is kept while it is usable, whatever its load.
- Leaving an unusable exit is immediate and sends `ai_outage`. Returning to a better exit requires 5 minutes of health and sends `ai_recovered`, because each change restarts Xray on the nodes.
- If nothing is usable, the last exit stays configured (fail closed) and `ai_outage` is critical.

## 5. Sticky Country Balancer

- `(user_id, country_code)` is pinned to an exit until 15 minutes after the last activity.
- Without a valid pin, or if the pinned exit is unhealthy, the least loaded healthy exit of the country is chosen. Equal loads are decided by the number of pins, then by ID.
- A manual server selection deletes all pins of the user at once.

## 6. Speed Limits

- **SpeedTier**: `id`, `name` (unique), `min_mbps` (guaranteed), `max_mbps` (ceiling, `0` = unlimited), with `min_mbps <= max_mbps` unless unlimited.
- **GroupSpeedLimit** caps all members of a group together.
- The effective limit of a user is the `max_mbps` of the tier of the user, else of the tier that the plan includes (for a user on the free plan: the current free plan), and never more than the lowest floating cap of the user's squads. It applies to upload and download separately.
- The limit is an **aggregate**: all devices and connections of a user on a node share it. Every node enforces it on its own, so a user who is connected to two nodes at once has the limit on each of them.
- The agent enforces limits with an HTB tree (`root -> group -> client`) and an `fq_codel` leaf per client. Clients are matched by destination address, so the tree shapes traffic towards the client (download). Upload is limited by one ingress policer per client, which all addresses of the client share.
- The addresses of a user come from the online statistics of Xray (`policy.levels.*.statsUserOnline`, `xray api statsonlineiplist -all`), which the agent reads every 5 seconds while there are limits. They stay on the node. A new device is therefore unlimited for up to 5 seconds.
- Users behind one address (NAT, a relay) cannot be told apart and share the sum of their limits. An address that is also used by a user without a limit is not limited. Loopback addresses, which Xray sees behind a local proxy without the PROXY protocol, are ignored.
- Enforcement needs Linux, `tc` and `CAP_NET_ADMIN` (`install-node.sh --speed-limits`). Without them the agent logs a warning and serves users without limits. `ORBITA_SHAPING_INTERFACE` (default: interface of the default route) and `ORBITA_LINK_MBPS` adjust it. Without a limited user online, the interface is not touched.
- `speed_drop`: a speed test is compared with the median of up to 10 previous results of the same node. At least 3 are required.

## 7. Topology

`TopologySnapshot` additionally contains `cascade_links` (entry -> exit), `relay_links` (relay -> exit), `ai_exits` (candidates and which one is active) and `warp_nodes`. The status of a link is the worse status of its two ends.
