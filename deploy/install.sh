#!/usr/bin/env bash
# Interactive installer for all Orbita roles.
#
#   bash <(curl -Ls https://raw.githubusercontent.com/NeciMNK/Orbita/main/deploy/install.sh)
#   install.sh --role master|standby|node|relay --non-interactive [options]
#   install.sh --join-master <url> --token <token> --name <name> --priority <n> --role standby|witness
#
# The last form is the command that the panel shows after "Add master panel". It asks nothing.
#
# Data flow: ask for the settings (or take them from flags), download and verify everything
# into a temporary directory, and only then change the system. "master" and "standby" are
# installed here: panel binary, web UI, /etc/orbita/panel.env, systemd unit and the "orbita"
# menu. With --join-master, the new panel fetches its state, the cluster CA and a credential from
# the panel that manages the cluster before its first start; a "witness" gets only the binary and
# a service that reports to that panel. "node" and "relay" are delegated to node/install-node.sh and
# wl-relay/install-relay.sh, which own those setups.
#
# With --nginx, a master or node also gets Nginx as its public front end on ports 443 and 80.
# This script installs it and grants the Orbita service the permissions to manage it; the service
# writes the site configuration itself.
#
# Boundaries: the script configures no firewall, no database and no other reverse proxy. It
# contacts no host besides GitHub, the addresses that the operator enters and, for Nginx, the
# package mirrors of the system.
set -euo pipefail
# Makes character ranges in patterns mean ASCII, whatever the locale of the server is.
export LC_ALL=C

# Release that belongs to this version of the script. Raise it with every release: "orbita
# update" downloads this script again and installs what is pinned here.
readonly DEFAULT_VERSION=v0.1.0

readonly REPO=NeciMNK/Orbita
readonly RELEASES=https://github.com/$REPO/releases
readonly RAW_BASE=https://raw.githubusercontent.com/$REPO

readonly SERVICE=orbita-panel
readonly BIN_DIR=/usr/local/bin
readonly CONFIG_DIR=/etc/orbita
readonly ENV_FILE=$CONFIG_DIR/panel.env
readonly DATA_DIR=/var/lib/orbita
readonly WEB_DIR=/srv/orbita
readonly UNIT_FILE=/etc/systemd/system/orbita-panel.service
readonly WITNESS_SERVICE=orbita-witness
readonly WITNESS_UNIT_FILE=/etc/systemd/system/orbita-witness.service
readonly AGENT_UNIT_FILE=/etc/systemd/system/orbita-agent.service
readonly SYSTEMD_RUN_DIR=/run/systemd/system
readonly AGENT_ENV_FILE=/etc/default/orbita-agent

readonly NGINX_CONF=/etc/nginx/nginx.conf
readonly NGINX_STREAMS=/etc/nginx/streams-enabled
readonly NGINX_TLS_DIR=$CONFIG_DIR/tls

# --- Options; empty means "ask, or use the default" ---
ROLE=""
INTERACTIVE=1
UPDATE=0
RECONFIGURE=0
VERSION="" # parse_args sets the default
# The supporting files come from the same branch as the documented command, so that they
# always match this script.
REF=main
LOCAL_BIN=""
LOCAL_DIST=""
PANEL_PORT=""
SUB_PORT=""
NODE_PORT=""
ADMIN_USER=""
# Secrets are accepted from the environment or a file, but not as a flag: every local user
# can read command lines.
ADMIN_PASS=${ORBITA_ADMIN_PASS:-}
TOTP=0
MASTER_ADDRESS=""
TLS_MODE=""
PUBLIC_URL=""
SUB_URL=""
PANEL_PATH="" # secret base paths; they apply to a new panel only
SUB_PATH=""
PRIORITY=""
PRIMARY=""
CA_DIR=""
JOIN_MASTER=""
MASTER_NAME=""
MASTER_URL=""
JOIN_TOKEN=${ORBITA_JOIN_TOKEN:-}
XRAY_VERSION=""
EXIT_HOST=${EXIT_HOST:-}
RELAY_PORTS=""
REALM_SHA256=""
NGINX="" # 1 or 0

# --- Results ---
ARCH=""
WORK_DIR=""
SCRIPT_DIR=""
STAGED_UI=""
KEEP_CONFIG=0
PASS_GENERATED=0
TOTP_SECRET=""
ENDPOINTS=""
USED_PORTS=" "

log() { printf '==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<EOF
Usage: install.sh [--role master|standby|witness|node|relay] [options]

Without options, the script asks for everything it needs.

General
  --role <role>            master, standby, witness, node or relay
  --non-interactive        never ask; use flags and defaults
  --version <tag>          Orbita release, or "latest" (default: $DEFAULT_VERSION,
                           with --join-master: latest)
  --local-bin <path>       directory with orbita-panel and orbita-agent, or one binary
  --local-dist <path>      built web UI: a directory or a .tar.gz
  --ref <ref>              branch or tag of the supporting files (default: main)
  --update                 update an installed panel and keep its configuration
  --reconfigure            replace the settings of an installed panel
  -h, --help               show this help

Master, standby and node
  --nginx                  let Orbita manage Nginx on ports 443 and 80
  --no-nginx               do not (default with --non-interactive)

Master and standby
  --panel-port <port>      panel HTTP port (default: 8080)
  --sub-port <port>        subscription HTTP port (default: 8081)
  --node-port <port>       mTLS port for nodes (default: 8443)
  --admin-user <name>      (default: admin)
  --admin-pass-file <file> file with the password; or set ORBITA_ADMIN_PASS
                           (default: generate one)
  --totp                   generate a secret for two-factor login
  --master-address <addr>  public host[:port] of this master for nodes
  --https                  listen on loopback, behind a TLS reverse proxy (default)
  --insecure-http          listen on all interfaces without TLS; for tests in a LAN only
  --public-url <url>       https:// URL of the panel
  --sub-url <url>          https:// base URL of subscriptions
  --panel-path <path>      base path of a new panel, for example /k9m2x7p4q1w8 (default: a
                           random one when asked, / with --non-interactive)
  --sub-path <path>        base path of subscription links (default: a random one when
                           asked, /sub with --non-interactive)
  --priority <number>      rank, the lowest is preferred (default: master 1, standby 2)

Standby only
  --primary <addr>         host[:port] of the primary master for nodes
  --ca-dir <dir>           copy of the primary's "pki" directory (ca.crt and ca.key)

Join an existing cluster as standby or witness (replaces --primary and --ca-dir, never asks)
  --join-master <url>      https:// URL of the panel that manages the cluster, with its
                           base path
  --token <token>          one-time token from that panel; or set ORBITA_JOIN_TOKEN
  --name <name>            name of this master (default: host name)

Node
  --master <url>           https:// URL of the panel, with its base path
  --join <token>           one-time join token; or set ORBITA_JOIN_TOKEN
  --xray-version <tag>     xray-core release

Relay
  --exit-host <host>       exit node to forward to
  --ports <list>           TCP ports (default: 443,8443,9443)
  --realm-sha256 <hex>     SHA-256 of the realm archive, if none is pinned
EOF
}

