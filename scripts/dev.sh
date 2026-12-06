#!/usr/bin/env bash
# 本地开发环境：PostgreSQL 容器、后端、管理后台。
#
#   scripts/dev.sh up      启动全部（数据库已存在则沿用其数据）；首次启动时开店
#   scripts/dev.sh down    按 pid 停止后端和管理后台，停止数据库容器
#   scripts/dev.sh reset   删除数据库后重新 up（全新数据）
#   scripts/dev.sh reset --real   同 reset，再把本店在美管加存档里的基础资料（门店名、员工和账号、岗位、级别、项目和分类、卡种、
#                          顾客来源、顾客、储值卡、次卡）导入；存档用 MGJ_ARCHIVE 指定，默认主仓库旁 nice-salon/mgj-cli/data/readable.sqlite，
#                          不存在就在重建前报错退出。员工开发账号写到 .dev/real-accounts.json。
#   scripts/dev.sh reset --real --visits   再跑 python3 -m mgj visits：把存档近 6 个月的到店记录直接补进开发库（日期整体平移，见 scripts/mgj/README.md），失败则 reset 失败；
#                          只有和 --real 一起才认。彩排（带 DEV_CLOCK_START）和压测库不要加：平移后的历史会和彩排当天重叠。e2e 全量要先跑普通 reset，不要用 --real。
#   scripts/dev.sh status  显示各部分是否在运行
#   scripts/dev.sh mcp-up   起假 MCP 服务的隔离容器（见下）；mcp-down 停掉并删除它们
#   scripts/dev.sh analysis-up   起数据分析执行器的隔离容器（见下）；analysis-down 停掉并删除它
#
# 假 MCP 服务（验收 AI 接 MCP 用，只读、固定内容）：MCP_FAKE=on scripts/dev.sh up 时，up 先 mcp-up，再给后端设 AI_MCP_SERVERS 指向它；
# 默认不开，免得开发库里的真模型看到假工具。down 只在本 worktree 起过时才 mcp-down（mcp-up 写 .dev/mcp-<端口>/.up 作标记）；mcp-down 子命令照旧无条件清。mcp-up 和 mcp-down 只动 salon-mcp- 开头的容器、网络、卷和镜像。
# 隔离：假服务是 --network none（没有任何网络接口，连不到 DB 容器、宿主机和外网；--internal 网络在 Linux 上仍能经网桥地址连到宿主机上监听 0.0.0.0 的端口，所以不用），
# 只在命名卷 salon-mcp-sock-$MCP_PORT 里的 unix socket 上监听；转发容器在普通网络 salon-mcp-edge-$MCP_PORT 上，挂同一个卷，把 127.0.0.1:$MCP_PORT 转成对这个 socket 的连接。
# 卷只给这两个容器。两个容器都只读根文件系统、非 root、丢掉全部能力、限 CPU 和内存、不带任何环境变量。
# 假服务不出网。以后要出网的 MCP 服务：给它一个只放行白名单地址的出网代理容器，让该服务只经它出去（现在没有，也不预留开关）。
#
# 数据分析执行器（ADR-0016，cmd/analysisexec）：ANALYSIS_EXEC=on scripts/dev.sh up 时 up 先 analysis-up；默认不开。down 只在本 worktree 起过时才 analysis-down（写 .dev/analysis-<名字>/.up 作标记）。
# 容器 --network none、只读根文件系统、能力只留六个（见 ANALYSIS_SANDBOX 的注释）、限 CPU、内存和进程数、不带环境变量；执行器是 root，任务子进程是 65534；/work 是给任务用的 tmpfs。它只在命名卷 salon-analysis-sock-<名字> 里的 unix socket 上监听。
# 开发里后端是宿主机进程，要连得上 socket，所以这个命名卷用 local 驱动绑定到 .dev/analysis-<名字>/sock（目录和 socket 属宿主机当前用户，socket 0600；生产里卷只给后端容器，用 -socket-uid 交给后端的用户）。socket 路径：.dev/analysis-<名字>/sock/analysis.sock。
# ANALYSIS_EXEC=on 时 up 把这个 socket 路径作为 ANALYSIS_SOCKET 交给后端，员工对话才有 analyze_data 工具（#556）；没开执行器时后端没有这个工具。
# analysis-up 和 analysis-down 只动 salon-analysis- 开头的容器、卷和镜像。
#
# 环境变量：DEV_ANALYSIS_NAME（执行器实例名，默认 dev，决定容器、卷、镜像和目录名）、DEV_ANALYSIS_WALL（单个任务的墙钟期限，默认 60s）、ANALYSIS_EXEC（on 时 up 起执行器）、DEV_DB_PORT、DEV_BACKEND_ADDR、DEV_ADMIN_PORT、DEV_MCP_PORT（假 MCP 服务发布到本机的端口，默认 55780）、MCP_FAKE（on 时 up 起假 MCP 服务）、DEV_WAIT_SECONDS（每一步最多等多少秒，默认 60）、DEV_AI_KEY_FILE（见下）、
# DEV_ADMIN_MODE（默认 dev 起 nuxt dev；preview 先构建再起构建版，CI 的 e2e 用：页面不用现编译，也没有开发模式的错误遮罩挡住点击）。
# 开发时钟（营业日彩排用，见 scripts/mgj/README.md）：DEV_CLOCK_START（如 2026-09-19T09:00:00+08:00）和 DEV_CLOCK_SPEED（如 12）原样传给后端，
# 后端的业务"现在"就从 START 起按 SPEED 倍速走；up 总是给后端设 DEV_MODE=1（开发环境脚本，只有它允许时钟变量）。已有数据库换时钟：down 再 up。
# 首次开店时若设了 DEV_CLOCK_START，开店时间以它为基准，所以彩排库要带着变量 reset --real。
# 数据库容器名为 salon-dev-db-$DB_PORT，随 DEV_DB_PORT 变化。
#
# 进程的 pid 和日志在 .dev/ 下。停止进程只按 pid 文件里的进程组，不按名字匹配。
# 启动前拒绝接管其他进程占用的端口；健康检查同时确认记录的服务进程仍在运行。
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
STATE="$ROOT/.dev"
DB_PORT="${DEV_DB_PORT:-55432}"
DB_CONTAINER="salon-dev-db-$DB_PORT"
BACKEND_ADDR="${DEV_BACKEND_ADDR:-127.0.0.1:8080}"
ADMIN_PORT="${DEV_ADMIN_PORT:-3000}"
MCP_PORT="${DEV_MCP_PORT:-55780}"
MCP_SOCK="salon-mcp-sock-$MCP_PORT"
MCP_EDGE="salon-mcp-edge-$MCP_PORT"
MCP_APP="salon-mcp-app-$MCP_PORT"
MCP_FWD="salon-mcp-fwd-$MCP_PORT"
MCP_IMAGE="salon-mcp-fakemcp:$MCP_PORT"
MCP_DIR="$ROOT/.dev/mcp-$MCP_PORT"
ANALYSIS_NAME="${DEV_ANALYSIS_NAME:-dev}"
# 名字拼进容器名、卷名、镜像 tag 和 rm -rf 的目录：只允许小写字母、数字和连字符，最长 32。
if [[ ! "$ANALYSIS_NAME" =~ ^[a-z0-9][a-z0-9-]{0,31}$ ]]; then
  echo "DEV_ANALYSIS_NAME 只能是小写字母、数字和连字符，以字母或数字开头，最长 32 个字符：$ANALYSIS_NAME" >&2
  exit 2
