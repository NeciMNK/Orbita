# Specification: Master-Agent Protocol (gRPC + mTLS)

## 1. Connection Model

- `agent` initiates an **outbound** gRPC connection to one of the configured master endpoints (`MASTER_ENDPOINTS`) using mutual TLS (mTLS) signed by the cluster's shared CA.
- No inbound control port is opened on proxy nodes.
- If the active master disconnects, the agent keeps all running proxy processes alive without dropping user connections and reconnects with exponential backoff across the master endpoint list.

## 2. Desired State Synchronization

1. Master computes a complete, deterministic desired-state bundle per node with a monotonically increasing `config_version` (`int64`).
2. Agent receives `DesiredState{config_version, xray_config, sidecar_configs, user_credentials}`.
3. For Xray-native updates:
   - If only user credentials changed, agent applies `HotSyncUsers` via local Xray gRPC API without restarting Xray.
   - If inbound/routing topology changed, agent validates via `xray run -test`, swaps config atomically, and rolls back to the previous known-good config on failure.
4. Agent acknowledges `applied_config_version` and reports health status.

## 3. Idempotent Traffic Reporting

- Agent periodically snapshots per-user byte counters with a monotonic `report_seq` per `(node_id, boot_id)`.
- Master deduplicates by `(node_id, boot_id, report_seq)` inside a PostgreSQL transaction so retries after network partitions never double-count traffic.

### 3.1 Phase 2 Wire Format

Phase 2 carries the protocol as JSON over HTTPS (TLS 1.3, mTLS) instead of gRPC, so that both binaries need only the Go standard library. Requests always originate from the agent, to the node listener of a master (`NODE_LISTEN_ADDR`).

| Request | Body | 200 response |
| --- | --- | --- |
| `POST /node/v1/sync` | `HeartbeatReport{agent_version, applied_config_version, cpu_percent, ram_percent, load_score, online_users, xray_running, config_error}` | `DesiredState{config_version, xray_config?, user_limits?[{user_id, upload_bps, download_bps}]}` |
| `POST /node/v1/traffic` | `TrafficReport{node_id, boot_id, report_seq, users[{user, uplink_bytes, downlink_bytes}]}` | `TrafficAck{duplicate}` |
| `GET /api/v1/agent/decoy-site` | none | The archive of the decoy site; see `spec/features/decoy-site-and-node-owners.md` |

- The client certificate identifies the node. A `node_id` that differs from it is answered with 403.
- `xray_config` is absent if the node already applied `config_version` or if the master has no config for it. The agent then keeps its current config.
- `user_limits` holds the speed limits of the users on the node in bits per second, `0` meaning none; users who are not listed have no limit. It belongs to `config_version` and is sent together with `xray_config`. If only the limits differ, `xray_config` has the same bytes and the agent does not restart Xray. How limits are enforced is described in `spec/features/routing-and-shaping.md`, section 6.
- An agent sends report `n + 1` only after report `n` was acknowledged, and repeats an unacknowledged report unchanged. A master may therefore treat every `report_seq` up to the highest one seen for `(node_id, boot_id)` as a duplicate.
- 400 and 413 mean that the request is at fault: the agent does not try another master. After any other error it does.
- `HotSyncUsers` is not part of phase 2: every config change restarts Xray.
- Until masters share PostgreSQL, deduplication works per master only.

## 4. Node Onboarding (`--join`)

- Admin generates a single-use, time-limited join token on the master.
- `install-node.sh --join <token>` installs `agent` + `xray-core`, generates an ECDSA P-256 keypair, submits the public key with the join token to `POST /api/v1/nodes/join` (no CSR; the private key never leaves the node), receives a signed mTLS client certificate + cluster CA, and starts `orbita-agent.service`.
