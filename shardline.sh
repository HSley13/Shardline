#!/bin/sh
# Shardline — one-command launcher for macOS and Linux.
#
#   curl -fsSL https://raw.githubusercontent.com/HSley13/shardline/main/shardline.sh | sh
#   ./shardline.sh [local|demo|live|join|stop] [--docker|--binary] [--offline]
#
# Docker mode runs every node in its own container; binary mode (used when
# Docker is not available) downloads one self-contained executable and runs
# the nodes as local processes. Nothing else is installed.
set -eu

REPO="HSley13/shardline"
VERSION="${SHARDLINE_VERSION:-latest}"  # pinned to the release tag when a release is cut
IMAGE="ghcr.io/hsley13/shardline"
PORT="${SHARDLINE_PORT:-7473}"
GRPC_PORT="${SHARDLINE_GRPC_PORT:-7474}"
HOME_DIR="${SHARDLINE_HOME:-$HOME/.shardline}"
# The live cluster. Empty until it is deployed.
LIVE_URL="${SHARDLINE_LIVE_URL:-https://shardline.hslay13.online}"

SRC_DIR=""   # repository checkout, when the script runs from one
case "$0" in
  *shardline.sh) d=$(cd "$(dirname "$0")" && pwd); [ -f "$d/go.mod" ] && SRC_DIR="$d" ;;
esac

# Every message is printed in English, then in Traditional Chinese (2nd argument).
say()  { printf '%s\n' "${1:-}"; [ -z "${2:-}" ] || printf '%s\n' "$2"; }
info() { printf '\033[1m==>\033[0m %s\n' "$1"; [ -z "${2:-}" ] || printf '    %s\n' "$2"; }
warn() { printf '\033[33mwarning:\033[0m %s\n' "$1" >&2; [ -z "${2:-}" ] || printf '         %s\n' "$2" >&2; }
die()  { printf '\033[31merror:\033[0m %s\n' "$1" >&2; [ -z "${2:-}" ] || printf '       %s\n' "$2" >&2; exit 1; }
# The command that stops everything, ready to copy: through "curl | sh" there
# is no script file to run again, so it is the one-line command itself.
stop_cmd() {
  case "$0" in
    *shardline.sh) printf '%s stop' "$0" ;;
    *) printf 'curl -fsSL https://raw.githubusercontent.com/%s/main/shardline.sh | sh -s -- stop' "$REPO" ;;
  esac
}
have() { command -v "$1" >/dev/null 2>&1; }

# ---------------------------------------------------------------------------
# Platform and mode
# ---------------------------------------------------------------------------

detect_platform() {
  case "$(uname -s)" in
    Darwin) OS=darwin ;;
    Linux) OS=linux ;;
    *) die "unsupported OS $(uname -s); on Windows use shardline.ps1" "不支援的作業系統 $(uname -s)；Windows 請使用 shardline.ps1" ;;
  esac
  case "$(uname -m)" in
    x86_64|amd64) ARCH=amd64 ;;
    arm64|aarch64) ARCH=arm64 ;;
    *) die "unsupported CPU $(uname -m)" "不支援的 CPU：$(uname -m)" ;;
  esac
}

compose() {
  if docker compose version >/dev/null 2>&1; then docker compose "$@"
  elif have docker-compose; then docker-compose "$@"
  else return 127
  fi
}

choose_mode() {
  if [ -n "${MODE:-}" ]; then return; fi
  if have docker && docker info >/dev/null 2>&1 && compose version >/dev/null 2>&1; then
    MODE=docker
  else
    MODE=binary
    if have docker; then info "Docker is installed but not running; using binary mode (no Docker needed)." "已安裝 Docker 但未執行；改用執行檔模式（不需要 Docker）。"; fi
  fi
}

resolve_version() {
  if [ "$VERSION" != latest ] || [ "${OFFLINE:-0}" = 1 ]; then return; fi
  # The /releases/latest page redirects to the newest tag; no API token needed.
  url=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest" 2>/dev/null || true)
  tag=${url##*/}
  case "$tag" in
    v*) VERSION=$tag ;;
    *) [ "$MODE" = docker ] || die "could not find a Shardline release to download (no network?). Try --offline from a checkout." "找不到可下載的 Shardline 版本（沒有網路？）。可在原始碼目錄中改用 --offline。" ;;
  esac
}