parse_args() {
  while [ $# -gt 0 ]; do
    case "$1" in
      -h|--help) usage; exit 0 ;;
      --non-interactive) INTERACTIVE=0; shift; continue ;;
      --update) UPDATE=1; shift; continue ;;
      --reconfigure) RECONFIGURE=1; shift; continue ;;
      --totp) TOTP=1; shift; continue ;;
      --nginx) NGINX=1; shift; continue ;;
      --no-nginx) NGINX=0; shift; continue ;;
      --https) TLS_MODE=https; shift; continue ;;
      --insecure-http) TLS_MODE=http; shift; continue ;;
    esac
    # An empty value is refused too: it usually comes from an unset variable in a script.
    [ $# -ge 2 ] && [ -n "$2" ] || die "unknown option or missing value: $1 (see --help)"
    case "$1" in
      --role) ROLE=$2 ;;
      --version) VERSION=$2 ;;
      --ref) REF=$2 ;;
      --local-bin) LOCAL_BIN=$2 ;;
      --local-dist) LOCAL_DIST=$2 ;;
      --panel-port) PANEL_PORT=$2 ;;
      --sub-port) SUB_PORT=$2 ;;
      --node-port) NODE_PORT=$2 ;;
      --admin-user) ADMIN_USER=$2 ;;
      --admin-pass-file)
        [ -r "$2" ] || die "cannot read $2"
        ADMIN_PASS=$(head -n 1 "$2") ;;
      --master-address) MASTER_ADDRESS=$2 ;;
      --public-url) PUBLIC_URL=$2 ;;
      --sub-url) SUB_URL=$2 ;;
      --panel-path) PANEL_PATH=$2 ;;
      --sub-path) SUB_PATH=$2 ;;
      --priority) PRIORITY=$2 ;;
      --primary) PRIMARY=$2 ;;
      --ca-dir) CA_DIR=$2 ;;
      --join-master) JOIN_MASTER=$2 ;;
      --name) MASTER_NAME=$2 ;;
      --master) MASTER_URL=$2 ;;
      --join|--token) JOIN_TOKEN=$2 ;;
      --xray-version) XRAY_VERSION=$2 ;;
      --exit-host) EXIT_HOST=$2 ;;
      --ports) RELAY_PORTS=$2 ;;
      --realm-sha256) REALM_SHA256=$2 ;;
      *) die "unknown option: $1 (see --help)" ;;
    esac
    shift 2
  done
  case "$ROLE" in ""|master|standby|witness|node|relay) ;; *) die "unknown role: $ROLE" ;; esac
  if [ -n "$JOIN_MASTER" ]; then
    # The command from the panel is complete, so it must also run where nobody can answer.
    INTERACTIVE=0
    ROLE=${ROLE:-standby}
    [ "$ROLE" = standby ] || [ "$ROLE" = witness ] || die "--join-master needs --role standby or witness"
    [ -z "$PRIMARY$CA_DIR" ] || die "--join-master replaces --primary and --ca-dir"
    valid_panel_url "$JOIN_MASTER" || die "invalid --join-master"
    valid_token "$JOIN_TOKEN" || die "--join-master needs --token"
    [ -z "$MASTER_NAME" ] || valid_master_name "$MASTER_NAME" || die "invalid --name"
    JOIN_MASTER=${JOIN_MASTER%/}
  elif [ "$ROLE" = witness ] && [ "$UPDATE" -eq 0 ]; then
    die "a witness needs --join-master and --token; create the command in the panel: Cluster, Add master panel"
  fi
  if [ -z "$VERSION" ]; then
    # A new master reads the state of the other panel, so it must not be older than that one.
    if [ -n "$JOIN_MASTER" ]; then VERSION=latest; else VERSION=$DEFAULT_VERSION; fi
  fi
  # Both values become part of a download URL.
  [[ $VERSION =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || die "invalid version: $VERSION"
  [[ $REF =~ ^[A-Za-z0-9][A-Za-z0-9._/-]*$ && $REF != *..* ]] || die "invalid ref: $REF"
  [ -z "$LOCAL_BIN" ] || [ -e "$LOCAL_BIN" ] || die "no such file or directory: $LOCAL_BIN"
  [ -z "$LOCAL_DIST" ] || [ -e "$LOCAL_DIST" ] || die "no such file or directory: $LOCAL_DIST"
}

check_system() {
  [ "$(uname -s)" = Linux ] || die "only Linux is supported"
  case "$(uname -m)" in
    x86_64|amd64) ARCH=amd64 ;;
    aarch64|arm64) ARCH=arm64 ;;
    *) die "unsupported architecture: $(uname -m)" ;;
  esac
  [ "$(id -u)" -eq 0 ] || die "run this script as root, for example in a shell opened with: sudo -i"
  [ -d "$SYSTEMD_RUN_DIR" ] || die "systemd is required"
  local tool
  for tool in awk base32 curl cut grep head install mktemp sha256sum systemctl tar tr; do
    command -v "$tool" >/dev/null || die "missing command: $tool"
  done
}

# --- Questions ---------------------------------------------------------------------------

# open_terminal connects descriptor 3 to the operator. With "curl | bash", standard input
# is the script itself, and reading answers from it would swallow code.
open_terminal() {
  [ "$INTERACTIVE" -eq 1 ] || return 0
  if [ -t 0 ]; then
    exec 3<&0
  elif { : </dev/tty; } 2>/dev/null; then
    exec 3</dev/tty
  else
    die "there is no terminal to ask on; use --role and --non-interactive"
  fi
}

read_answer() { # variable name; further arguments are passed to read
  local name=$1
  shift
  IFS= read -r -u 3 "$@" "$name" || die "input ended"
}

# ask sets a variable from the operator's answer. A flag given before becomes the default.
# The validator prints its own message; without a terminal its failure ends the script.
ask() { # variable name, question, default, validator
  local value=${!1:-$3} answer
  if [ "$INTERACTIVE" -eq 0 ]; then
    "$4" "$value" || die "invalid or missing value for: $2"
    printf -v "$1" '%s' "$value"
    return
  fi
  while :; do
    printf '%s%s: ' "$2" "${value:+ [$value]}" >&2
    read_answer answer
    answer=${answer:-$value}
    if "$4" "$answer"; then
      printf -v "$1" '%s' "$answer"
      return
    fi
  done
}

ask_yes_no() { # question, default (y or n)
  local answer
  [ "$INTERACTIVE" -eq 1 ] || { [ "$2" = y ]; return; }
  while :; do
    if [ "$2" = y ]; then printf '%s [Y/n]: ' "$1" >&2; else printf '%s [y/N]: ' "$1" >&2; fi
    read_answer answer
    case "${answer:-$2}" in
      [Yy]|[Yy]es) return 0 ;;
      [Nn]|[Nn]o) return 1 ;;
    esac
  done
}

invalid() { printf '  %s\n' "$*" >&2; return 1; }

port_busy() {
  command -v ss >/dev/null || return 1
  # The ports of a running panel are its own, so they say nothing about a conflict.
  ! systemctl is-active --quiet "$SERVICE" || return 1
  [ -n "$(ss -Hltn "sport = :$1" 2>/dev/null)" ]
}