fi
ANALYSIS_SOCK="salon-analysis-sock-$ANALYSIS_NAME"
ANALYSIS_APP="salon-analysis-app-$ANALYSIS_NAME"
ANALYSIS_IMAGE="salon-analysis:$ANALYSIS_NAME"
ANALYSIS_DIR="$ROOT/.dev/analysis-$ANALYSIS_NAME"
OWNER_ACCOUNT=boss
OWNER_PASSWORD=owner-password

export DATABASE_URL="postgres://postgres:dev@127.0.0.1:$DB_PORT/postgres?sslmode=disable"
# Go 装在用户目录时（见 backend/README），当前 shell 可能还没有它。
if ! command -v go >/dev/null && [ -x "$HOME/.local/go/bin/go" ]; then
  export PATH="$HOME/.local/go/bin:$PATH"
fi
WAIT_SECONDS="${DEV_WAIT_SECONDS:-60}"

# AI 对话：没设 AI_API_KEY 时，本机有 Command Code 的 key 文件（DEV_AI_KEY_FILE，默认 ~/.config/salon/commandcode.key）就读它，
# 接口地址和模型用 Command Code Provider API 的默认值（已设的不覆盖）。两者都没有时后端不启用 AI（CI 即如此）。
AI_KEY_FILE="${DEV_AI_KEY_FILE:-$HOME/.config/salon/commandcode.key}"
if [ -z "${AI_API_KEY:-}" ] && [ -s "$AI_KEY_FILE" ]; then
  AI_API_KEY="$(tr -d '\r\n' < "$AI_KEY_FILE")"
  export AI_API_KEY
  export AI_BASE_URL="${AI_BASE_URL:-https://api.commandcode.ai/provider/v1}"
  export AI_MODEL="${AI_MODEL:-deepseek/deepseek-v4.1-flash}"
