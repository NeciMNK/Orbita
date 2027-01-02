#!/usr/bin/env bash
# Management menu of an Orbita master, installed by install.sh as /usr/local/bin/orbita.
#
#   orbita              open the menu
#   orbita <command>    run one action, see "orbita help"
#
# Data flow: actions call systemctl, journalctl and the panel binary, or edit
# /etc/orbita/panel.env and restart the panel. Updates are left to install.sh.
#
# Boundaries: it manages only the panel of this machine. Nodes and relays have their own
# services, and users or hosts are managed in the web UI.
set -euo pipefail
# Makes character ranges in patterns mean ASCII, whatever the locale of the server is.
export LC_ALL=C

readonly SERVICE=orbita-panel
readonly BIN_DIR=/usr/local/bin
readonly CONFIG_DIR=/etc/orbita
readonly ENV_FILE=$CONFIG_DIR/panel.env
readonly STATE_DIR=/var/lib/orbita
# With DynamicUser=yes, systemd keeps the data here and makes STATE_DIR a link to it.
readonly PRIVATE_STATE_DIR=/var/lib/private/orbita
readonly WEB_DIR=/srv/orbita
readonly BACKUP_DIR=/var/backups/orbita
readonly UNIT_FILE=/etc/systemd/system/orbita-panel.service
readonly AGENT_UNIT_FILE=/etc/systemd/system/orbita-agent.service
readonly INSTALLER_URL=https://raw.githubusercontent.com/NeciMNK/Orbita/main/deploy/install.sh

log() { printf '==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
Usage: orbita [command]

  menu              interactive menu (default)
  status            service state and health check
  start, stop, restart
  logs              follow the log, Ctrl+C to end
  reset-password    set or generate the admin password
  ports             change the panel and subscription ports
  cluster           show the masters of the cluster
  backup            save the configuration, state and keys
  update [options]  install the current release; options go to install.sh
  uninstall         remove the panel from this server
  help              show this help
EOF
}

# --- Helpers -----------------------------------------------------------------------------

require_config() { [ -f "$ENV_FILE" ] || die "$ENV_FILE is missing; is the panel installed?"; }

get_env() { # key, default; prints the active value in panel.env
  local value
  # The file is parsed and never sourced: its values are data, not shell code.
  value=$(awk -v key="$1=" 'index($0, key) == 1 { value = substr($0, length(key) + 1) } END { print value }' "$ENV_FILE")
  printf '%s' "${value:-$2}"
}

# set_env sets a key and uses the commented example line as its place, if there is one.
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

# panel_path prints the secret base path, which the panel keeps in its state and not in panel.env.
panel_path() {
  local data
  data=$(get_env ORBITA_DATA_DIR "$STATE_DIR")
  # A quote inside of a stored text is escaped, so no text can match.
  grep -o '"panel_base_path":"[A-Za-z0-9/_-]*"' "$data/state.json" 2>/dev/null | head -n 1 | cut -d '"' -f 4 || true
}

panel_port() {
  local address
  address=$(get_env PANEL_LISTEN_ADDR 127.0.0.1:8080)
  printf '%s' "${address##*:}"
}

check_health() {
  # Without --noproxy, a proxy variable in root's environment would answer instead.
  curl --fail --silent --noproxy '*' --max-time 3 "http://127.0.0.1:$(panel_port)/api/v1/health"
}

# restart_panel returns 1 if the panel does not answer afterwards. It is called in
# conditions, where "set -e" is off, so it checks each step itself.
restart_panel() {
  local attempt
  systemctl restart "$SERVICE" || return 1
  for attempt in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
    if check_health >/dev/null; then return 0; fi
    sleep 1
  done
  return 1
}

# apply_config activates an edited copy of panel.env. If the panel does not come up with it,
# the old file returns: a typing mistake must not leave the operator without a panel.
apply_config() { # edited file
  install -m 0600 "$ENV_FILE" "$ENV_FILE.previous"
  mv -f "$1" "$ENV_FILE"
  if restart_panel; then
    rm -f "$ENV_FILE.previous"
    return
  fi
  mv -f "$ENV_FILE.previous" "$ENV_FILE"
  restart_panel || warn "the panel does not run with the old settings either"
  die "the panel did not start with the new settings, so the old ones were restored; see: orbita logs"
}

draft_config() { # prints the path of an editable copy of panel.env
  # In the same directory, so that activating it is an atomic rename.
  install -m 0600 "$ENV_FILE" "$CONFIG_DIR/.panel.env.new"
  printf '%s' "$CONFIG_DIR/.panel.env.new"
}

# --- Actions -----------------------------------------------------------------------------

show_status() {
  local health
  # The exit code only tells that the service is stopped, which the output shows anyway.
  systemctl status "$SERVICE" --no-pager --lines=0 || true
  require_config
  # The only way back for an admin who has lost the address.
  printf '\nPanel path: %s/\n' "$(panel_path)"
  if health=$(check_health); then
    printf '\nHealth: OK %s\n' "$health"
  else
    printf '\nHealth: no answer on port %s\n' "$(panel_port)"
    return 1
  fi
}