valid_port() {
  # The unit runs the panel without the privilege to bind ports below 1024.
  [[ $1 =~ ^[1-9][0-9]{3,4}$ ]] && [ "$1" -le 65535 ] || { invalid "enter a port from 1024 to 65535"; return 1; }
  [[ $USED_PORTS != *" $1 "* ]] || { invalid "port $1 is already used for another listener"; return 1; }
  ! port_busy "$1" || { invalid "another program is listening on port $1"; return 1; }
}

valid_user() {
  [[ $1 =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$ ]] || invalid "use up to 32 letters, digits, dots, dashes or underscores"
}

# valid_password refuses characters that systemd and Docker read differently in environment
# files: the panel would then expect another password than the one shown to the operator.
valid_password() {
  [[ $1 =~ ^[!-~]{12,128}$ && $1 != *[\"\'\\]* ]] ||
    invalid "use 12 to 128 ASCII characters without spaces, quotes and backslashes"
}

valid_priority() {
  [[ $1 =~ ^(0|[1-9][0-9]{0,4})$ ]] && [ "$1" -le 10000 ] || invalid "enter a number from 0 to 10000"
}

# valid_url applies the same rule as the panel, which would otherwise refuse to start.
valid_url() {
  [[ $1 =~ ^https://([A-Za-z0-9.-]+|\[[0-9A-Fa-f:.]+\])(:[0-9]{1,5})?/?$ ]] ||
    invalid "enter a URL like https://panel.example.com"
}
# valid_panel_url also allows the secret base path of another panel.
valid_panel_url() {
  [[ $1 =~ ^https://([A-Za-z0-9.-]+|\[[0-9A-Fa-f:.]+\])(:[0-9]{1,5})?(/[A-Za-z0-9_-]{1,64})?/?$ ]] ||
    invalid "enter a URL like https://panel.example.com/secret-path"
}
valid_optional_url() { [ -z "$1" ] || valid_url "$1"; }

# normalize_path prints a path with a leading and without a trailing slash; the root becomes "/".
normalize_path() {
  local segment=${1#/}
  printf '/%s' "${segment%/}"
}

# valid_segment applies the same rules as internal/api/paths.go, because the panel does not start
# with an invalid path.
valid_segment() {
  local path
  path=$(normalize_path "$1")
  [[ $path =~ ^/[A-Za-z0-9_-]{1,64}$ ]] ||
    { invalid "use 1 to 64 letters, digits, dashes or underscores after the slash"; return 1; }
  [[ ! ${path,,} =~ ^/(api|assets|health)$ ]] || invalid "$path is reserved"
}
valid_panel_path() { [ "$1" = / ] || valid_segment "$1"; }
valid_sub_path() {
  valid_segment "$1" || return 1
  # Every user knows the path of the subscriptions, so it would give the panel away.
  [ "$(normalize_path "$1")" != "$(normalize_path "$PANEL_PATH")" ] || invalid "it must differ from the path of the panel"
}

valid_endpoints() { normalize_endpoints "$1" >/dev/null; }

valid_ca_dir() {
  [ -n "$1" ] && [ -f "$1/ca.crt" ] && [ -f "$1/ca.key" ] ||
    invalid "the directory must contain ca.crt and ca.key of the primary master"
}

valid_token() { [[ $1 =~ ^[A-Za-z0-9._~+/=-]+$ ]] || invalid "enter the join token from the panel"; }

valid_master_name() {
  [[ $1 =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$ ]] || invalid "use up to 63 letters, digits, dots, dashes or underscores"
}

valid_exit_host() {
  [[ $1 =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$ ]] || invalid "enter a host name or an IPv4 address"
}

valid_port_list() {
  [[ $1 =~ ^[1-9][0-9]{0,4}(,[1-9][0-9]{0,4})*$ ]] || invalid "enter ports like 443,8443,9443"
}

valid_sha256() { [[ $1 =~ ^[0-9A-Fa-f]{64}$ ]] || invalid "enter 64 hexadecimal digits"; }

# normalize_endpoints prints a comma-separated host:port list for MASTER_ENDPOINTS. The node
# port is added where it is missing, and IPv6 addresses get the brackets that Go requires.
normalize_endpoints() { # list
  local item result="" port
  local -a items
  IFS=, read -r -a items <<<"${1// /}"
  for item in ${items[@]+"${items[@]}"}; do
    case "$item" in
      "["*"]:"*) ;;
      "["*"]") item="$item:$NODE_PORT" ;;
      *:*:*) item="[$item]:$NODE_PORT" ;;
      *:*) ;;
      *) item="$item:$NODE_PORT" ;;
    esac
    port=${item##*:}
    [[ $item =~ ^([A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?|\[[0-9A-Fa-f:.]+\]):[1-9][0-9]{0,4}$ ]] &&
      [ "$port" -le 65535 ] || { invalid "not a host or host:port: $item"; return 1; }
    result=${result:+$result,}$item
  done
  [ -n "$result" ] || { invalid "enter a host name or an IP address"; return 1; }
  printf '%s' "$result"
}

# local_address guesses the address of this server from its routing table. No packet is sent,
# and no external "what is my IP" service learns about the installation. Behind NAT the
# result is a private address, which is why it is only a suggestion.
local_address() {
  command -v ip >/dev/null || return 0
  { ip -4 route get 192.0.2.1 2>/dev/null || true; } |
    awk '{ for (i = 1; i < NF; i++) if ($i == "src" && !found) { print $(i + 1); found = 1 } }'
}

random_password() {
  # A fixed amount of input instead of an endless "tr </dev/urandom | head", which ends in
  # a broken pipe and would trip pipefail. 512 bytes yield about 124 usable characters.
  head -c 512 /dev/urandom | tr -dc 'A-Za-z0-9' | cut -c 1-20
}

random_path() { printf '/%s' "$(head -c 512 /dev/urandom | tr -dc 'A-Za-z0-9' | cut -c 1-12)"; }

choose_role() {
  [ -z "$ROLE" ] || return 0
  [ "$INTERACTIVE" -eq 1 ] || die "--role is required with --non-interactive"
  local answer
  cat >&2 <<'EOF'

Orbita installer - what should this server be?

  1) Master Panel (Primary)
  2) Standby Master (HA)
  3) Proxy Node (Agent + Xray-core)
  4) Stateless L4 Relay (realm)
  0) Exit

EOF
  while [ -z "$ROLE" ]; do
    printf 'Choice [1]: ' >&2
    read_answer answer
    case "${answer:-1}" in
      1) ROLE=master ;;
      2) ROLE=standby ;;
      3) ROLE=node ;;
      4) ROLE=relay ;;
      0) exit 0 ;;
    esac
  done
}

ask_password() {
  local repeated
  if [ "$INTERACTIVE" -eq 1 ] && [ -z "$ADMIN_PASS" ]; then
    while :; do
      printf 'Admin password (hidden) [Enter = generate]: ' >&2
      read_answer ADMIN_PASS -s
      printf '\n' >&2
      [ -n "$ADMIN_PASS" ] || break
      valid_password "$ADMIN_PASS" || continue
      printf 'Repeat the password: ' >&2
      read_answer repeated -s
      printf '\n' >&2
      [ "$ADMIN_PASS" != "$repeated" ] || return 0
      invalid "the passwords differ" || true
    done
  fi
  if [ -z "$ADMIN_PASS" ]; then
    ADMIN_PASS=$(random_password)
    PASS_GENERATED=1
  fi
  valid_password "$ADMIN_PASS" || die "the admin password cannot be used"
}

