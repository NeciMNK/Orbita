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

- **Cascade**: `id`, `name` (unique), `entry_node_id` (at most one cascade per entry), `exit_node_ids` (1-16, distinct, without the entry). Several exits are balanced by latency (`leastPing` with `observatory`); if all fail, traffic is blocked.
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
- The agent enforces limits with an HTB tree (`root -> group -> client`) and an `fq_codel` leaf per client. Clients are matched by destination address, so only traffic towards the client (download) is shaped.
- `speed_drop`: a speed test is compared with the median of up to 10 previous results of the same node. At least 3 are required.

## 7. Topology

`TopologySnapshot` additionally contains `cascade_links` (entry -> exit), `relay_links` (relay -> exit), `ai_exits` (candidates and which one is active) and `warp_nodes`. The status of a link is the worse status of its two ends.