start_service() {
  systemctl start "$SERVICE"
  log "Started"
}

stop_service() {
  systemctl stop "$SERVICE"
  log "Stopped"
}

restart_service() {
  require_config
  restart_panel || die "the panel does not answer, see: orbita logs"
  log "Restarted"
}

service_menu() {
  local choice
  printf '  1) Start\n  2) Restart\n  3) Stop\n'
  read -r -p "Choice: " choice || return 0
  case "$choice" in
    1) start_service ;;
    2) restart_service ;;
    3) stop_service ;;
    *) log "Nothing changed" ;;
  esac
}

show_logs() { journalctl -u "$SERVICE" -n 100 -f; }

reset_password() {
  local password="" repeated draft generated=0
  require_config
  if [ -t 0 ]; then
    read -r -s -p "New admin password (hidden) [Enter = generate]: " password || die "cancelled"
    printf '\n'
  fi
  if [ -z "$password" ]; then
    # Fixed input size: an endless source would end in a broken pipe and trip pipefail.
    password=$(head -c 512 /dev/urandom | tr -dc 'A-Za-z0-9' | cut -c 1-20)
    generated=1
  else
    # systemd and Docker disagree about quotes, backslashes and spaces in this file.
    [[ $password =~ ^[!-~]{12,128}$ && $password != *[\"\'\\]* ]] ||
      die "use 12 to 128 ASCII characters without spaces, quotes and backslashes"
    read -r -s -p "Repeat the password: " repeated || die "cancelled"
    printf '\n'
    [ "$password" = "$repeated" ] || die "the passwords differ"
  fi
  draft=$(draft_config)
  set_env "$draft" ORBITA_ADMIN_PASS "$password"
  apply_config "$draft"
  log "The password of \"$(get_env ORBITA_ADMIN_USER admin)\" was changed"
  [ "$generated" -eq 0 ] || printf '    New password: %s\n' "$password"
}

read_port() { # question, current port
  local port
  read -r -p "$1 [$2]: " port || die "cancelled"
  port=${port:-$2}
  # The unit runs the panel without the privilege to bind ports below 1024.
  [[ $port =~ ^[1-9][0-9]{3,4}$ ]] && [ "$port" -le 65535 ] || die "enter a port from 1024 to 65535"
  printf '%s' "$port"
}

change_ports() {
  local panel sub node new_panel new_sub draft
  require_config
  panel=$(get_env PANEL_LISTEN_ADDR 127.0.0.1:8080)
  sub=$(get_env SUB_LISTEN_ADDR 127.0.0.1:8081)
  node=$(get_env NODE_LISTEN_ADDR :8443)
  new_panel=$(read_port "Panel port" "${panel##*:}")
  new_sub=$(read_port "Subscription port" "${sub##*:}")
  [ "$new_panel" != "$new_sub" ] || die "the ports must differ"
  [ "$new_panel" != "${node##*:}" ] && [ "$new_sub" != "${node##*:}" ] || die "port ${node##*:} is used for nodes"
  if [ "$new_panel" = "${panel##*:}" ] && [ "$new_sub" = "${sub##*:}" ]; then
    log "Nothing changed"
    return
  fi
  draft=$(draft_config)
  # Only the port changes. The host part decides who can reach the panel.
  set_env "$draft" PANEL_LISTEN_ADDR "${panel%:*}:$new_panel"
  set_env "$draft" SUB_LISTEN_ADDR "${sub%:*}:$new_sub"
  apply_config "$draft"
  log "Panel port $new_panel, subscription port $new_sub. Adjust your reverse proxy and firewall."
}

cluster_status() {
  require_config
  # The panel binary reads the same variables as the service. They are exported in a
  # subshell and not passed as arguments, which every local user could read.
  (
    export ORBITA_DATA_DIR=$STATE_DIR
    while IFS= read -r line || [ -n "$line" ]; do
      if [[ $line =~ ^[A-Za-z_][A-Za-z0-9_]*= ]]; then export "${line?}"; fi
    done <"$ENV_FILE"
    exec "$BIN_DIR/orbita-panel" cluster status
  )
}

backup() {
  local data target item
  require_config
  data=$(get_env ORBITA_DATA_DIR "$STATE_DIR")
  target=$BACKUP_DIR/orbita-$(date +%Y%m%d-%H%M%S).tar.gz
  install -d -m 0700 "$BACKUP_DIR"
  local -a content=(-C "$(dirname "$CONFIG_DIR")" "$(basename "$CONFIG_DIR")")
  # "-C" also follows the link that systemd creates for the state directory. The panel
  # replaces these files in one step, so the archive is consistent while it runs.
  if [ -d "$data/pki" ]; then
    content+=(-C "$data" pki)
    for item in state.json cluster.json proxy.json certs; do
      if [ -e "$data/$item" ]; then content+=("$item"); fi
    done
  else
    warn "$data/pki does not exist, saving the configuration only"
  fi
  # The archive must never be readable for others, not even while it is written.
  (umask 077 && tar -czf "$target" "${content[@]}") || { rm -f "$target"; die "the backup failed"; }
  log "Saved $target"
  printf '    It contains passwords, the panel state and the private key of the cluster CA. Store a copy elsewhere, encrypted.\n'
}

update() { # options for install.sh
  local work status=0
  require_config
  backup
  work=$(mktemp -d)
  # The new installer knows which release is current and how to install it.
  curl --fail --silent --show-error --location --proto '=https' --retry 3 \
    --output "$work/install.sh" "$INSTALLER_URL" || { rm -rf "$work"; die "cannot download the installer"; }
  bash "$work/install.sh" --update --non-interactive "$@" || status=$?
  rm -rf "$work"
  [ "$status" -eq 0 ] || die "the update failed; the backup above contains the configuration"
}

uninstall() {
  local answer
  printf 'This stops the panel and removes its program files, web UI, service and this menu.\n'
  read -r -p 'Type "uninstall" to continue: ' answer || die "cancelled"
  [ "$answer" = uninstall ] || die "cancelled"
  # Asked separately: without the CA, every node has to join again.
  printf 'Configuration, panel state and cluster CA can stay for a later installation.\n'
  read -r -p 'Type "delete" to erase them too, or press Enter to keep them: ' answer || answer=""
  if [ "$answer" = delete ] && [ -f "$ENV_FILE" ]; then backup; fi

  systemctl disable --now "$SERVICE" 2>/dev/null || true
  rm -f "$UNIT_FILE" "$BIN_DIR/orbita-panel"
  systemctl daemon-reload
  rm -rf "$WEB_DIR/dist"
  rmdir "$WEB_DIR" 2>/dev/null || true
  # A node on the same machine still needs the agent.
  [ -e "$AGENT_UNIT_FILE" ] || rm -f "$BIN_DIR/orbita-agent"
  if [ "$answer" = delete ]; then
    rm -rf "$CONFIG_DIR" "$STATE_DIR" "$PRIVATE_STATE_DIR"
    log "Removed. The last backup is in $BACKUP_DIR."
  else
    log "Removed. $CONFIG_DIR and $STATE_DIR were kept."
  fi
  # Last, so that a failure above can be repeated. The shell keeps the open file.
  rm -f "$BIN_DIR/orbita"
}

# --- Menu --------------------------------------------------------------------------------

ACTION_STATUS=0

# run_action keeps the menu alive if an action fails or is ended with Ctrl+C. Call it as a
# plain command and read ACTION_STATUS: in "run_action x || ..." or "if run_action x", bash
# ignores "set -e" inside the action, which would then continue after a failed step.
run_action() {
  trap : INT
  set +e
  (set -e; "$@")
  ACTION_STATUS=$?
  set -e
  trap - INT
}

menu() {
  local choice state
  [ -t 0 ] || die "the menu needs a terminal; see: orbita help"
  while :; do
    state=$(systemctl is-active "$SERVICE" 2>/dev/null) || true
    cat <<EOF

Orbita management (panel: ${state:-unknown})

  1) Status & health
  2) Start / restart / stop
  3) Live logs
  4) Reset admin password
  5) Change panel / subscription ports
  6) Cluster status
  7) Back up CA & configuration
  8) Update Orbita
  9) Uninstall Orbita
  0) Exit