ask_tls_mode() {
  local answer
  if [ -z "$TLS_MODE" ] && [ "$INTERACTIVE" -eq 1 ]; then
    cat >&2 <<'EOF'
How will browsers reach the panel?
  1) HTTPS through a reverse proxy on this server (listens on loopback only)
  2) Plain HTTP, for tests in a trusted LAN (passwords and sessions are not encrypted)
EOF
    while [ -z "$TLS_MODE" ]; do
      printf 'Choice [1]: ' >&2
      read_answer answer
      case "${answer:-1}" in 1) TLS_MODE=https ;; 2) TLS_MODE=http ;; esac
    done
  fi
  TLS_MODE=${TLS_MODE:-https}
  if [ "$TLS_MODE" = https ]; then
    ask PUBLIC_URL "Public panel URL, https://... (Enter = address in the browser)" "" valid_optional_url
    ask SUB_URL "Public subscription URL, https://... (Enter = address of the request)" "" valid_optional_url
  else
    # Not asked for, but a flag must still be valid, or the panel would refuse to start.
    valid_optional_url "$PUBLIC_URL" && valid_optional_url "$SUB_URL" || die "invalid public URL"
  fi
}

# ask_paths chooses the secret base paths of a new panel. An existing one keeps them in its state,
# where they can only be changed in the web UI, and a panel that joins a cluster gets those of the
# other panel.
ask_paths() {
  if [ -n "$JOIN_MASTER" ] || [ -e "$DATA_DIR/state.json" ]; then
    [ -z "$PANEL_PATH$SUB_PATH" ] || warn "--panel-path and --sub-path are ignored, because the panel has its paths already"
    PANEL_PATH=""
    SUB_PATH=""
    return
  fi
  local panel_default=/ sub_default=/sub
  if [ "$INTERACTIVE" -eq 1 ]; then
    printf 'Secret paths hide the panel and the subscriptions from scanners.\n' >&2
    panel_default=$(random_path)
    sub_default=$(random_path)
  fi
  ask PANEL_PATH "Path of the panel (Enter = random, / = none)" "$panel_default" valid_panel_path
  ask SUB_PATH "Path of subscription links (Enter = random, /sub = the classic one)" "$sub_default" valid_sub_path
  PANEL_PATH=$(normalize_path "$PANEL_PATH")
  SUB_PATH=$(normalize_path "$SUB_PATH")
}

ask_panel_settings() {
  ask PANEL_PORT "Panel HTTP port" 8080 valid_port
  USED_PORTS+="$PANEL_PORT "
  ask SUB_PORT "Subscription HTTP port" 8081 valid_port
  USED_PORTS+="$SUB_PORT "
  ask NODE_PORT "Node mTLS port" 8443 valid_port
  ask ADMIN_USER "Admin username" admin valid_user
  ask_password
  if [ "$TOTP" -eq 1 ] || ask_yes_no "Enable two-factor login (TOTP)?" n; then
    # 160 bits, the length recommended by RFC 4226. It encodes without padding.
    TOTP_SECRET=$(head -c 20 /dev/urandom | base32)
  fi

  if [ "$ROLE" = standby ]; then
    ask PRIORITY "Priority of this master (the lowest number is preferred)" 2 valid_priority
    if [ -z "$JOIN_MASTER" ]; then # otherwise both come from the other panel, see join_cluster
      ask PRIMARY "Address of the primary master for nodes, host[:port]" "" valid_endpoints
      ask CA_DIR "Directory with a copy of the primary's cluster CA (pki)" /root/orbita-pki valid_ca_dir
    fi
  else
    # Without an explicit rank the panel uses 100, and a standby with 2 would take over.
    PRIORITY=${PRIORITY:-1}
    valid_priority "$PRIORITY" || die "invalid --priority"
  fi

  [ "$INTERACTIVE" -eq 1 ] || [ -n "$MASTER_ADDRESS" ] ||
    warn "--master-address is not set, using the local address of this server; nodes must be able to reach it"
  ask MASTER_ADDRESS "Public domain or IP of this master for nodes" "$(local_address)" valid_endpoints
  ENDPOINTS=$(normalize_endpoints "$MASTER_ADDRESS")
  if [ "$ROLE" = standby ] && [ -z "$JOIN_MASTER" ]; then
    local primary
    primary=$(normalize_endpoints "$PRIMARY")
    [ "$primary" != "$ENDPOINTS" ] || die "the primary and this master have the same address"
    # Nodes try the addresses in this order, so the primary comes first.
    ENDPOINTS=$primary,$ENDPOINTS
  fi
  ask_tls_mode
  if [ "$TLS_MODE" = http ]; then
    [ "$NGINX" != 1 ] || die "--nginx cannot be combined with --insecure-http"
    NGINX=0
  fi
  ask_paths
  ask_nginx
}

# --- Downloads ---------------------------------------------------------------------------

fetch() { # url, file
  # --proto also applies to redirects, which must not downgrade to HTTP.
  curl --fail --silent --show-error --location --proto '=https' --retry 3 --output "$2" "$1" ||
    die "download failed: $1"
}

# deploy_file copies a supporting file from the checkout that contains this script, or
# downloads it if the script itself was piped from the network.
deploy_file() { # path below deploy/, target
  if [ -n "$SCRIPT_DIR" ] && [ -f "$SCRIPT_DIR/$1" ]; then
    cp "$SCRIPT_DIR/$1" "$2"
  else
    fetch "$RAW_BASE/$REF/deploy/$1" "$2"
  fi
}

# fetch_release downloads a release asset and checks it against SHA256SUMS. The checksums
# come from the same release: they detect damaged and mixed-up files, while the protection
# against forged ones is the HTTPS connection to GitHub.
fetch_release() { # asset, target
  local base expected
  if [ "$VERSION" = latest ]; then base=$RELEASES/latest/download; else base=$RELEASES/download/$VERSION; fi
  [ -f "$WORK_DIR/SHA256SUMS" ] || fetch "$base/SHA256SUMS" "$WORK_DIR/SHA256SUMS"
  log "Downloading $1 ($VERSION)"
  fetch "$base/$1" "$2"
  expected=$(awk -v name="$1" '($2 == name || $2 == "*" name) && !found { print $1; found = 1 }' "$WORK_DIR/SHA256SUMS")
  # A missing entry must count as a failure, not as "nothing to check".
  [ "${#expected}" -eq 64 ] || die "SHA256SUMS has no checksum for $1"
  printf '%s  %s\n' "$expected" "$2" | sha256sum --check --status || die "checksum mismatch: $1"
}

# stage_binary puts a binary into the work directory. It returns 1 if --local-bin does not
# contain it, so that the caller decides whether it is required.
stage_binary() { # orbita-panel or orbita-agent
  local source
  if [ -z "$LOCAL_BIN" ]; then
    fetch_release "$1-linux-$ARCH" "$WORK_DIR/$1"
    return
  fi
  for source in "$LOCAL_BIN/$1" "$LOCAL_BIN/$1-linux-$ARCH"; do
    if [ -f "$source" ]; then
      # Checked explicitly, because callers use this function in a condition, where bash
      # ignores "set -e".
      cp "$source" "$WORK_DIR/$1" || die "cannot copy $source"
      return
    fi
  done
  return 1
}

