# High Availability: Two Masters and a Witness

Templates for a PostgreSQL cluster that survives the loss of any single machine.

> **Current limits.** The panel keeps its data in `state.json` on its own disk and ignores `DATABASE_URL`, and later changes do not reach a panel that has joined. This setup therefore replicates the database and moves the address, but a panel that takes over has the users, nodes and settings from the time it joined. Do not rely on it for the panel until the PostgreSQL store is available.

```text
              floating IP or DNS name
                 |              :
          +------------+  +------------+   +-----------+
          |  master-1  |  |  master-2  |   |  witness  |
          | panel      |  | panel      |   |           |
          | PostgreSQL =>| PostgreSQL |   |           |
          | Patroni    |  | Patroni    |   |           |
          | keepalived |  | keepalived |   |           |
          | etcd       |  | etcd       |   | etcd      |
          +------------+  +------------+   +-----------+
```

| Component | Task |
| --- | --- |
| `etcd` | Three votes. Two of them must agree on a leader, so a master that is cut off cannot stay primary |
| Patroni | Promotes the replica when the primary disappears, and turns the old primary into a replica when it returns |
| `keepalived` or DNS | Leads clients to the current primary |
| Witness | Only `etcd`: 1 vCPU, 512 MB RAM and an SSD are enough. Place it at a third site, or the loss of one site takes two votes |

## Setup

1. **etcd** on all three machines, with mutual TLS for clients (`2379`) and peers (`2380`). Example for the first one, `/etc/default/etcd`:

   ```sh
   ETCD_NAME=master-1
   ETCD_DATA_DIR=/var/lib/etcd
   ETCD_LISTEN_CLIENT_URLS=https://0.0.0.0:2379
   ETCD_ADVERTISE_CLIENT_URLS=https://192.0.2.11:2379
   ETCD_LISTEN_PEER_URLS=https://0.0.0.0:2380
   ETCD_INITIAL_ADVERTISE_PEER_URLS=https://192.0.2.11:2380
   ETCD_INITIAL_CLUSTER=master-1=https://192.0.2.11:2380,master-2=https://192.0.2.12:2380,witness=https://192.0.2.13:2380
   ETCD_INITIAL_CLUSTER_STATE=new
   ETCD_CERT_FILE=/etc/etcd/tls/server.crt
   ETCD_KEY_FILE=/etc/etcd/tls/server.key
   ETCD_TRUSTED_CA_FILE=/etc/etcd/tls/ca.crt
   ETCD_CLIENT_CERT_AUTH=true
   ETCD_PEER_CERT_FILE=/etc/etcd/tls/peer.crt
   ETCD_PEER_KEY_FILE=/etc/etcd/tls/peer.key
   ETCD_PEER_TRUSTED_CA_FILE=/etc/etcd/tls/ca.crt
   ETCD_PEER_CLIENT_CERT_AUTH=true
   ```

2. **Patroni** on both masters: install [`patroni.yml.example`](patroni.yml.example) as `/etc/patroni/patroni.yml`, and disable the PostgreSQL service of the distribution, since Patroni starts the database itself. Start the preferred master first; it creates the database. Check with `patronictl -c /etc/patroni/patroni.yml list`.

3. **Address**, one of:
   - Floating IP: install [`keepalived.conf.example`](keepalived.conf.example) as `/etc/keepalived/keepalived.conf` on both masters. They must share a layer 2 network. Many cloud providers move addresses only through their own API; use a `notify_master` script or DNS there.
   - DNS: an A record with a TTL of 60 seconds, changed by a job that runs on both masters and acts only where `http://127.0.0.1:8008/primary` answers 200. Clients follow after the TTL, so a failover takes about a minute longer.

4. **Panel**: install the first master, then choose "Add master panel" on its "Cluster" page and run the command it shows on the second one. It installs Orbita, copies the state and the cluster CA, and connects the panel. A panel witness, which is separate from the `etcd` witness, is added in the same way.

   To set up the second master by hand instead, configure both:

   ```sh
   ORBITA_MASTER_PRIORITY=10        # 20 on the second master; the lower number is preferred
   MASTER_ENDPOINTS=m1.example.com:8443,m2.example.com:8443
   ```

   Copy `$ORBITA_DATA_DIR/pki` from the first master before the first start of the second. Nodes accept both only if they use the same cluster CA.

5. **Firewall**: `2379`, `2380`, `5432`, `8008` and VRRP (IP protocol 112) only between the three machines.

## Operation

| Event | What happens |
| --- | --- |
| The primary fails | Its lease in `etcd` ends after 20 seconds, then the replica is promoted and the address follows |
| The old primary returns | It rejoins as a replica. **Patroni does not move the primary back by itself** |
| Failback or maintenance | `patronictl -c /etc/patroni/patroni.yml switchover` once the lag is 0 |
| The witness fails | Nothing, but a second failure now stops writes. Repair it soon |
| Two machines fail | The remaining one has no majority and becomes read-only. This is intended: it cannot know whether the others are still working |

The leader on the "Cluster" page and in `panel cluster status` is elected by the panel from `ORBITA_MASTER_PRIORITY`, with automatic failback after 30 seconds. It is separate from the primary of Patroni, and transferring it does not switch the database.

Test a failover before you depend on it: stop Patroni on the primary, watch `patronictl list`, and start it again.