fi

mkdir -p "$STATE"

log() { printf '%s\n' "$*" >&2; }

db_running() { [ "$(docker inspect -f '{{.State.Running}}' "$DB_CONTAINER" 2>/dev/null)" = "true" ]; }

wait_for() { # 描述 命令...
  local what=$1; shift
  for _ in $(seq 1 "$WAIT_SECONDS"); do
    check_wait_process "$what" || return 1
    if "$@" >/dev/null 2>&1; then
      check_wait_process "$what"
      return $?
    fi
    sleep 1
  done
  check_wait_process "$what" || return 1
  log "timed out waiting for $what"
  return 1
}

check_wait_process() {
  case "$1" in
    backend|admin)
      if ! proc_running "$1"; then
        log "$1 exited while waiting for readiness; last 20 log lines:"
        tail -n 20 "$STATE/$1.log" >&2
        return 1
      fi
      ;;
  esac
}

# Nuxt 的监听者可能是子进程；只接受 pid 文件所记录的进程组。
check_port() { # 名字 端口
  local name=$1 port=$2 listeners pids pid pgid expected=""
  if command -v ss >/dev/null; then
    if ! listeners=$(ss -H -ltnp "sport = :$port"); then
      log "$name: cannot check port $port: ss failed"
      return 1
    fi
    [ -n "$listeners" ] || return 0
    pids=$(printf '%s\n' "$listeners" | grep -oE 'pid=[0-9]+' | cut -d= -f2 || true)
    # 看不到占用者的行不能当作属于本服务（例如其他用户的监听进程）。
    if printf '%s\n' "$listeners" | grep -qv 'pid='; then pids=""; fi
  else
    pids=""
    # Linux（含 WSL）：没有 ss 时只判断端口占用，不猜测监听者归属。
    if ! awk -v port="$(printf '%04X' "$port")" \
      '$4 == "0A" && substr($2, length($2) - 4) == ":" port { found=1 }
       END { exit !found }' /proc/net/tcp /proc/net/tcp6; then
      return 0
    fi
    listeners="port $port is occupied (owner unavailable)"
  fi
  if proc_running "$name"; then
    if ! expected=$(cat "$STATE/$name.pid"); then
      log "$name: cannot check port $port: cannot read pid file"
      return 1
    fi
  fi
  if [ -n "$expected" ] && [ -n "$pids" ]; then
    for pid in $pids; do
      pgid=$(ps -o pgid= -p "$pid" | tr -d ' ' || true)
      [ "$pgid" = "$expected" ] || break
    done
    if [ "$pgid" = "$expected" ]; then return 0; fi
  fi
  log "$name port $port is occupied; stop the occupying process first:"
  log "$listeners"
  for pid in $pids; do
    ps -ww -p "$pid" -o pid=,args= >&2 || true
  done
  return 1
}