download() { # url dest
  curl -fL --progress-bar --retry 2 -o "$2.part" "$1" && mv "$2.part" "$2"
}

sha256() {
  if have sha256sum; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi
}

# ---------------------------------------------------------------------------
# Binary mode
# ---------------------------------------------------------------------------

BIN=""
ensure_binary() {
  name="shardline_${OS}_${ARCH}"
  # A checkout with built binaries (or the hand-in's dist/) needs no download;
  # if both a release build and a dev build exist, the newer one wins.
  if [ -n "$SRC_DIR" ]; then
    for cand in "$SRC_DIR/dist/$name" "$SRC_DIR/bin/shardline"; do
      if [ -f "$cand" ] && { [ -z "$BIN" ] || [ "$cand" -nt "$BIN" ]; }; then BIN=$cand; fi
    done
    if [ -n "$BIN" ]; then
      # An unzipped hand-in may lose the executable bit, and macOS quarantines
      # files that came from a downloaded zip.
      chmod +x "$BIN" 2>/dev/null || true
      if [ "$OS" = darwin ]; then xattr -d com.apple.quarantine "$BIN" 2>/dev/null || true; fi
      info "Using $BIN" "使用 $BIN"; return
    fi
  fi
  if [ "${OFFLINE:-0}" = 1 ]; then die "--offline needs dist/$name next to this script" "--offline 需要此腳本旁的 dist/${name}"; fi
  resolve_version
  dir="$HOME_DIR/$VERSION"
  BIN="$dir/shardline"
  if [ -x "$BIN" ]; then return; fi
  mkdir -p "$dir"
  base="https://github.com/$REPO/releases/download/$VERSION"
  info "Downloading Shardline $VERSION for $OS/${ARCH}…" "正在下載適用於 $OS/${ARCH} 的 Shardline ${VERSION}…"
  download "$base/$name" "$dir/$name" || die "download failed: $base/$name" "下載失敗：$base/${name}"
  download "$base/SHA256SUMS" "$dir/SHA256SUMS" || die "download failed: $base/SHA256SUMS" "下載失敗：$base/SHA256SUMS"
  want=$(grep " $name\$" "$dir/SHA256SUMS" | cut -d' ' -f1)
  got=$(sha256 "$dir/$name")
  [ -n "$want" ] && [ "$want" = "$got" ] || { rm -f "$dir/$name"; die "checksum mismatch for $name" "$name 的檢查碼不符"; }
  chmod +x "$dir/$name"
  # Downloaded files are quarantined by macOS Gatekeeper; this one was verified above.
  if [ "$OS" = darwin ]; then xattr -d com.apple.quarantine "$dir/$name" 2>/dev/null || true; fi
  mv "$dir/$name" "$BIN"
}

PIDFILE="$HOME_DIR/local.pid"
start_binary() {
  ensure_binary
  stop_binary quiet
  mkdir -p "$HOME_DIR/logs"
  results="$PWD/shardline-results/$(date +%Y%m%d-%H%M%S)"
  log="$HOME_DIR/logs/local.log"
  "$BIN" local --listen "127.0.0.1:$GRPC_PORT" --dashboard "127.0.0.1:$PORT" --results "$results" >"$log" 2>&1 &
  echo $! >"$PIDFILE"
  info "Cluster starting (coordinator, 4 workers, client) — logs: $log" "叢集啟動中（協調器、4 個工作節點、用戶端）— 日誌：${log}"
  info "Metrics (CSV): $results" "量測資料（CSV）：${results}"
}

