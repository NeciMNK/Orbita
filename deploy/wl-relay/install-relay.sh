#!/usr/bin/env bash
# Installs a stateless TCP relay (realm, MIT license) that forwards to an exit node.
#
#   EXIT_HOST=<host> install-relay.sh [options]
#
# Steps: download realm and verify its SHA-256 checksum, tune the kernel for many
# connections, open the ports in an active firewall, start orbita-relay.service.
# Running it again updates the binary, the exit host and the ports.
#
# Boundaries: the relay copies bytes. It holds no keys, certificates or user data and
# does not connect to the panel, so a lost relay is replaced, never restored.
set -euo pipefail

readonly SERVICE=orbita-relay
readonly BIN_FILE=/usr/local/lib/orbita/realm
readonly CONFIG_FILE=/etc/orbita-relay/realm.toml
readonly UNIT_FILE=/etc/systemd/system/orbita-relay.service
readonly SYSCTL_FILE=/etc/sysctl.d/90-orbita-relay.conf
readonly MODULES_FILE=/etc/modules-load.d/orbita-relay.conf
readonly REALM_RELEASES=https://github.com/zhboner/realm/releases

# Version pin. Change the version and both checksums together, after computing them
# from archives that you have reviewed. Never take a checksum from the server that also
# delivers the archive at install time: whoever replaces one replaces both.
#
# An empty checksum makes the installation fail unless --sha256 is given.
readonly REALM_VERSION=v2.7.0
readonly REALM_SHA256_X86_64=""
readonly REALM_SHA256_AARCH64=""

EXIT_HOST=${EXIT_HOST:-}
PORTS=443,8443,9443
SHA256=""
WORK_DIR=""

log() { printf '==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
Usage: install-relay.sh --exit-host <host> [options]

  --exit-host <host>   host name or IPv4 address of the exit node (or set EXIT_HOST)
  --ports <list>       TCP ports to forward, default 443,8443,9443
  --sha256 <hex>       expected SHA-256 of the realm archive for this architecture
  -h, --help           show this help
EOF
}

parse_args() {
  while [ $# -gt 0 ]; do
    case "$1" in
      -h|--help) usage; exit 0 ;;
      --exit-host|--ports|--sha256)
        [ $# -ge 2 ] || die "$1 needs a value"
        case "$1" in
          --exit-host) EXIT_HOST=$2 ;;
          --ports) PORTS=$2 ;;
          --sha256) SHA256=${2,,} ;;
        esac
        shift 2 ;;
      *) usage >&2; die "unknown argument: $1" ;;
    esac
  done
  [ -n "$EXIT_HOST" ] || die "--exit-host is required"
  # The value is written into a config file, so allow only host name characters.
  [[ $EXIT_HOST =~ ^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$ ]] || die "invalid exit host: $EXIT_HOST"
  [[ $PORTS =~ ^[1-9][0-9]{0,4}(,[1-9][0-9]{0,4})*$ ]] || die "invalid port list: $PORTS"
  local port
  for port in ${PORTS//,/ }; do
    [ "$port" -le 65535 ] || die "invalid port: $port"
    # Forwarding the SSH port would lock the operator out.
    [ "$port" -ne 22 ] || die "port 22 cannot be forwarded"
  done
  [ -z "$SHA256" ] || [[ $SHA256 =~ ^[0-9a-f]{64}$ ]] || die "--sha256 must be 64 hexadecimal digits"
}

check_system() {
  [ "$(uname -s)" = Linux ] || die "only Linux is supported"
  [ "$(id -u)" -eq 0 ] || die "run this script as root"
  [ -d /run/systemd/system ] || die "systemd is required"
  local pinned
  case "$(uname -m)" in
    x86_64|amd64) REALM_ASSET=realm-x86_64-unknown-linux-musl.tar.gz; pinned=$REALM_SHA256_X86_64 ;;
    aarch64|arm64) REALM_ASSET=realm-aarch64-unknown-linux-musl.tar.gz; pinned=$REALM_SHA256_AARCH64 ;;
    *) die "unsupported architecture: $(uname -m)" ;;
  esac
  SHA256=${SHA256:-$pinned}
  # Fail before changing anything. Installing without a checksum is not an option.
  [ -n "$SHA256" ] || die "no checksum is pinned for $REALM_ASSET $REALM_VERSION; pass --sha256, see README.md"
  local tool
  for tool in curl tar sha256sum install sysctl modprobe systemctl; do
    command -v "$tool" >/dev/null || die "missing command: $tool"
  done
}

