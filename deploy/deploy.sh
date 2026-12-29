#!/bin/sh
# Deploy a long-running Shardline cluster to one host over SSH (e.g. a Raspberry Pi).
#
#   deploy/deploy.sh <user@host> [command]
#
# Commands:
#   up        build for the host's CPU, copy, start (or update) the cluster   (default)
#   down      stop and remove the cluster's containers (results are kept)
#   restart   restart every container
#   status    containers and cluster state
#   start     begin a fresh run now (epoch 0, new results) — normally the dashboard's job
#   standby   stop running jobs until someone presses Start (e.g. before handing in)
#   logs      follow the logs (Ctrl-C to stop)
#   open      forward the dashboard to http://localhost:7473 on this machine
#   invite    print the invite code needed to create a dashboard account
#   join-code print the join code another computer needs to join over the web
#   token     print the admin token for shardline ctl (start, standby, faults)
#   tunnel    store a Cloudflare tunnel token (prompted) and run cloudflared with the cluster
#   join      run a worker on THIS machine that joins the cluster on the host (through
#             an SSH tunnel), with its real speed measured: a second, different machine
#
# Environment: SSH_OPTS (extra ssh options, e.g. "-p 2222 -i ~/.ssh/pi"),
#              REMOTE_DIR (on the host, relative to its home; default: shardline),
#              LOCAL_PORT (for open; default 7473), JOIN_PORT (for join; default 17474),
#              WORKER_NAME (for join; default laptop), WORKER_THREADS (for join; default 1).
# The host needs Docker with the compose plugin, usable without sudo.
# Remote commands are built here on purpose ($REMOTE_DIR expands locally).
# shellcheck disable=SC2029
set -eu

die() { printf '\033[31merror:\033[0m %s\n' "$*" >&2; exit 1; }
info() { printf '\033[1m==>\033[0m %s\n' "$*"; }

[ $# -ge 1 ] || { sed -n '2,24p' "$0" | cut -c3-; exit 2; }
HOST=$1
CMD=${2:-up}
REMOTE_DIR=${REMOTE_DIR:-shardline}
SSH_OPTS=${SSH_OPTS:-}
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(dirname "$HERE")

# SSH_OPTS is split into words on purpose.
# shellcheck disable=SC2086
on_host() { ssh $SSH_OPTS "$HOST" "$@"; }
in_dir() { on_host "cd $REMOTE_DIR && $*"; }

require_docker() {
  on_host 'docker compose version' >/dev/null 2>&1 || die "Docker with the compose plugin is not usable on $HOST.
  Install it there:  curl -fsSL https://get.docker.com | sh && sudo usermod -aG docker \$USER   (then log in again)"
}

host_arch() {
  case $(on_host uname -m) in
    aarch64|arm64) echo arm64 ;;
    x86_64|amd64) echo amd64 ;;
    armv7l|armv6l) die "$HOST runs a 32-bit OS; Shardline needs 64-bit (e.g. 64-bit Raspberry Pi OS)" ;;
    *) die "unsupported CPU on $HOST: $(on_host uname -m)" ;;
  esac
}

# set_env KEY VALUE: create or replace one line of the host's .env (value read from stdin
# when VALUE is "-", so secrets never appear in a command line).
set_env() {
  if [ "$2" = - ]; then
    in_dir "v=\$(cat) && { grep -v '^$1=' .env 2>/dev/null || true; printf '%s=%s\n' '$1' \"\$v\"; } > .env.new && mv .env.new .env && chmod 600 .env"
  else
    in_dir "{ grep -v '^$1=' .env 2>/dev/null || true; printf '%s=%s\n' '$1' '$2'; } > .env.new && mv .env.new .env && chmod 600 .env"
  fi
}