stop_binary() {
  if [ -f "$PIDFILE" ]; then
    pid=$(cat "$PIDFILE")
    if kill -0 "$pid" 2>/dev/null; then
      kill -INT "$pid" 2>/dev/null || true
      i=0; while kill -0 "$pid" 2>/dev/null && [ $i -lt 50 ]; do sleep 0.1; i=$((i + 1)); done
      kill -9 "$pid" 2>/dev/null || true
      [ "${1:-}" = quiet ] || info "Stopped the local cluster." "已停止本機叢集。"
    fi
    rm -f "$PIDFILE"
  fi
}

# ---------------------------------------------------------------------------
# Docker mode
# ---------------------------------------------------------------------------

COMPOSE_FILE=""
ensure_compose_file() {
  if [ -n "$SRC_DIR" ] && [ -f "$SRC_DIR/docker-compose.yml" ]; then COMPOSE_FILE="$SRC_DIR/docker-compose.yml"; return; fi
  resolve_version
  mkdir -p "$HOME_DIR"
  COMPOSE_FILE="$HOME_DIR/docker-compose.yml"
  ref=$VERSION; [ "$ref" = latest ] && ref=main
  download "https://raw.githubusercontent.com/$REPO/$ref/docker-compose.yml" "$COMPOSE_FILE" || die "could not download docker-compose.yml" "無法下載 docker-compose.yml"
}

dc() { SHARDLINE_VERSION="${VERSION#v}" SHARDLINE_PORT="$PORT" SHARDLINE_GRPC_PORT="$GRPC_PORT" compose -f "$COMPOSE_FILE" "$@"; }

start_docker() {
  ensure_compose_file
  if [ "${OFFLINE:-0}" = 1 ]; then
    tarball="${SRC_DIR:-.}/shardline-image-$ARCH.tar"
    [ -f "$tarball" ] || die "--offline needs $tarball" "--offline 需要 ${tarball}"
    info "Loading image from ${tarball}…" "正在從 ${tarball} 載入映像檔…"; docker load -i "$tarball" >/dev/null
  else
    info "Pulling the Shardline image…" "正在下載 Shardline 映像檔…"
    if ! dc pull --quiet 2>/dev/null; then
      [ -n "$SRC_DIR" ] || die "could not pull $IMAGE:${VERSION#v}" "無法下載 $IMAGE:${VERSION#v}"
      info "Pull failed; building the image locally (a few minutes, once)…" "下載失敗；改在本機建置映像檔（只需一次，約數分鐘）…"
      dc build
    fi
  fi
  dc up -d --remove-orphans
  info "Cluster starting (coordinator, 4 workers, client) in Docker — logs: docker compose logs -f" "叢集在 Docker 中啟動（協調器、4 個工作節點、用戶端）— 日誌：docker compose logs -f"
}

stop_docker() {
  [ -n "$COMPOSE_FILE" ] || ensure_compose_file
  dc down --remove-orphans >/dev/null 2>&1 && info "Stopped the Docker cluster." "已停止 Docker 叢集。"
}

# ---------------------------------------------------------------------------
# Shared
# ---------------------------------------------------------------------------

show_log() {
  if [ "$MODE" = binary ] && [ -f "$HOME_DIR/logs/local.log" ]; then
    printf -- '--- last lines of %s ---\n' "$HOME_DIR/logs/local.log" >&2
    tail -n 30 "$HOME_DIR/logs/local.log" >&2
  fi
}

wait_ready() {
  url="http://127.0.0.1:$PORT/healthz"
  i=0
  while ! curl -fs --max-time 2 "$url" >/dev/null 2>&1; do
    if [ "$MODE" = binary ] && [ -f "$PIDFILE" ] && ! kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
      show_log; die "the cluster exited during startup (log above)" "叢集在啟動時結束（請看上方日誌）"
    fi
    i=$((i + 1))
    if [ $i -ge 120 ]; then show_log; die "the dashboard did not come up on port $PORT within 60 s (log above)" "儀表板未在 60 秒內於連接埠 $PORT 啟動（請看上方日誌）"; fi
    sleep 0.5
  done
}

open_url() {
  if [ -n "${SHARDLINE_NO_BROWSER:-}" ]; then :
  elif [ "$OS" = darwin ]; then open "$1" 2>/dev/null || true
  elif have xdg-open; then xdg-open "$1" >/dev/null 2>&1 || true
  fi
  info "Dashboard: $1" "儀表板：${1}"
}