EOF
    read -r -p "Choice: " choice || exit 0
    case "$choice" in
      1) run_action show_status ;;
      2) run_action service_menu ;;
      3) run_action show_logs ;;
      4) run_action reset_password ;;
      5) run_action change_ports ;;
      6) run_action cluster_status ;;
      7) run_action backup ;;
      8) run_action update ;;
      9)
        run_action uninstall
        # After a successful removal there is nothing left to manage.
        [ "$ACTION_STATUS" -ne 0 ] || exit 0 ;;
      0) exit 0 ;;
      *) warn "unknown choice: $choice" ;;
    esac
  done
}

main() {
  local command=${1:-menu}
  [ $# -eq 0 ] || shift
  case "$command" in help|-h|--help) usage; exit 0 ;; esac
  # The configuration contains credentials and is readable for root only.
  [ "$(id -u)" -eq 0 ] || die "run this command as root, for example: sudo orbita $command"
  case "$command" in
    menu) menu ;;
    status) show_status ;;
    start) start_service ;;
    stop) stop_service ;;
    restart) restart_service ;;
    logs) show_logs ;;
    reset-password) reset_password ;;
    ports) change_ports ;;
    cluster) cluster_status ;;
    backup) backup ;;
    update) update "$@" ;;
    uninstall) uninstall ;;
    *) usage >&2; die "unknown command: $command" ;;
  esac
}

# Everything runs from main and ends with exit, because "update" and "uninstall" replace or
# remove this file while the shell is still reading it.
main "$@"
exit