start_db() {
  if db_running; then return; fi
  if docker inspect "$DB_CONTAINER" >/dev/null 2>&1; then
    docker start "$DB_CONTAINER" >/dev/null
  else
    docker run -d --name "$DB_CONTAINER" -e POSTGRES_PASSWORD=dev -p "127.0.0.1:$DB_PORT:5432" postgres:18-alpine >/dev/null
  fi
  wait_for postgres docker exec "$DB_CONTAINER" pg_isready -U postgres
  # pg_isready 在初始化阶段的临时实例上也会成功；等到能执行查询为止。
  wait_for postgres docker exec "$DB_CONTAINER" psql -U postgres -c 'SELECT 1'
}

# 用进程组启动，down 时整组停止（npx nuxt 会派生子进程）。
start_proc() { # 名字 目录 端口 命令...
  local name=$1 dir=$2 port=$3; shift 3
  check_port "$name" "$port"
  if proc_running "$name"; then return; fi
  rm -f "$STATE/$name.pid"
  # setsid 可能先 fork，$! 拿到的不是真正的进程；由新会话里的 shell 自己写 pid 再 exec。
  # 整个后台列表都重定向，包含中间 shell，避免持有调用者的管道而阻止 EOF。
  ( (cd "$dir" && setsid bash -c 'echo $$ >"$0"; exec "$@"' "$STATE/$name.pid" "$@") \
    </dev/null >"$STATE/$name.log" 2>&1 &)
  wait_for "$name pid file" test -s "$STATE/$name.pid"
}

proc_running() {
  local pidfile="$STATE/$1.pid" stat
  [ -s "$pidfile" ] || return 1
  # 查询进程表不需要发信号的权限；僵尸进程已经退出，不能算健康。
  stat=$(ps -o stat= -p "$(cat "$pidfile")") || return 1
  [[ -n "$stat" && "$stat" != *Z* ]]
}

# 组长退出不代表子进程退出；僵尸进程不再算作运行中的组员。
group_running() {
  ps -eo pgid=,stat= | awk -v pgid="$1" \
    '$1 == pgid && $2 !~ /^Z/ { found=1 } END { exit !found }'
}

# 停止整个进程组，并等它真正退出，避免紧接着的 up 撞上还没释放的端口。
stop_proc() {
  local pidfile="$STATE/$1.pid" pid
  if [ -f "$pidfile" ]; then
    pid=$(cat "$pidfile")
    kill -- "-$pid" 2>/dev/null || kill "$pid" 2>/dev/null || true
    for _ in $(seq 1 20); do
      group_running "$pid" || break
      sleep 0.5
    done
    if group_running "$pid"; then
      kill -KILL -- "-$pid" 2>/dev/null || kill -KILL "$pid" 2>/dev/null || true
    fi
  fi
  rm -f "$pidfile"
}

# 假 MCP 服务的两个容器共用的隔离参数：只读根文件系统、非 root、丢掉全部能力、不能提权、限 CPU、内存和进程数；不传任何环境变量。
MCP_SANDBOX=(--read-only --user 65534:65534 --cap-drop ALL --security-opt no-new-privileges --cpus 0.5 --memory 64m --pids-limit 64)

# 起假 MCP 服务：先编译静态二进制再做镜像（不拉外部镜像），再起无网络的假服务和只发布 127.0.0.1 端口的转发容器。
mcp_up() {
  mcp_down
  mkdir -p "$MCP_DIR"
  touch "$MCP_DIR/.up" # 标记这个 worktree 起过假 MCP；down 只在有标记时才清，免得动到别的 worktree 的同名容器
  (cd "$ROOT/backend" && CGO_ENABLED=0 GOOS=linux go build -o "$MCP_DIR/fakemcp" ./cmd/fakemcp)
  cp "$ROOT/backend/cmd/fakemcp/Dockerfile" "$MCP_DIR/Dockerfile"
  mkdir -p "$MCP_DIR/sock"
  docker build -q -t "$MCP_IMAGE" "$MCP_DIR" >/dev/null
  docker network create "$MCP_EDGE" >/dev/null
  docker volume create "$MCP_SOCK" >/dev/null
  docker run -d --name "$MCP_APP" --network none -v "$MCP_SOCK:/sock" "${MCP_SANDBOX[@]}" "$MCP_IMAGE" -listen unix:/sock/mcp.sock >/dev/null
  docker run -d --name "$MCP_FWD" --network "$MCP_EDGE" -p "127.0.0.1:$MCP_PORT:8080" -v "$MCP_SOCK:/sock" "${MCP_SANDBOX[@]}" "$MCP_IMAGE" -forward :8080 -to unix:/sock/mcp.sock >/dev/null
  wait_for "fake mcp" curl --max-time 2 -sf "http://127.0.0.1:$MCP_PORT/healthz"
  log "mcp:     http://127.0.0.1:$MCP_PORT/mcp  (fake, read-only)"
}