download_realm() {
  log "Downloading $REALM_ASSET ($REALM_VERSION)"
  # --proto also applies to redirects, which must not downgrade to HTTP.
  curl --fail --silent --show-error --location --proto '=https' --retry 3 \
    --output "$WORK_DIR/realm.tar.gz" "$REALM_RELEASES/download/$REALM_VERSION/$REALM_ASSET" ||
    die "download failed"
  # Verify before unpacking, so that tar never reads untrusted input as root.
  printf '%s  %s\n' "$SHA256" "$WORK_DIR/realm.tar.gz" | sha256sum --check --status ||
    die "checksum mismatch: $REALM_ASSET"
  mkdir "$WORK_DIR/realm"
  tar -xzf "$WORK_DIR/realm.tar.gz" -C "$WORK_DIR/realm" --no-same-owner
  [ -f "$WORK_DIR/realm/realm" ] || die "the archive does not contain the realm binary"
}

tune_kernel() {
  log "Applying kernel settings"
  # The conntrack setting exists only while its module is loaded, also after a reboot.
  printf '%s\n' tcp_bbr nf_conntrack >"$MODULES_FILE"
  modprobe tcp_bbr || warn "the kernel has no tcp_bbr module, throughput on lossy links will suffer"
  modprobe nf_conntrack || warn "the kernel has no nf_conntrack module"
  cat >"$SYSCTL_FILE" <<'EOF'
# Written by install-relay.sh.
# BBR keeps its speed on lossy long-distance links; fq provides the pacing it needs.
net.core.default_qdisc = fq
net.ipv4.tcp_congestion_control = bbr
# Each client uses two tracked connections. When the table is full, the kernel drops
# new connections without any message to the client.
net.netfilter.nf_conntrack_max = 262144
net.core.somaxconn = 4096
EOF
  # Containers and old kernels refuse some keys. The relay works without them.
  sysctl --quiet --load="$SYSCTL_FILE" || warn "some kernel settings were not applied"
}

open_firewall() {
  local port ufw_status=""
  # Not "ufw status | grep -q": grep exits early, and pipefail would report that as
  # "inactive".
  if command -v ufw >/dev/null; then ufw_status=$(ufw status); fi
  if [[ $ufw_status == "Status: active"* ]]; then
    log "Opening ports in ufw"
    for port in ${PORTS//,/ }; do ufw allow "$port/tcp" >/dev/null; done
  elif command -v firewall-cmd >/dev/null && firewall-cmd --state >/dev/null 2>&1; then
    log "Opening ports in firewalld"
    for port in ${PORTS//,/ }; do firewall-cmd --quiet --permanent --add-port="$port/tcp"; done
    firewall-cmd --quiet --reload
  else
    # Never enable a firewall here: without a rule for SSH that would lock the
    # operator out.
    warn "no active ufw or firewalld found; allow TCP $PORTS and restrict SSH in the firewall you use"
  fi
}

write_config() {
  local port
  install -d -m 0755 "$(dirname "$CONFIG_FILE")"
  {
    printf '# Written by install-relay.sh. Contains no secrets.\n'
    # Only warnings: connection logs would record the addresses of users.
    printf '[log]\nlevel = "warn"\n\n[network]\nno_tcp = false\nuse_udp = false\n'
    for port in ${PORTS//,/ }; do
      printf '\n[[endpoints]]\nlisten = "0.0.0.0:%s"\nremote = "%s:%s"\n' "$port" "$EXIT_HOST" "$port"
    done
  } >"$CONFIG_FILE"
  chmod 0644 "$CONFIG_FILE"
}

install_service() {
  log "Starting $SERVICE"
  # Stop only now, after the download succeeded, to keep the interruption short.
  systemctl stop "$SERVICE" 2>/dev/null || true
  install -d -m 0755 "$(dirname "$BIN_FILE")"
  install -m 0755 "$WORK_DIR/realm/realm" "$BIN_FILE"
  cat >"$UNIT_FILE" <<EOF
[Unit]
Description=Orbita allowlist relay (realm)
Wants=network-online.target
After=network-online.target
# Never give up: a relay may boot before its network or DNS works.
StartLimitIntervalSec=0

[Service]
ExecStart=$BIN_FILE -c $CONFIG_FILE
Restart=always
RestartSec=3
# Every client uses two sockets. The default of 1024 is reached quickly.
LimitNOFILE=65535

# The relay parses input from the internet, so it runs as a temporary user whose only
# privilege is to bind ports below 1024.
DynamicUser=yes
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable --quiet "$SERVICE"
  systemctl restart "$SERVICE"
  sleep 2
  systemctl is-active --quiet "$SERVICE" || die "the service did not start, see: journalctl -u $SERVICE"
}

main() {
  parse_args "$@"
  check_system
  WORK_DIR=$(mktemp -d)
  trap 'rm -rf "$WORK_DIR"' EXIT
  download_realm
  tune_kernel
  write_config
  install_service
  open_firewall
  log "Done. TCP $PORTS is forwarded to $EXIT_HOST. Now point the relay's DNS record at this server."
}

# Everything runs from main, so that a download cut off halfway ("curl | bash")
# executes nothing.
main "$@"