ctl() {
  if [ "$MODE" = docker ]; then dc exec -T coordinator shardline ctl --coordinator localhost:7474 "$@"
  else "$BIN" ctl --coordinator "127.0.0.1:$GRPC_PORT" "$@"
  fi
}

run_local() {
  if [ "$MODE" = docker ]; then start_docker; else start_binary; fi
  wait_ready
  open_url "http://localhost:$PORT"
  say ""
  say "  Create an account on the dashboard, then use the Slow / Freeze / Crash / Heal buttons on any worker." \
      "  先在儀表板建立帳號，再對任一工作節點使用「減速 / 凍結 / 當機 / 復原」按鈕。"
  say ""
  say "  To stop everything, run:" "  若要停止全部，請執行："
  say "    $(stop_cmd)"
}

step() { # seconds message
  say ""
  printf '\033[1m[demo]\033[0m %s\n' "$2"
  [ -z "${3:-}" ] || printf '       %s\n' "$3"
  sleep "$1"
}

run_demo() {
  run_local
  say ""
  info "Scripted demo (about 2½ minutes). Watch the dashboard; Ctrl-C stops the narration only." "腳本示範（約 2 分半）。請看儀表板；Ctrl-C 只會停止旁白。"
  step 15 "1–2. Four workers joined (speeds 100/60/25/10); shards are 51/31/13/5 %. Steady state…" \
    "1–2. 四個工作節點已加入（速度 100/60/25/10）；分配比例為 51/31/13/5 %。穩定運作中…"
  ctl slow medium 3 >/dev/null
  step 25 "3. medium is now 3× slower. After 2 drift checks (~10 s) the coordinator re-shards it down." \
    "3. medium 現在慢了 3 倍。經過 2 次偏移檢查（約 10 秒）後，協調器會降低它的分配比例。"
  if [ "$MODE" = docker ]; then docker kill shardline-local-worker-slow-1 >/dev/null; else ctl crash slow >/dev/null; fi
  step 15 "4. slow crashed: its stream broke → SUSPECTED at once, chunk reassigned, DEAD after 10 s." \
    "4. slow 當機：連線中斷 → 立即判定為疑似故障，區塊重新指派，10 秒後判定為失效。"
  if [ "$MODE" = docker ]; then docker start shardline-local-worker-slow-1 >/dev/null; fi
  step 15 "5. slow restarts and rejoins → immediate re-shard back to four workers." \
    "5. slow 重新啟動並加入 → 立即重新分配回四個工作節點。"
  ctl freeze tiny >/dev/null
  step 15 "6. tiny is frozen (a hang): no heartbeats → SUSPECTED at 6 s, DEAD at 10 s." \
    "6. tiny 被凍結（停滯）：沒有心跳 → 6 秒時判定為疑似故障，10 秒時判定為失效。"
  ctl heal tiny >/dev/null; ctl heal medium >/dev/null
  step 25 "7. Both healed: tiny RECOVERS; medium's throughput is noticed and it gets its share back." \
    "7. 兩者都已復原：tiny 恢復；協調器注意到 medium 的吞吐量並歸還它的分配比例。"
  info "Demo finished. The cluster keeps running. To stop it, run:" "示範結束。叢集仍在執行；若要停止，請執行："
  say "    $(stop_cmd)"
}

run_live() {
  [ -n "$LIVE_URL" ] || die "no live cluster URL configured (set SHARDLINE_LIVE_URL)" "未設定線上叢集網址（請設定 SHARDLINE_LIVE_URL）"
  open_url "$LIVE_URL"
}