cmd_up() {
  command -v go >/dev/null || die "Go is needed on this machine to build the binary"
  require_docker
  arch=$(host_arch)
  stage=$(mktemp -d)
  trap 'rm -rf "$stage"' EXIT
  version=$(git -C "$ROOT" describe --tags --always --dirty 2>/dev/null || echo dev)
  info "Building shardline $version for linux/${arch}…"
  (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X main.version=$version" -o "$stage/shardline" ./cmd/shardline)
  cp "$HERE/Dockerfile" "$HERE/docker-compose.yml" "$HERE/docker-compose.cpu.yml" "$HERE/docker-compose.memory.yml" "$stage/"

  info "Copying to $HOST:~/${REMOTE_DIR}…"
  on_host "mkdir -p $REMOTE_DIR/results $REMOTE_DIR/data && rm -f $REMOTE_DIR/docker-compose.limits.yml"
  # macOS tar (bsdtar) would add Apple extended attributes that GNU tar on
  # the host warns about.
  set -- -C "$stage" -cf - .
  if tar --version 2>/dev/null | grep -q bsdtar; then set -- --no-mac-metadata --no-xattrs "$@"; fi
  # shellcheck disable=SC2086
  COPYFILE_DISABLE=1 tar "$@" | ssh $SSH_OPTS "$HOST" "tar -C $REMOTE_DIR -xf -"

  # First deploy: generate the admin token and the invite code. Later
  # deploys keep .env as it is.
  if ! in_dir 'grep -q "^ADMIN_TOKEN=" .env 2>/dev/null'; then
    token=$(od -An -tx1 -N16 /dev/urandom | tr -d ' \n')
    printf '%s' "$token" | set_env ADMIN_TOKEN -
    info "Generated an admin token for shardline ctl (see: deploy.sh $HOST token)"
  fi
  if ! in_dir 'grep -q "^INVITE_CODE=" .env 2>/dev/null'; then
    code=$(od -An -tx1 -N5 /dev/urandom | tr -d ' \n')
    printf '%s' "$code" | set_env INVITE_CODE -
    info "Generated an invite code for creating dashboard accounts (see: deploy.sh $HOST invite)"
  fi
  # The join code lets a computer join the cluster through the dashboard's
  # address (shardline.sh, option 5); all workers must present it.
  if ! in_dir 'grep -q "^JOIN_TOKEN=." .env 2>/dev/null'; then
    code=$(od -An -tx1 -N6 /dev/urandom | tr -d ' \n')
    printf '%s' "$code" | set_env JOIN_TOKEN -
    info "Generated a join code for adding computers over the web (see: deploy.sh $HOST join-code)"
  fi
  # Caps only where the host can enforce them.
  dinfo=$(on_host 'docker info 2>&1')
  files=docker-compose.yml
  if printf '%s' "$dinfo" | grep -qi 'no cpu cfs'; then
    info "Docker on $HOST cannot enforce CPU quotas; running without CPU caps"
  else
    files=$files:docker-compose.cpu.yml
  fi
  if printf '%s' "$dinfo" | grep -qi 'no memory limit'; then
    info "The kernel on $HOST has no memory cgroup; running without memory caps"
  else
    files=$files:docker-compose.memory.yml
  fi
  set_env COMPOSE_FILE "$files"

  info "Building the image and starting the cluster…"
  in_dir 'docker compose build --quiet && docker compose up -d --remove-orphans'
  wait_ready
  cmd_status
  cat <<EOF

Dashboard (on $HOST): http://127.0.0.1:7473
  view it from here:   $0 $HOST open
  public access:       point a Cloudflare tunnel at http://localhost:7473 on $HOST,
                       or run: $0 $HOST tunnel   (then use http://coordinator:7473 as the service)
EOF
}

wait_ready() {
  i=0
  until in_dir 'docker compose exec -T coordinator wget -qO /dev/null http://localhost:7473/healthz' >/dev/null 2>&1; do
    i=$((i + 1))
    [ $i -lt 60 ] || die "the coordinator did not come up; see: $0 $HOST logs"
    sleep 1
  done
}

cmd_status() {
  in_dir 'docker compose ps --format "table {{.Service}}\t{{.Status}}"'
  echo
  in_dir 'docker compose exec -T coordinator shardline ctl --coordinator localhost:7474 state' || true
}

# cmd_join runs a local worker against the host's coordinator. Its gRPC port
# only listens on the host itself, so the worker reaches it through SSH: no
# port is opened to the network, and only people who can log in to the host
# can add a machine.
cmd_join() {
  bin=${SHARDLINE_BIN:-$ROOT/bin/shardline}
  if [ ! -x "$bin" ]; then
    command -v go >/dev/null 2>&1 || die "no shardline binary at $bin, and Go is not installed to build it (set SHARDLINE_BIN)"
    info "Building shardline for this machine"
    make -C "$ROOT" build >/dev/null
  fi
  port=${JOIN_PORT:-17474}
  name=${WORKER_NAME:-laptop}
  # A neutral label instead of this machine's hostname, which the dashboard would show.
  label="$name ($(uname -s) $(uname -m))"
  token=$(in_dir 'sed -n "s/^JOIN_TOKEN=//p" .env' 2>/dev/null || true)

  info "Opening an SSH tunnel to the coordinator on $HOST"
  # shellcheck disable=SC2086
  ssh $SSH_OPTS -N -o ExitOnForwardFailure=yes -L "$port:127.0.0.1:7474" "$HOST" &
  tun=$!
  trap 'kill $tun 2>/dev/null || true' EXIT
  trap 'exit 130' INT TERM
  i=0
  while :; do
    kill -0 $tun 2>/dev/null || die "the SSH tunnel to $HOST failed (is port $port free? set JOIN_PORT)"
    if command -v nc >/dev/null 2>&1; then
      nc -z 127.0.0.1 "$port" 2>/dev/null && break
    elif [ $i -ge 3 ]; then
      break # no nc: give the tunnel a few seconds; the worker retries anyway
    fi
    i=$((i + 1))
    [ $i -lt 30 ] || die "the SSH tunnel did not open within 30 s"
    sleep 1
  done

  info "Joining as \"$name\": the first 2 s measure this machine's speed. Ctrl-C to leave."
  # A CRASH from the dashboard makes the worker exit with status 3; like the
  # containers, it then comes back after 15 s. Any other exit ends the loop.
  while :; do
    rc=0
    JOIN_TOKEN=$token "$bin" worker --coordinator "127.0.0.1:$port" --name "$name" --speed auto \
      --host "$label" --threads "${WORKER_THREADS:-1}" --crash-restart-delay 15s || rc=$?
    [ $rc -eq 3 ] || break
    info "$name was crashed from the dashboard; it rejoins in 15 s"
  done
}

case "$CMD" in
  up) cmd_up ;;
  join) cmd_join ;;
  down) require_docker; in_dir 'docker compose down --remove-orphans' ;;
  restart) require_docker; in_dir 'docker compose restart' ;;
  status) require_docker; cmd_status ;;
  start | standby)
    # ADMIN_TOKEN is already in the coordinator container's environment.
    in_dir "docker compose exec -T coordinator shardline ctl --coordinator localhost:7474 $CMD" ;;
  logs) in_dir 'docker compose logs -f --tail=50' ;;
  token) in_dir 'sed -n "s/^ADMIN_TOKEN=//p" .env' ;;
  invite) in_dir 'sed -n "s/^INVITE_CODE=//p" .env' ;;
  join-code) in_dir 'sed -n "s/^JOIN_TOKEN=//p" .env' ;;
  open)
    port=${LOCAL_PORT:-7473}
    info "Dashboard: http://localhost:$port   (Ctrl-C to stop forwarding)"
    case $(uname -s) in Darwin) (sleep 2 && open "http://localhost:$port") & ;; esac
    # shellcheck disable=SC2086
    ssh $SSH_OPTS -N -L "$port:127.0.0.1:7473" "$HOST"
    ;;
  tunnel)
    printf 'Cloudflare tunnel token (input hidden): '
    stty -echo 2>/dev/null || true
    read -r tok
    stty echo 2>/dev/null || true
    echo
    [ -n "$tok" ] || die "no token given"
    printf '%s' "$tok" | set_env TUNNEL_TOKEN -
    set_env COMPOSE_PROFILES tunnel
    in_dir 'docker compose up -d'
    info "cloudflared is running. In the Cloudflare dashboard, set the tunnel's public hostname service to http://coordinator:7473"
    ;;
  *) die "unknown command: $CMD (try: up, down, restart, status, start, standby, logs, open, invite, join-code, token, tunnel, join)" ;;
esac