stage_web_ui() {
  local archive="" root=$WORK_DIR/dist
  mkdir "$root"
  if [ -d "$LOCAL_DIST" ]; then
    cp -R "$LOCAL_DIST/." "$root/"
  else
    archive=$LOCAL_DIST
    if [ -z "$archive" ]; then
      archive=$WORK_DIR/frontend-dist.tar.gz
      fetch_release frontend-dist.tar.gz "$archive"
    fi
    tar -xzf "$archive" -C "$root" --no-same-owner
  fi
  # Accept archives made inside of dist/ as well as archives of the directory itself.
  [ -f "$root/index.html" ] || root=$root/dist
  [ -f "$root/index.html" ] || die "the web UI contains no index.html"
  # The panel runs as a temporary user and needs read access; nobody but root may write.
  chmod -R u=rwX,go=rX "$root"
  STAGED_UI=$root
}

stage_panel() {
  if [ -f "$LOCAL_BIN" ]; then
    cp "$LOCAL_BIN" "$WORK_DIR/orbita-panel"
  else
    stage_binary orbita-panel || die "no orbita-panel in $LOCAL_BIN"
    # Not needed by the panel. It is installed without a service, for operators who later
    # join this machine as a node with a local binary.
    stage_binary orbita-agent || warn "no orbita-agent in $LOCAL_BIN, skipping it"
  fi
  stage_web_ui
  deploy_file panel/orbita-panel.service "$WORK_DIR/orbita-panel.service"
  deploy_file panel/panel.env.example "$WORK_DIR/panel.env.example"
  deploy_file orbita-cli.sh "$WORK_DIR/orbita"
}

# --- Nginx front end ---------------------------------------------------------------------

# listeners prints the sockets on a TCP port with their processes.
listeners() { command -v ss >/dev/null || return 0; ss -Hltnp "sport = :$1" 2>/dev/null || true; }

# ask_nginx decides whether Orbita manages Nginx on this server. Without a terminal it has to be
# requested, because it takes over ports that other programs may need.
ask_nginx() {
  if [ -z "$NGINX" ]; then
    NGINX=0
    if [ "$INTERACTIVE" -eq 1 ] && ask_yes_no "Set up Nginx, so that everything is reached through ports 443 and 80?" y; then NGINX=1; fi
  fi
  [ "$NGINX" -eq 1 ] || return 0
  command -v apt-get >/dev/null || command -v dnf >/dev/null || command -v yum >/dev/null ||
    die "--nginx needs apt-get, dnf or yum"
  # An earlier installation of the same kind uses the ports rightfully.
  [ ! -e "$NGINX_STREAMS/orbita-stream.conf" ] || return 0
  # Checked now, since "nginx -t" does not notice occupied ports. An Xray of this node gives up
  # port 443 by itself, and a plain Nginx on port 80 is the one to be configured.
  local busy
  busy=$(listeners 443 | grep -v '"xray"' || true)
  [ -z "$busy" ] || die "another program uses port 443: $busy"
  busy=$(listeners 80 | grep -v '"nginx"' || true)
  [ -z "$busy" ] || die "another program uses port 80: $busy"
}

