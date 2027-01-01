# Specification: Home Networks & Multi-Master HA (Phase 7)

## 1. Home Networks

A home network is a private LAN behind a tunnel that ends at one cluster node, the gateway.

- **HomeNetwork**: `id`, `name` (unique), `node_id`, `tunnel_type` (`wireguard`, `openvpn`, `l2tp_ipsec`), `subnets` (1-32), `config`, `status`.
- Subnets are CIDRs without host bits inside `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `100.64.0.0/10` or `fc00::/7`. Subnets of networks on the same node must not overlap, since the destination address alone selects the tunnel.
- `status` is the state of the gateway node (`pending` before it has joined, then `online`, `degraded`, `offline`). It does not prove that the tunnel itself is up.
- Private keys, preshared keys and passwords are write-only. If a WireGuard request has no private key, the panel generates one; the response contains the public key for the home router.

### Tunnels

- **WireGuard** runs inside Xray as a `wireguard` outbound. The home side needs a reachable endpoint. Its allowed IPs are the subnets.
- **OpenVPN** and **L2TP/IPsec** run in the operating system of the node. The panel renders their configuration files and returns them once, in the response that creates the network, because they contain credentials. An admin installs them on the node; the agent does not do so yet. Xray binds to the interface named in `interface`. If the interface is missing, connections fail instead of leaving elsewhere. The tunnel must not change the default route of the node.

## 2. Access Rules

- **AccessRule**: `id`, `home_network_id`, `principal_type` (`user`, `squad`), `principal_id`, `allowed_cidrs` (1-64). At most one rule per principal and network. A single address counts as a CIDR of one host. Every CIDR must lie within one subnet of the network.
- Access is denied by default. Rules only add access; a user has the sum of the own rule and those of the squads.
- A rule without members compiles to nothing. (An Xray rule without users would match everybody.)
- Order on the gateway, before the general block of private networks:
  1. Block connections to the home subnets that name a domain. Xray resolves a domain once for routing and again for connecting, so a changing DNS answer could otherwise reach a host outside the rule.
  2. One allow rule per access rule: user IDs and CIDRs to the tunnel.
  3. Block the home subnets for everybody.
- Rules apply to users connected to the gateway node. Other nodes block private networks, and traffic from a service link carries no user identity and is therefore denied.
- The client must send the home subnets into the VPN. A routing preset with `direct_local_default` (the default) keeps them on the local network of the client, so the squad needs a preset without it.
- Deleting a home network deletes its rules.

## 3. Masters

- **MasterNode**: `id`, `name`, `address`, `priority` (lower wins), `role` (`leader`, `standby`, `witness`), `replication_lag_ms`, `last_heartbeat_at`, `healthy`.
- A master is healthy while its last heartbeat is younger than the lease (20 s).
- **Election**: the healthy master with the lowest priority number; equal numbers are decided by ID. A witness only counts for the quorum of `etcd` and never leads.
- **Failover**: once the lease of the leader has expired, the next evaluation elects a successor and sends `master.failover`. Without a candidate there is no leader and `master.no_leader` is sent.
- **Failback**: a master with a lower number takes over after 30 s of uninterrupted health and `master.failback` is sent. The period is measured up to its last heartbeat, and an interruption restarts it. Equal priority never causes a change.
- **Transfer**: an owner names a healthy standby, or none to let the leader step down to the best one. The chosen master keeps leading regardless of priority until it fails or another transfer happens. `master.transfer` is sent.
- **Membership**: one panel manages the cluster; the others join it and refuse changes of the masters.
  - Adding a master and changing a priority require all masters to be online. So does removing an online master; an offline one can always be removed. Neither the leader nor the managing panel can be removed.
  - Adding returns a one-line install command with a one-time token (256 bits, one hour). The master counts as offline until it has joined.
  - Joining exchanges the token for a heartbeat credential. A standby also gets the state and the cluster CA, whose key is encrypted for an X25519 key of the new server. A witness gets neither.
  - Members report every 4 s over HTTPS and copy the returned view of the cluster.
  - The state is copied once. Later changes do not follow.
- The coordinator does not replace a consensus protocol. The database primary is chosen by Patroni through `etcd`, which alone protects against two writers.

## 4. API

- `/home-networks` (GET, POST), `/home-networks/{id}` (DELETE), `/home-networks/{id}/rules` (GET, POST), `/home-networks/{id}/rules/{rule_id}` (DELETE). Writing needs owner or operator.
- `/cluster/masters` (GET), `/cluster/transfer` (POST, owner only, audited).
- `/masters` (POST), `/masters/{id}` (DELETE), `/masters/{id}/priority` (PUT): owner only, audited. `/masters/join` and `/masters/heartbeat` (POST) need a token or credential instead of a session.
- `TopologySnapshot` additionally contains `home_networks` and `cluster_masters`.