# 停掉并删除假 MCP 服务的容器、网络、卷和镜像；没起就什么都不做。
mcp_down() {
  docker rm -f "$MCP_FWD" "$MCP_APP" >/dev/null 2>&1 || true
  docker network rm "$MCP_EDGE" >/dev/null 2>&1 || true
  docker volume rm "$MCP_SOCK" >/dev/null 2>&1 || true
  docker rmi "$MCP_IMAGE" >/dev/null 2>&1 || true
  rm -rf "$MCP_DIR"
}

# 数据分析执行器容器的隔离参数：只读根文件系统、不能提权、丢掉全部能力再加回六个、限 CPU、内存（含 /work 的 tmpfs）和进程数、共享内存只给 16 MB；不传任何环境变量。
# 执行器以 root 起，把每个任务的子进程切到 65534（执行器和任务分属两个用户，任务写不了 socket 目录、连不上 socket、碰不了执行器进程）。能力：
# SETUID、SETGID（切换任务用户并清空附加组）、KILL（杀 65534 的进程）、CHOWN（把任务目录交给 65534，把 socket 交给后端用户）、
# DAC_OVERRIDE、FOWNER（清理 65534 的文件，包括 /dev/shm 里带粘滞位的）。任务子进程切完用户就一个能力都没有。
# --restart unless-stopped：执行器清不干净、或发现 socket 被换就退出，由 Docker 拉起，次数不设上限（socket 路径在绑定的宿主机目录里，重启不变；
# 手动 docker stop / analysis-down 不会被拉起）。--sysctl 把容器私有 IPC 命名空间里的 SysV 共享内存、消息队列、信号量上限设成 0：
# 这些对象在进程被杀后还留在内核里，会成为任务之间的通道，而清它们需要 CAP_SYS_ADMIN，所以直接让任务建不出来。
ANALYSIS_SANDBOX=(--read-only --user 0:0 --cap-drop ALL --cap-add SETUID --cap-add SETGID --cap-add KILL --cap-add CHOWN --cap-add DAC_OVERRIDE --cap-add FOWNER
  --security-opt no-new-privileges --cpus 1 --memory 2g --memory-swap 2g --pids-limit 128 --shm-size 16m --restart unless-stopped
  --sysctl kernel.shmmax=0 --sysctl kernel.shmall=0 --sysctl kernel.msgmni=0 --sysctl "kernel.sem=0 0 0 0")

# 起数据分析执行器：先编译静态二进制再做镜像（基础镜像和 Python 包第一次要下载），再起无网络的容器。
analysis_up() {
  analysis_down
  mkdir -p "$ANALYSIS_DIR/sock"
  touch "$ANALYSIS_DIR/.up" # 标记这个 worktree 起过执行器；down 只在有标记时才清
  (cd "$ROOT/backend" && CGO_ENABLED=0 GOOS=linux go build -o "$ANALYSIS_DIR/analysisexec" ./cmd/analysisexec)
  cp "$ROOT/backend/cmd/analysisexec/Dockerfile" "$ROOT/backend/cmd/analysisexec/matplotlibrc" "$ANALYSIS_DIR/"
  docker build -q -t "$ANALYSIS_IMAGE" "$ANALYSIS_DIR" >/dev/null
  docker volume create --driver local --opt type=none --opt o=bind --opt "device=$ANALYSIS_DIR/sock" "$ANALYSIS_SOCK" >/dev/null
  docker run -d --name "$ANALYSIS_APP" --network none -v "$ANALYSIS_SOCK:/sock" \
    --tmpfs /work:rw,noexec,nosuid,size=256m,mode=0755 "${ANALYSIS_SANDBOX[@]}" \
    "$ANALYSIS_IMAGE" -listen unix:/sock/analysis.sock -socket-mode 0600 -socket-uid "$(id -u)" -socket-gid "$(id -g)" -wall "${DEV_ANALYSIS_WALL:-60s}" >/dev/null
  wait_for "analysis executor" curl --max-time 2 -sf --unix-socket "$ANALYSIS_DIR/sock/analysis.sock" http://analysis/healthz
  log "analysis: unix:$ANALYSIS_DIR/sock/analysis.sock  (sandboxed python executor)"
}