# ensure_stream_include makes nginx.conf load $NGINX_STREAMS in its stream context, which the
# distributions do not prepare. The original file is restored if Nginx refuses the result.
ensure_stream_include() {
  local include="include $NGINX_STREAMS/*.conf;" backup
  install -d -m 0755 "$NGINX_STREAMS"
  ! grep -Eq "^[^#]*include[[:space:]]+$NGINX_STREAMS/[*][.]conf;" "$NGINX_CONF" || return 0
  backup=$NGINX_CONF.orbita-$(date +%Y%m%d-%H%M%S)
  cp -p "$NGINX_CONF" "$backup"
  if grep -Eq '^[[:space:]]*stream[[:space:]]*[{]' "$NGINX_CONF"; then
    # Only one stream block is allowed, so extend the existing one.
    awk -v line="$include" '
      !done && /^[[:space:]]*stream[[:space:]]*[{]/ { sub(/[{]/, "{ " line); done = 1 }
      { print }' "$backup" >"$NGINX_CONF"
  else
    printf '\n# Added by the Orbita installer.\nstream { %s }\n' "$include" >>"$NGINX_CONF"
  fi
  if ! nginx -t 2>"$WORK_DIR/nginx.log"; then
    cp -p "$backup" "$NGINX_CONF"
    cat "$WORK_DIR/nginx.log" >&2
    die "nginx does not accept the stream block; $NGINX_CONF was restored"
  fi
}

# ensure_default_certificate creates a self-signed certificate if there is none. Nginx needs one
# to start; names with an issued certificate do not use it.
ensure_default_certificate() {
  if [ -e "$NGINX_TLS_DIR/fullchain.pem" ] && [ -e "$NGINX_TLS_DIR/privkey.pem" ]; then return 0; fi
  # Half a pair belongs to somebody who is not finished; never overwrite a private key.
  if [ -e "$NGINX_TLS_DIR/fullchain.pem" ] || [ -e "$NGINX_TLS_DIR/privkey.pem" ]; then
    die "$NGINX_TLS_DIR must contain both fullchain.pem and privkey.pem, or neither"
  fi
  install -d -m 0755 "$CONFIG_DIR"
  install -d -m 0700 "$NGINX_TLS_DIR"
  (
    umask 077
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 3650 -subj /CN=localhost \
      -keyout "$NGINX_TLS_DIR/privkey.pem" -out "$NGINX_TLS_DIR/fullchain.pem" 2>/dev/null
  ) || die "cannot create a certificate in $NGINX_TLS_DIR"
  warn "$NGINX_TLS_DIR contains a self-signed certificate; replace it with a trusted one, or probes can tell this server from an ordinary site"
}

# setup_nginx installs Nginx and lets a service of Orbita manage it. It must run before the
# service starts.
setup_nginx() { # systemd service
  local fresh=1 default_site=/etc/nginx/sites-enabled/default
  ! command -v nginx >/dev/null || fresh=0
  log "Installing Nginx"
  if command -v apt-get >/dev/null; then
    apt-get update -qq
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq nginx libnginx-mod-stream openssl >/dev/null
  elif command -v dnf >/dev/null; then dnf install -y -q nginx nginx-mod-stream openssl
  else yum install -y -q nginx nginx-mod-stream openssl
  fi
  if [ -L "$default_site" ]; then
    # The welcome page claims to be the default server of port 80, and there can be only one.
    if [ "$fresh" -eq 1 ] || ask_yes_no "Disable the Nginx site $default_site, which conflicts with Orbita?" n; then
      rm -f "$default_site" # only the link; the site stays in sites-available
    else
      die "$default_site is enabled; disable it first, or use --no-nginx"
    fi
  fi
  ensure_stream_include
  ensure_default_certificate
  # SELinux otherwise forbids Nginx to connect to the inbounds and the panel.
  if command -v getenforce >/dev/null && [ "$(getenforce)" = Enforcing ]; then
    setsebool -P httpd_can_network_connect 1 || warn "cannot set the SELinux option httpd_can_network_connect"
  fi
  systemctl enable --quiet nginx
  systemctl restart nginx || die "nginx did not start, see: journalctl -u nginx"

  # The agent replaces /var/www/orbita-decoy as a whole, so it needs the parent directory.
  install -d -m 0755 /var/www
  install -d -m 0755 "/etc/systemd/system/$1.service.d"
  cat >"/etc/systemd/system/$1.service.d/nginx.conf" <<'EOF'
# Written by the Orbita installer: lets the service manage Nginx.
#
# "nginx -t" binds the public ports for a test, reads private keys and opens its log and pid
# file; "nginx -s reload" signals the master process, which belongs to root. Whoever controls the
# configuration of Nginx has the power of root in the end, so remove this file together with
# ORBITA_NGINX_ENABLED if you prefer the stricter isolation.
[Unit]
After=nginx.service

[Service]
AmbientCapabilities=CAP_NET_BIND_SERVICE CAP_KILL CAP_DAC_OVERRIDE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE CAP_KILL CAP_DAC_OVERRIDE
ReadWritePaths=/etc/nginx/conf.d /etc/nginx/streams-enabled /run /var/log/nginx -/var/lib/nginx -/var/www
EOF
}

# --- Panel installation ------------------------------------------------------------------

get_env() { # key; prints the active value in panel.env
  awk -v key="$1=" 'index($0, key) == 1 { value = substr($0, length(key) + 1) } END { print value }' "$ENV_FILE"
}

# set_env sets a key and uses the commented example line as its place, which keeps the
# explanations of the template next to the values.
set_env() { # file, key, value
  local next
  next=$(mktemp "$1.XXXXXX") # mode 0600 from the start, because the file holds credentials
  # The value goes through the environment, as "awk -v" would interpret backslashes.
  ENV_VALUE=$3 awk -v key="$2=" '
    index($0, key) == 1 || index($0, "#" key) == 1 {
      if (!done) print key ENVIRON["ENV_VALUE"]
      done = 1
      next
    }
    { print }
    END { if (!done) print key ENVIRON["ENV_VALUE"] }' "$1" >"$next"
  mv -f "$next" "$1"
}

write_config() {
  local draft=$CONFIG_DIR/.panel.env.new bind=127.0.0.1 insecure=false
  if [ "$TLS_MODE" = http ]; then bind=""; insecure=true; fi
  # The panel's temporary user must be able to enter it to read plugins.d.
  install -d -m 0755 "$CONFIG_DIR"
  if [ -f "$ENV_FILE" ]; then
    # Settings that this script does not ask for, such as API tokens, are kept.
    install -m 0600 "$ENV_FILE" "$ENV_FILE.bak-$(date +%Y%m%d-%H%M%S)"
    install -m 0600 "$ENV_FILE" "$draft"
  else
    install -m 0600 "$WORK_DIR/panel.env.example" "$draft"
  fi
  set_env "$draft" ORBITA_ADMIN_USER "$ADMIN_USER"
  set_env "$draft" ORBITA_ADMIN_PASS "$ADMIN_PASS"
  set_env "$draft" ORBITA_ADMIN_TOTP_SECRET "$TOTP_SECRET"
  set_env "$draft" PANEL_LISTEN_ADDR "$bind:$PANEL_PORT"
  set_env "$draft" SUB_LISTEN_ADDR "$bind:$SUB_PORT"
  set_env "$draft" NODE_LISTEN_ADDR ":$NODE_PORT"
  set_env "$draft" ORBITA_INSECURE_COOKIES "$insecure"
  set_env "$draft" ORBITA_PUBLIC_URL "${PUBLIC_URL%/}"
  set_env "$draft" ORBITA_SUB_PUBLIC_URL "${SUB_URL%/}"
  if [ -n "$PANEL_PATH" ]; then
    set_env "$draft" ORBITA_PANEL_PATH "$PANEL_PATH"
    set_env "$draft" ORBITA_SUB_PATH "$SUB_PATH"
  fi
  set_env "$draft" MASTER_ENDPOINTS "$ENDPOINTS"
  set_env "$draft" ORBITA_MASTER_PRIORITY "$PRIORITY"
  [ -z "$MASTER_NAME" ] || set_env "$draft" NODE_NAME "$MASTER_NAME"
  set_env "$draft" ORBITA_STATIC_DIR "$WEB_DIR/dist"
  if [ "$NGINX" -eq 1 ]; then
    set_env "$draft" ORBITA_NGINX_ENABLED true
  elif [ -n "$(get_env ORBITA_NGINX_ENABLED 2>/dev/null)" ]; then
    set_env "$draft" ORBITA_NGINX_ENABLED false
  fi
  # A rename is atomic: a crash leaves either the old or the new configuration.
  mv -f "$draft" "$ENV_FILE"
}

# seed_ca installs the CA of the primary before the first start. Otherwise the panel would
# create its own, and nodes of the cluster would reject this master.
seed_ca() {
  local pki=$DATA_DIR/pki
  [ "$CA_DIR" -ef "$pki" ] && return
  if [ -e "$pki/ca.crt" ] || [ -e "$pki/ca.key" ]; then
    # Never replace a CA: nodes that joined with it could not be recovered.
    [ -f "$pki/ca.crt" ] && [ -f "$pki/ca.key" ] &&
      [ "$(sha256sum <"$CA_DIR/ca.crt")" = "$(sha256sum <"$pki/ca.crt")" ] &&
      [ "$(sha256sum <"$CA_DIR/ca.key")" = "$(sha256sum <"$pki/ca.key")" ] ||
      die "$pki already contains a different cluster CA; back it up and move it away first"
    return
  fi
  log "Installing the cluster CA"
  [ -d "$DATA_DIR" ] || install -d -m 0700 "$DATA_DIR"
  install -d -m 0700 "$pki"
  install -m 0600 "$CA_DIR/ca.key" "$pki/ca.key"
  install -m 0644 "$CA_DIR/ca.crt" "$pki/ca.crt"
  own_data pki
}

# own_data gives new files in the data directory to its owner. systemd hands a new state directory
# to the service user at the first start, but skips one that this user already owns. In that case
# the new files must match by themselves.
own_data() { # names below the data directory
  local item
  for item in "$@"; do
    [ ! -e "$DATA_DIR/$item" ] || chown -R --reference="$DATA_DIR/." "$DATA_DIR/$item"
  done
}

# require_no_data refuses to join with the data of another installation. The panel binary checks
# the same, but only after files were installed.
require_no_data() {
  local item
  for item in state.json cluster.json pki/ca.crt pki/ca.key; do
    [ ! -e "$DATA_DIR/$item" ] ||
      die "$DATA_DIR already contains data of a panel ($item); back it up and move it away first"
  done
}

# join_cluster exchanges the token for the membership and, on a standby, the state and the CA. It
# runs as late as possible, because the token works only once.
join_cluster() {
  local leaders
  log "Joining the cluster of $JOIN_MASTER"
  [ -d "$DATA_DIR" ] || install -d -m 0700 "$DATA_DIR"
  # The token goes through the environment: every local user can read command lines.
  leaders=$(umask 077 && cd / && ORBITA_JOIN_TOKEN=$JOIN_TOKEN ORBITA_DATA_DIR=$DATA_DIR \
    "$BIN_DIR/orbita-panel" cluster join "$JOIN_MASTER") ||
    die "could not join the cluster, see the message above; create a new command in the panel if the token was used"
  own_data pki state.json cluster.json
  if [ "$ROLE" = witness ] || [ -z "$leaders" ]; then return 0; fi
  # The answer ends up in the configuration file, so it is checked like any other input.
  leaders=$(normalize_endpoints "$leaders") || die "the cluster sent invalid node endpoints"
  # Nodes try the addresses in this order. The list may contain this master already.
  case ",$leaders," in
    *",$ENDPOINTS,"*) ENDPOINTS=$leaders ;;
    *) ENDPOINTS=$leaders,$ENDPOINTS ;;
  esac
}

