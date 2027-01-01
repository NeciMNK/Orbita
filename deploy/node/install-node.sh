#!/usr/bin/env bash
# Installs orbita-agent and xray-core on a Linux server and joins it to a master.
#
#   install-node.sh --join <token> --master <url> [options]
#
# Steps: download and verify both binaries, create an unprivileged service user,
# exchange the one-time token for an mTLS certificate, start orbita-agent.service.
# Running it again with a new token updates the binaries and re-joins the node.
#
# Boundaries: the node opens no control port. The agent starts and supervises
# Xray itself, so Xray has no unit of its own.
set -euo pipefail

readonly SERVICE=orbita-agent
readonly SERVICE_USER=orbita-agent
readonly DATA_DIR=/var/lib/orbita-agent
readonly BIN_DIR=/usr/local/bin
readonly LIB_DIR=/usr/local/lib/orbita
readonly UNIT_FILE=/etc/systemd/system/orbita-agent.service
readonly AGENT_RELEASES=https://github.com/NeciMNK/orbita/releases
readonly XRAY_RELEASES=https://github.com/XTLS/Xray-core/releases

TOKEN=""
MASTER=""
AGENT_BIN=""
AGENT_VERSION=latest
XRAY_VERSION=latest
SPEED_LIMITS=0
WORK_DIR=""

log() { printf '==> %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
Usage: install-node.sh --join <token> --master <url> [options]

  --join <token>          one-time join token from the panel
  --master <url>          public URL of the panel, https://...
  --agent-version <tag>   orbita release to install (default: latest)
  --agent-bin <file>      install this local orbita-agent instead of a release
  --xray-version <tag>    xray-core release to install (default: latest)
  --speed-limits          let the agent enforce the speed limits of users. This
                          needs tc and grants the service CAP_NET_ADMIN, which
                          Xray inherits
  -h, --help              show this help
EOF
}

parse_args() {
  while [ $# -gt 0 ]; do
    case "$1" in
      -h|--help) usage; exit 0 ;;
      --speed-limits) SPEED_LIMITS=1; shift ;;
      --join|--master|--agent-version|--agent-bin|--xray-version)
        [ $# -ge 2 ] || die "$1 needs a value"
        case "$1" in
          --join) TOKEN=$2 ;;
          --master) MASTER=$2 ;;
          --agent-version) AGENT_VERSION=$2 ;;
          --agent-bin) AGENT_BIN=$2 ;;
          --xray-version) XRAY_VERSION=$2 ;;
        esac
        shift 2 ;;
      *) usage >&2; die "unknown argument: $1" ;;
    esac
  done
  [ -n "$TOKEN" ] || die "--join is required"
  [ -n "$MASTER" ] || die "--master is required"
  # The master's answer defines which CA this node trusts, so it must not travel
  # over an unprotected connection.
  case "$MASTER" in https://*) ;; *) die "--master must be an https:// URL" ;; esac
  [ -z "$AGENT_BIN" ] || [ -f "$AGENT_BIN" ] || die "no such file: $AGENT_BIN"
}

check_system() {
  [ "$(uname -s)" = Linux ] || die "only Linux is supported"
  [ "$(id -u)" -eq 0 ] || die "run this script as root"
  [ -d /run/systemd/system ] || die "systemd is required"
  case "$(uname -m)" in
    x86_64|amd64) AGENT_ARCH=amd64; XRAY_ASSET=Xray-linux-64.zip ;;
    aarch64|arm64) AGENT_ARCH=arm64; XRAY_ASSET=Xray-linux-arm64-v8a.zip ;;
    *) die "unsupported architecture: $(uname -m)" ;;
  esac
  if ! command -v unzip >/dev/null; then
    log "Installing unzip"
    if command -v apt-get >/dev/null; then
      apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq unzip >/dev/null
    elif command -v dnf >/dev/null; then dnf install -y -q unzip
    elif command -v yum >/dev/null; then yum install -y -q unzip
    fi
  fi
  local tool
  for tool in curl unzip sha256sum awk install runuser useradd systemctl; do
    command -v "$tool" >/dev/null || die "missing command: $tool"
  done
  [ "$SPEED_LIMITS" = 0 ] || command -v tc >/dev/null || die "--speed-limits needs the command tc (package iproute2)"
}

fetch() { # url, file
  # --proto also applies to redirects, which must not downgrade to HTTP.
  curl --fail --silent --show-error --location --proto '=https' --retry 3 --output "$2" "$1" ||
    die "download failed: $1"
}

release_url() { # releases base URL, version, asset
  if [ "$2" = latest ]; then
    printf '%s/latest/download/%s' "$1" "$3"
  else
    printf '%s/download/%s/%s' "$1" "$2" "$3"
  fi
}