# 停掉并删除数据分析执行器的容器、卷和镜像；没起就什么都不做。
analysis_down() {
  docker rm -f "$ANALYSIS_APP" >/dev/null 2>&1 || true
  docker volume rm "$ANALYSIS_SOCK" >/dev/null 2>&1 || true
  docker rmi "$ANALYSIS_IMAGE" >/dev/null 2>&1 || true
  rm -rf "$ANALYSIS_DIR"
}

up() {
  local port_status=0
  check_port backend "${BACKEND_ADDR##*:}" || port_status=1
  check_port admin "$ADMIN_PORT" || port_status=1
  [ "$port_status" = "0" ] || return 1
  start_db
  local mcp_servers="" analysis_socket=""
  if [ "${ANALYSIS_EXEC:-}" = on ]; then analysis_up; analysis_socket="$ANALYSIS_DIR/sock/analysis.sock"; fi
  if [ "${MCP_FAKE:-}" = on ]; then
    mcp_up
    mcp_servers=$("$MCP_DIR/fakemcp" -print-config "http://127.0.0.1:$MCP_PORT/mcp")
  fi
  (cd "$ROOT/backend" && go build -o "$STATE/salon" ./cmd/salon)
  "$STATE/salon" migrate up
  local tenants
  tenants=$(docker exec "$DB_CONTAINER" psql -U postgres -tAc 'SELECT count(*) FROM tenants')
  if [ "$tenants" = "0" ]; then
    BOOTSTRAP_PASSWORD=$OWNER_PASSWORD "$STATE/salon" bootstrap -tenant 本店 -store 本店 \
      -owner-name 王老板 -owner-number 001 -owner-account "$OWNER_ACCOUNT" >/dev/null
    # 新开发环境从上月开店，让开发和端到端测试可以锁定已结束的月份。
    # 设了 DEV_CLOCK_START 时以它为"现在"，开店月份才早于彩排那天。
    docker exec "$DB_CONTAINER" psql -U postgres -v ON_ERROR_STOP=1 -c "UPDATE stores SET created_at = (date_trunc('month', coalesce(nullif('${DEV_CLOCK_START:-}', '')::timestamptz, now()) AT TIME ZONE 'Asia/Shanghai') - interval '1 month' + interval '14 days 12 hours') AT TIME ZONE 'Asia/Shanghai'"
  fi
  JWT_SECRET=dev-secret-dev-secret-dev-secret-0123 HTTP_ADDR=$BACKEND_ADDR \
    GROUPBUY_FAKE_PLATFORMS=meituan,douyin WECHAT_FAKE=1 PAYROLL_AUTO_LOCK=off \
    DEV_MODE=1 DEV_CLOCK_START="${DEV_CLOCK_START:-}" DEV_CLOCK_SPEED="${DEV_CLOCK_SPEED:-}" \
    AI_MCP_SERVERS="${mcp_servers:-${AI_MCP_SERVERS:-}}" ANALYSIS_SOCKET="${analysis_socket:-${ANALYSIS_SOCKET:-}}" \
    start_proc backend "$ROOT/backend" "${BACKEND_ADDR##*:}" "$STATE/salon" serve
  wait_for backend curl --max-time 2 -sf "http://$BACKEND_ADDR/healthz"
  if [ ! -d "$ROOT/admin/node_modules" ]; then (cd "$ROOT/admin" && npm install); fi
  if [ "${DEV_ADMIN_MODE:-dev}" = preview ]; then
    if ! proc_running admin; then
      log "admin:   building (log: $STATE/admin-build.log)"
      (cd "$ROOT/admin" && NUXT_PREVIEW_API_TARGET="http://$BACKEND_ADDR/api" npx nuxt build) >"$STATE/admin-build.log" 2>&1 \
        || { tail -n 30 "$STATE/admin-build.log" >&2; exit 1; }
    fi
    HOST=localhost PORT="$ADMIN_PORT" \
      start_proc admin "$ROOT/admin" "$ADMIN_PORT" node .output/server/index.mjs
  else
    NUXT_DEV_API_TARGET="http://$BACKEND_ADDR/api" \
      start_proc admin "$ROOT/admin" "$ADMIN_PORT" npx nuxt dev --host localhost --port "$ADMIN_PORT"
  fi
  wait_for admin curl --max-time 2 -sf "http://localhost:$ADMIN_PORT/"
  # e2e 测试从这里读取地址和老板账号（admin/e2e/env.ts）。
  printf '{"baseURL":"http://localhost:%s","owner":{"account":"%s","password":"%s"}}\n' \
    "$ADMIN_PORT" "$OWNER_ACCOUNT" "$OWNER_PASSWORD" >"$STATE/e2e.json"
  log "admin:   http://localhost:$ADMIN_PORT  (owner: $OWNER_ACCOUNT / $OWNER_PASSWORD)"
  log "backend: http://$BACKEND_ADDR  logs: $STATE/*.log"
}