install_panel_files() {
  log "Installing files"
  # Everything belongs to root, so a compromised panel cannot replace its own code.
  install -d -m 0755 "$BIN_DIR" "$WEB_DIR"
  install -m 0755 "$WORK_DIR/orbita-panel" "$BIN_DIR/orbita-panel"
  install -m 0755 "$WORK_DIR/orbita" "$BIN_DIR/orbita"
  # A running agent is updated together with its Xray by install-node.sh, not here.
  if [ -f "$WORK_DIR/orbita-agent" ] && [ ! -e "$AGENT_UNIT_FILE" ]; then
    install -m 0755 "$WORK_DIR/orbita-agent" "$BIN_DIR/orbita-agent"
  fi
  # Copied next to the target first, so that the UI is missing only for an instant.
  rm -rf "$WEB_DIR/dist.new" "$WEB_DIR/dist.old"
  cp -R "$STAGED_UI" "$WEB_DIR/dist.new"
  [ ! -e "$WEB_DIR/dist" ] || mv "$WEB_DIR/dist" "$WEB_DIR/dist.old"
  mv "$WEB_DIR/dist.new" "$WEB_DIR/dist"
  rm -rf "$WEB_DIR/dist.old"
  install -m 0644 "$WORK_DIR/orbita-panel.service" "$UNIT_FILE"
}