verify() { # file, expected SHA-256
  # An empty value means that the checksum file has an unexpected format. That
  # must count as a failure, not as "nothing to check".
  [ "${#2}" -eq 64 ] || die "no SHA-256 checksum found for $(basename "$1")"
  printf '%s  %s\n' "$2" "$1" | sha256sum --check --status || die "checksum mismatch: $(basename "$1")"
}

download_agent() {
  if [ -n "$AGENT_BIN" ]; then
    cp "$AGENT_BIN" "$WORK_DIR/orbita-agent"
    return
  fi
  local asset="orbita-agent-linux-$AGENT_ARCH"
  log "Downloading $asset ($AGENT_VERSION)"
  fetch "$(release_url "$AGENT_RELEASES" "$AGENT_VERSION" "$asset")" "$WORK_DIR/orbita-agent"
  fetch "$(release_url "$AGENT_RELEASES" "$AGENT_VERSION" SHA256SUMS)" "$WORK_DIR/SHA256SUMS"
  verify "$WORK_DIR/orbita-agent" \
    "$(awk -v name="$asset" '$2 == name || $2 == "*" name { print $1; exit }' "$WORK_DIR/SHA256SUMS")"
}

download_xray() {
  log "Downloading $XRAY_ASSET ($XRAY_VERSION)"
  fetch "$(release_url "$XRAY_RELEASES" "$XRAY_VERSION" "$XRAY_ASSET")" "$WORK_DIR/xray.zip"
  fetch "$(release_url "$XRAY_RELEASES" "$XRAY_VERSION" "$XRAY_ASSET.dgst")" "$WORK_DIR/xray.dgst"
  verify "$WORK_DIR/xray.zip" \
    "$(awk -F'= *' '/^SHA(2-)?256 *=/ { print tolower($2); exit }' "$WORK_DIR/xray.dgst" | tr -d '[:space:]')"
  # Only the binary: geodata files are not needed by the configs of the master.
  unzip -q -o "$WORK_DIR/xray.zip" xray -d "$WORK_DIR"
}

install_files() {
  log "Installing binaries"
  id "$SERVICE_USER" >/dev/null 2>&1 ||
    useradd --system --user-group --home-dir "$DATA_DIR" --no-create-home --shell /usr/sbin/nologin "$SERVICE_USER"
  # Stop only now, after all downloads succeeded, to keep the interruption short.
  systemctl stop "$SERVICE" 2>/dev/null || true
  # The binaries belong to root, so a compromised service cannot replace them.
  install -d -m 0755 "$BIN_DIR" "$LIB_DIR"
  install -m 0755 "$WORK_DIR/orbita-agent" "$BIN_DIR/orbita-agent"
  install -m 0755 "$WORK_DIR/xray" "$LIB_DIR/xray"
  install -d -m 0700 -o "$SERVICE_USER" -g "$SERVICE_USER" "$DATA_DIR"
}

join_cluster() {
  log "Joining $MASTER"
  # The token goes through the environment, because every local user can read
  # command lines. Running as the service user gives the files the right owner.
  ORBITA_JOIN_TOKEN=$TOKEN ORBITA_DATA_DIR=$DATA_DIR \
    runuser -u "$SERVICE_USER" -- "$BIN_DIR/orbita-agent" join --master "$MASTER" ||
    die "joining failed; create a new token in the panel if it was used or has expired"
}

install_service() {
  log "Starting $SERVICE"
  # Xray must bind ports below 1024. Changing the traffic control of the kernel is optional,
  # because it also allows changing addresses, routes and the firewall.
  local capabilities=CAP_NET_BIND_SERVICE
  [ "$SPEED_LIMITS" = 0 ] || capabilities="$capabilities CAP_NET_ADMIN"
  cat >"$UNIT_FILE" <<EOF
[Unit]
Description=Orbita node agent
Documentation=https://github.com/NeciMNK/orbita
Wants=network-online.target
After=network-online.target

[Service]
User=$SERVICE_USER
Group=$SERVICE_USER
Environment=ORBITA_DATA_DIR=$DATA_DIR
Environment=XRAY_BIN=$LIB_DIR/xray
# Optional overrides, for example MASTER_ENDPOINTS=host:port,host:port
EnvironmentFile=-/etc/default/$SERVICE
ExecStart=$BIN_DIR/orbita-agent
Restart=always
RestartSec=3
# Signal only the agent, which then stops Xray itself. Otherwise it would take
# the exit of Xray for a crash.
KillMode=mixed
TimeoutStopSec=30
LimitNOFILE=1048576

AmbientCapabilities=$capabilities
CapabilityBoundingSet=$capabilities
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=$DATA_DIR
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes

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
  download_agent
  download_xray
  install_files
  join_cluster
  install_service
  log "Done. The node appears in the panel within a few seconds."
}

# Everything runs from main, so that a download cut off halfway ("curl | bash")
# executes nothing.
main "$@"