down() {
  stop_proc admin
  stop_proc backend
  if db_running; then docker stop "$DB_CONTAINER" >/dev/null; fi
  if [ -e "$MCP_DIR/.up" ]; then mcp_down; fi
  if [ -e "$ANALYSIS_DIR/.up" ]; then analysis_down; fi
  log "stopped"
}

# 从存档导入本店基础资料；脚本只经后端 HTTP 业务操作写数据，输出只有条数。
real_import() {
  (cd "$ROOT/scripts" && python3 -m mgj real --api "http://$BACKEND_ADDR" \
    --account "$OWNER_ACCOUNT" --password "$OWNER_PASSWORD" \
    --out "$STATE/real" --accounts-out "$STATE/real-accounts.json")
}

# 把存档近 6 个月的到店记录直接补进开发库（#431，reset --real --visits 才调）；失败要让 reset 失败。
real_visits() {
  (cd "$ROOT/scripts" && python3 -m mgj visits --api "http://$BACKEND_ADDR" \
    --account "$OWNER_ACCOUNT" --password "$OWNER_PASSWORD" --container "$DB_CONTAINER")
}

reset() {
  local real=0 visits=0 arg
  for arg in "$@"; do
    case "$arg" in
      --real) real=1 ;;
      --visits) visits=1 ;;
      *) log "usage: scripts/dev.sh reset [--real [--visits]]"; exit 2 ;;
    esac
  done
  if [ "$visits" = 1 ] && [ "$real" != 1 ]; then log "--visits 只能和 --real 一起用：scripts/dev.sh reset --real --visits"; exit 2; fi
  # 存档找不到就在删库前报错，不退回假数据。
  if [ "$real" = 1 ]; then (cd "$ROOT/scripts" && python3 -m mgj real --check-archive); fi
  down
  docker rm -f "$DB_CONTAINER" >/dev/null 2>&1 || true
  up
  if [ "$real" = 1 ]; then real_import; fi
  if [ "$visits" = 1 ]; then real_visits; fi
}

status() {
  for p in backend admin; do
    if proc_running $p; then echo "$p: running (pid $(cat "$STATE/$p.pid"))"; else echo "$p: stopped"; fi
  done
  if db_running; then echo "db: running ($DB_CONTAINER, port $DB_PORT)"; else echo "db: stopped"; fi
}

case "${1:-}" in
  up) up ;;
  down) down ;;
  reset) shift; reset "$@" ;;
  status) status ;;
  mcp-up) mcp_up ;;
  mcp-down) mcp_down ;;
  analysis-up) analysis_up ;;
  analysis-down) analysis_down ;;
  *) log "usage: scripts/dev.sh up|down|reset [--real [--visits]]|status|mcp-up|mcp-down|analysis-up|analysis-down"; exit 2 ;;
esac