start_panel() {
  local address port attempt
  address=$(get_env PANEL_LISTEN_ADDR)
  port=${address##*:}
  port=${port:-8080}
  log "Starting $SERVICE"
  systemctl daemon-reload
  systemctl enable --quiet "$SERVICE"
  systemctl restart "$SERVICE" || die "the service did not start, see: journalctl -u $SERVICE"
  for attempt in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
    # "active" only means that the process exists. The panel is up when it answers.
    if curl --fail --silent --noproxy '*' --max-time 3 --output /dev/null "http://127.0.0.1:$port/api/v1/health"; then
      return
    fi
    sleep 1
  done
  die "the panel does not answer on port $port, see: journalctl -u $SERVICE (settings: $ENV_FILE)"
}

# stored_path prints a base path from the state of the panel, which is the authority: the
# environment only seeds it. A quote inside of a stored text is escaped, so no text can match.
stored_path() { # panel_base_path or sub_base_path
  grep -o "\"$1\":\"[A-Za-z0-9/_-]*\"" "$DATA_DIR/state.json" 2>/dev/null | head -n 1 | cut -d '"' -f 4 || true
}

print_box() { # lines
  local line width=0 border
  for line in "$@"; do [ "${#line}" -le "$width" ] || width=${#line}; done
  printf -v border '%*s' "$((width + 2))" ''
  border=+${border// /-}+
  printf '\n%s\n' "$border"
  for line in "$@"; do printf '| %-*s |\n' "$width" "$line"; done
  printf '%s\n' "$border"
}

print_summary() {
  local url password="(as entered)" host panel_path sub_path title="Orbita master panel is running"
  [ "$ROLE" != standby ] || title="Orbita standby master is running"
  [ "$PASS_GENERATED" -eq 0 ] || password=$ADMIN_PASS
  host=$(local_address)
  panel_path=$(stored_path panel_base_path)
  sub_path=$(stored_path sub_base_path)
  if [ "$TLS_MODE" = http ]; then
    url="http://${host:-SERVER-ADDRESS}:$PANEL_PORT$panel_path/"
  else
    url=${PUBLIC_URL:+${PUBLIC_URL%/}$panel_path/}
    url=${url:-"(your reverse proxy)$panel_path/ -> 127.0.0.1:$PANEL_PORT"}
  fi
  local -a lines=(
    "$title" ""
    "Panel URL:      $url"
    "Username:       $ADMIN_USER"
    "Password:       $password"
  )
  [ -z "$TOTP_SECRET" ] || lines+=("TOTP secret:    $TOTP_SECRET")
  lines+=(
    "Subscriptions:  port $SUB_PORT, path ${sub_path:-/sub}/"
    "Node endpoints: $ENDPOINTS"
    "Settings:       $ENV_FILE"
    ""
    "Management menu: orbita"
  )
  print_box "${lines[@]}"

  printf '\nNext steps:\n'
  [ -z "$panel_path" ] || printf -- '- Save the panel URL: every other address answers 404. To see it again: orbita status\n'
  if [ -n "$TOTP_SECRET" ]; then
    printf -- '- Add the TOTP secret to an authenticator app now; login needs it. As a link:\n'
    printf '  otpauth://totp/Orbita:%s?secret=%s&issuer=Orbita\n' "$ADMIN_USER" "$TOTP_SECRET"
  fi
  printf -- '- Allow TCP port %s for nodes in the firewall.\n' "$NODE_PORT"
  if [ "$TLS_MODE" = http ]; then
    printf -- '- Plain HTTP is for tests only. Nodes can join only through an https:// address.\n'
  elif [ "$NGINX" -eq 1 ]; then
    printf -- '- Allow TCP ports 443 and 80 in the firewall. Nginx publishes the panel and subscription URLs.\n'
    [ -n "$PUBLIC_URL" ] ||
      printf -- '- Without a panel URL nothing is published yet: set ORBITA_PUBLIC_URL in %s, then: systemctl restart %s\n' "$ENV_FILE" "$SERVICE"
  else
    printf -- '- Point a TLS reverse proxy to 127.0.0.1:%s (panel) and 127.0.0.1:%s (subscriptions).\n' "$PANEL_PORT" "$SUB_PORT"
  fi
  if [ -n "$JOIN_MASTER" ]; then
    printf -- '- This panel has joined the cluster of %s. Manage all masters there.\n' "$JOIN_MASTER"
    printf -- '- There, set MASTER_ENDPOINTS=%s in %s,\n  so that nodes learn the address of this master.\n' "$ENDPOINTS" "$ENV_FILE"
    printf -- '- Users, nodes, settings and two-factor secrets were copied once. Later changes do not follow yet.\n'
  elif [ "$ROLE" = standby ]; then
    printf -- '- On the primary, set MASTER_ENDPOINTS=%s\n' "$ENDPOINTS"
    printf '  and ORBITA_MASTER_PRIORITY to a number below %s (the panel default is 100).\n' "$PRIORITY"
    printf -- '- Masters do not share users, nodes and settings yet, see deploy/ha/README.md.\n'
  fi
  printf -- '- Back up the cluster CA with "orbita backup".\n'
}

install_panel() {
  if [ -n "$JOIN_MASTER" ]; then
    [ ! -f "$ENV_FILE" ] || die "a panel is installed here already ($ENV_FILE); to join a cluster, remove it with \"orbita uninstall\" and erase its data"
    [ ! -f "$WITNESS_UNIT_FILE" ] || die "this server is a witness already"
    require_no_data
  fi
  if [ "$UPDATE" -eq 1 ]; then
    [ -f "$ENV_FILE" ] || die "no panel is installed here ($ENV_FILE is missing)"
    KEEP_CONFIG=1
  elif [ -f "$ENV_FILE" ] && [ "$RECONFIGURE" -eq 0 ]; then
    log "Found an existing configuration: $ENV_FILE"
    if ask_yes_no "Keep it and only update the program?" y; then KEEP_CONFIG=1; fi
  fi
  [ "$KEEP_CONFIG" -eq 1 ] || ask_panel_settings

  stage_panel
  # Before anything else is changed, because it can refuse to continue.
  if [ "$KEEP_CONFIG" -eq 0 ] && [ "$ROLE" = standby ] && [ -z "$JOIN_MASTER" ]; then seed_ca; fi
  install_panel_files
  if [ "$KEEP_CONFIG" -eq 0 ]; then
    [ "$NGINX" -eq 0 ] || setup_nginx "$SERVICE"
    [ -z "$JOIN_MASTER" ] || join_cluster
    write_config
  elif [ "$NGINX" = 1 ]; then
    warn "--nginx is ignored because the configuration was kept; use --reconfigure"
  fi
  start_panel
  if [ "$KEEP_CONFIG" -eq 1 ]; then
    log "Done. The configuration was kept. Run \"orbita\" for the management menu."
  else
    print_summary
  fi
}

# --- Witness -----------------------------------------------------------------------------

# install_witness installs the binary and a service that reports to the cluster, or updates both
# with --update. There is no panel, web UI or configuration on a witness.
install_witness() {
  if [ "$UPDATE" -eq 0 ]; then
    [ ! -f "$ENV_FILE" ] || die "a panel is installed here already; a witness needs a server of its own"
    [ ! -f "$WITNESS_UNIT_FILE" ] || die "this server is a witness already; use --update to update it"
    require_no_data
  fi
  if [ -f "$LOCAL_BIN" ]; then
    cp "$LOCAL_BIN" "$WORK_DIR/orbita-panel"
  else
    stage_binary orbita-panel || die "no orbita-panel in $LOCAL_BIN"
  fi
  deploy_file panel/orbita-witness.service "$WORK_DIR/orbita-witness.service"
  log "Installing files"
  install -d -m 0755 "$BIN_DIR"
  install -m 0755 "$WORK_DIR/orbita-panel" "$BIN_DIR/orbita-panel"
  [ "$UPDATE" -eq 1 ] || join_cluster
  install -m 0644 "$WORK_DIR/orbita-witness.service" "$WITNESS_UNIT_FILE"
  systemctl daemon-reload
  systemctl enable --quiet "$WITNESS_SERVICE"
  systemctl restart "$WITNESS_SERVICE" || die "the service did not start, see: journalctl -u $WITNESS_SERVICE"
  log "Done. The witness reports to the cluster; its log: journalctl -u $WITNESS_SERVICE"
}

# --- Delegated roles ---------------------------------------------------------------------

install_node() {
  ask MASTER_URL "Panel URL with its secret path, https://..." "" valid_panel_url
  ask JOIN_TOKEN "One-time join token (panel: Nodes, Add node)" "" valid_token
  ask_nginx
  local -a args=(--join "$JOIN_TOKEN" --master "${MASTER_URL%/}")
  if [ -n "$LOCAL_BIN" ]; then
    if [ -f "$LOCAL_BIN" ]; then
      cp "$LOCAL_BIN" "$WORK_DIR/orbita-agent"
    else
      stage_binary orbita-agent || die "no orbita-agent in $LOCAL_BIN"
    fi
    args+=(--agent-bin "$WORK_DIR/orbita-agent")
  else
    args+=(--agent-version "$VERSION")
  fi
  [ -z "$XRAY_VERSION" ] || args+=(--xray-version "$XRAY_VERSION")
  deploy_file node/install-node.sh "$WORK_DIR/install-node.sh"
  if [ "$NGINX" -eq 1 ]; then
    # Before the agent starts for the first time, so that it reports Nginx from the beginning.
    setup_nginx orbita-agent
    [ -f "$AGENT_ENV_FILE" ] || install -m 0600 /dev/null "$AGENT_ENV_FILE"
    set_env "$AGENT_ENV_FILE" ORBITA_NGINX_ENABLED true
  fi
  bash "$WORK_DIR/install-node.sh" "${args[@]}"
}

install_relay() {
  ask EXIT_HOST "Exit node to forward to (host name or IPv4 address)" "" valid_exit_host
  ask RELAY_PORTS "TCP ports to forward" 443,8443,9443 valid_port_list
  deploy_file wl-relay/install-relay.sh "$WORK_DIR/install-relay.sh"
  local -a args=(--exit-host "$EXIT_HOST" --ports "$RELAY_PORTS")
  local name=X86_64
  [ "$ARCH" = amd64 ] || name=AARCH64
  # The relay script refuses to run without a checksum, so ask now instead of failing later.
  if [ -n "$REALM_SHA256" ] || ! grep -Eq "^readonly REALM_SHA256_$name=\"[0-9a-f]{64}\"" "$WORK_DIR/install-relay.sh"; then
    [ "$INTERACTIVE" -eq 0 ] ||
      printf 'No realm checksum is pinned. Compute it on a trusted machine, see deploy/wl-relay/README.md.\n' >&2
    ask REALM_SHA256 "SHA-256 of the realm archive" "" valid_sha256
    args+=(--sha256 "$REALM_SHA256")
  fi
  bash "$WORK_DIR/install-relay.sh" "${args[@]}"
}

main() {
  parse_args "$@"
  check_system
  # Only a regular file can have a checkout around it. For "bash <(curl ...)" the source is
  # a pipe, and for "curl | bash" it is empty, where "." would pick up files from whatever
  # directory the operator happens to be in.
  if [ -f "${BASH_SOURCE[0]:-}" ]; then SCRIPT_DIR=$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd); fi
  open_terminal
  WORK_DIR=$(mktemp -d)
  trap 'rm -rf "$WORK_DIR"' EXIT
  if [ "$UPDATE" -eq 1 ]; then
    if [ ! -f "$ENV_FILE" ] && [ -f "$WITNESS_UNIT_FILE" ]; then install_witness; else install_panel; fi
    return
  fi
  choose_role
  case "$ROLE" in
    master|standby) install_panel ;;
    witness) install_witness ;;
    node) install_node ;;
    relay) install_relay ;;
  esac
}

# Everything runs from main, so that a download cut off halfway executes nothing.
main "$@"
