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

## 4. Node Onboarding (`--join`)

- Admin generates a single-use, time-limited join token on the master.
- `install-node.sh --join <token>` installs `agent` + `xray-core`, generates an ECDSA keypair, submits a CSR with the join token, receives a signed mTLS client certificate + cluster CA, and starts `stratum-agent.service`.