# run_join lends this computer to the live cluster: a worker that reaches the
# coordinator through the dashboard's address (a WebSocket over HTTPS), with
# the join code from the cluster's owner, and measures its own speed. It
# always runs as a local process, so it needs no Docker.
run_join() {
  [ -n "$LIVE_URL" ] || die "no live cluster URL configured (set SHARDLINE_LIVE_URL)" "未設定線上叢集網址（請設定 SHARDLINE_LIVE_URL）"
  ensure_binary
  code="${SHARDLINE_JOIN_CODE:-}"
  if [ -z "$code" ]; then
    printf '  Join code (from the cluster owner) / 加入代碼（向叢集擁有者索取）: '
    read -r code </dev/tty || code=""
  fi
  [ -n "$code" ] || die "a join code is needed to join the live cluster" "加入線上叢集需要加入代碼"
  id=$(od -An -tx1 -N2 /dev/urandom | tr -d ' \n')
  name="${SHARDLINE_WORKER_NAME:-guest-$id}"
  info "Joining $LIVE_URL as \"$name\": the first 2 s measure this computer's speed." "以「${name}」加入 ${LIVE_URL}：最初 2 秒會量測這台電腦的速度。"
  info "It appears on the dashboard as a real machine. Press Ctrl-C to leave." "它會以真實機器顯示在儀表板上。按 Ctrl-C 離開。"
  open_url "$LIVE_URL" || true
  # A Crash from the dashboard makes the worker exit with status 3; like the
  # cluster's own workers, it comes back 15 s later.
  while :; do
    rc=0
    JOIN_TOKEN="$code" "$BIN" worker --coordinator "$LIVE_URL" --name "$name" --speed auto \
      --host "$name ($OS $ARCH)" --crash-restart-delay 15s || rc=$?
    [ "$rc" -eq 3 ] || break
    info "$name was crashed from the dashboard; it rejoins in 15 s" "${name} 被儀表板設為當機；15 秒後重新加入"
  done
  [ "$rc" -eq 0 ] || [ "$rc" -eq 130 ] || die "the worker stopped (is the join code right?)" "工作節點已停止（加入代碼正確嗎？）"
}

run_stop() {
  stop_binary
  if have docker && docker info >/dev/null 2>&1; then stop_docker || true; fi
}

menu() {
  say ""
  say "  Shardline — adaptive distributed inference scheduler   ($MODE mode)" \
      "  Shardline — 自適應分散式推論排程器   （${MODE} 模式）"
  say ""
  say "  1) Run locally   — start a cluster on this machine and open the dashboard" \
      "     本機執行     — 在這台電腦上啟動叢集並開啟儀表板"
  say "  2) Demo          — like 1, then play the scenario: slowdown → crash → rejoin → hang → recovery" \
      "     示範         — 同 1，接著播放情境：減速 → 當機 → 重新加入 → 停滯 → 復原"
  say "  3) Live cluster  — open the dashboard of the cluster running on a Raspberry Pi 5" \
      "     線上叢集     — 開啟在 Raspberry Pi 5 上執行的叢集儀表板"
  say "  4) Stop          — stop everything this script started" \
      "     停止         — 停止此腳本啟動的所有程式"
  say "  5) Join          — lend this computer to the live cluster as a worker (needs a join code)" \
      "     加入         — 讓這台電腦以工作節點身分加入線上叢集（需要加入代碼）"
  say ""
  printf '  Choose / 請選擇 [1-5]: '
  read -r choice </dev/tty || choice=""
  case "$choice" in
    1) CMD="local" ;; 2) CMD="demo" ;; 3) CMD="live" ;; 4) CMD="stop" ;; 5) CMD="join" ;;
    *) die "no choice made" "未選擇任何項目" ;;
  esac
}

CMD=""
for arg in "$@"; do
  case "$arg" in
    local|demo|live|join|stop) CMD=$arg ;;
    --docker) MODE=docker ;;
    --binary) MODE=binary ;;
    --offline) OFFLINE=1 ;;
    -h|--help) sed -n '2,9p' "$0" | cut -c3-; exit 0 ;;
    *) die "unknown argument: $arg" "未知的參數：${arg}" ;;
  esac
done

detect_platform
have curl || die "curl is required" "需要 curl"
choose_mode
[ -n "$CMD" ] || menu
case "$CMD" in
  local) run_local ;;
  demo) run_demo ;;
  live) run_live ;;
  join) run_join ;;
  stop) run_stop ;;
esac
