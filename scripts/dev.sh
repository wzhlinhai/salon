#!/usr/bin/env bash
# 本地开发环境：PostgreSQL 容器、后端、管理后台。
#
#   scripts/dev.sh up      启动全部（数据库已存在则沿用其数据）；首次启动时开店
#   scripts/dev.sh down    按 pid 停止后端和管理后台，停止数据库容器
#   scripts/dev.sh reset   删除数据库后重新 up（全新数据）。数据库容器挂的是命名卷或本机目录时拒绝执行、什么都不动：
#                          本脚本自建的库只用匿名卷，手工挂命名卷的是要保留的真实数据。跑测试请用 DEV_DB_PORT 等换一套端口。
#   scripts/dev.sh reset --real   同 reset，再把本店在美管加存档里的基础资料（门店名、员工和账号、岗位、级别、项目和分类、卡种、
#                          顾客来源、顾客、储值卡、次卡）导入；存档用 MGJ_ARCHIVE 指定，默认主仓库旁 nice-salon/mgj-cli/data/readable.sqlite，
#                          不存在就在重建前报错退出。员工开发账号写到 .dev/real-accounts.json。
#   scripts/dev.sh reset --real --visits [--with-payments]   再跑 python3 -m mgj visits：把存档近 6 个月的到店记录直接补进开发库（日期整体平移，见 scripts/mgj/README.md），失败则 reset 失败；
#                          --visits 只有和 --real 一起才认，--with-payments 只有和 --visits 一起才认（额外补写模拟现场收款、客次、业绩和日结，不碰卡余额和卡流水）。彩排（带 DEV_CLOCK_START）和压测库不要加：平移后的历史会和彩排当天重叠。e2e 全量要先跑普通 reset，不要用 --real。
#   scripts/dev.sh status  显示各部分是否在运行
#   scripts/dev.sh mcp-up   起假 MCP 服务的隔离容器（见下）；mcp-down 停掉并删除它们
#   scripts/dev.sh analysis-up   起数据分析执行器的隔离容器（见下）；analysis-down 停掉并删除它
#   scripts/dev.sh browser-up    起 AI 浏览器的隔离容器、出站代理（和可选的假商家后台，见下）；browser-down 停掉并删除它们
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
# AI 浏览器（ADR-0017，#558，服务在 cmd/browser，出站代理 cmd/browserproxy，假商家后台 cmd/fakemerchant）：只有 browser-up 和 browser-down，BROWSER_FAKE_MERCHANT=on scripts/dev.sh up 时 up 先 browser-up（e2e 对假商家后台远程登录用，#559），把 socket 和登录页网址交给后端；不设时 up 不起它（已手动 browser-up 的，up 也会把 socket 传给后端）。down 只在有 .dev/browser-<名字>/.up 标记时才 browser-down。
# 三个容器：浏览器（Chromium 加 Playwright 的窄接口）、出站代理、假商家后台（只有 BROWSER_FAKE_MERCHANT=on 才起）。网络：
#   salon-browser-int-<名字>      --internal，且网桥不带 IPv4 地址（inhibit_ipv4：否则容器能经网桥地址连到宿主机上监听 0.0.0.0 的端口）；浏览器和代理在这里
#   salon-browser-egress-<名字>   普通网络，只有代理（和假商家后台）在这里
# 浏览器容器只接入内部网络，网络上只有代理；它只在 .dev/browser-<名字>/sock/browser.sock 上监听（bind mount，socket 0600，属宿主机当前用户，容器也以这个用户运行）。
# 浏览器容器：--read-only（Chromium 要写的 /tmp 是 tmpfs）、非 root、--cap-drop ALL、no-new-privileges、限 CPU、内存和进程数、不带 docker run 的环境变量（镜像只设 HOME=/tmp）。
# 代理和假商家后台是 scratch 镜像里的静态二进制，同样 --read-only、65534、--cap-drop ALL、限资源。代理放行的域名由 DEV_BROWSER_ALLOW（逗号分隔，默认空）给，
# 假商家后台起来时自动加上 merchant.test；假商家后台在出站网络上有两个别名 merchant.test（放行）和 other.test（不放行），页面在 http://merchant.test:8080/。
# 只读模式放行的非 GET 路径由 DEV_BROWSER_POST_ALLOW 给（假商家后台时默认 /api/query），写操作字样由 DEV_BROWSER_WRITE_WORDS 给（默认用服务里的内置列表）。
# browser-up 和 browser-down 只动 salon-browser- 开头的容器、网络和镜像。
#
# 环境变量：DEV_BROWSER_NAME（实例名，默认 dev，决定容器、网络、镜像和目录名，只允许小写字母、数字和连字符）、BROWSER_FAKE_MERCHANT、DEV_BROWSER_ALLOW、DEV_BROWSER_POST_ALLOW、DEV_BROWSER_WRITE_WORDS、DEV_BROWSER_MAX_SESSIONS（同时会话数上限，默认 4）、DEV_BROWSER_IDLE_SECONDS（会话闲置多久自动关，默认 600）、DEV_ANALYSIS_NAME（执行器实例名，默认 dev，决定容器、卷、镜像和目录名）、DEV_ANALYSIS_WALL（单个任务的墙钟期限，默认 60s）、ANALYSIS_EXEC（on 时 up 起执行器）、DEV_DB_PORT、DEV_BACKEND_ADDR、DEV_ADMIN_PORT、DEV_MCP_PORT（假 MCP 服务发布到本机的端口，默认 55780）、MCP_FAKE（on 时 up 起假 MCP 服务）、OTEL_JAEGER（on 时 up 起 Jaeger 并给后端设 OTLP 地址，见 jaeger_up）、DEV_JAEGER_UI_PORT、DEV_JAEGER_OTLP_PORT、DEV_JAEGER_IMAGE、DEV_WAIT_SECONDS（每一步最多等多少秒，默认 60）、DEV_AI_KEY_FILE（见下）、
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
BROWSER_NAME="${DEV_BROWSER_NAME:-dev}"
if [[ ! "$BROWSER_NAME" =~ ^[a-z0-9][a-z0-9-]{0,31}$ ]]; then
  echo "DEV_BROWSER_NAME 只能是小写字母、数字和连字符，以字母或数字开头，最长 32 个字符：$BROWSER_NAME" >&2
  exit 2
fi
BROWSER_INT="salon-browser-int-$BROWSER_NAME"
BROWSER_EGRESS="salon-browser-egress-$BROWSER_NAME"
BROWSER_APP="salon-browser-app-$BROWSER_NAME"
BROWSER_PROXY="salon-browser-proxy-$BROWSER_NAME"
BROWSER_MERCHANT="salon-browser-merchant-$BROWSER_NAME"
BROWSER_IMAGE="salon-browser:$BROWSER_NAME"
BROWSER_PROXY_IMAGE="salon-browser-proxy:$BROWSER_NAME"
BROWSER_MERCHANT_IMAGE="salon-browser-merchant:$BROWSER_NAME"
BROWSER_DIR="$ROOT/.dev/browser-$BROWSER_NAME"
# AI 追踪的本地看板（#619）：OTEL_JAEGER=on scripts/dev.sh up 起一个 Jaeger all-in-one 容器（内存存储、只发布 127.0.0.1 端口），
# 并给后端设 OTEL_EXPORTER_OTLP_ENDPOINT 指向它；不设时不起、后端也不导出。界面 http://127.0.0.1:$JAEGER_UI_PORT，服务名 salon-backend。
# 要在 span 里看到去标识后的提示词、回答和工具结果：再设 AI_OTEL_CAPTURE_CONTENT=on（默认关）。镜像可用 DEV_JAEGER_IMAGE 换。
JAEGER_UI_PORT="${DEV_JAEGER_UI_PORT:-16686}"
JAEGER_OTLP_PORT="${DEV_JAEGER_OTLP_PORT:-4318}"
JAEGER_IMAGE="${DEV_JAEGER_IMAGE:-jaegertracing/all-in-one:1.76.0}"
JAEGER_APP="salon-dev-jaeger-$JAEGER_UI_PORT"
JAEGER_DIR="$ROOT/.dev/jaeger-$JAEGER_UI_PORT"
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
  # 没配单价后端会拒绝启动。默认值与 deploy/.env.example 相同，只用于花费估算；换模型时一起设。
  export AI_MODEL_PRICES="${AI_MODEL_PRICES:-deepseek/deepseek-v4.1-flash=1,0.02,2}"
  # Command Code Provider API 要求带稳定的 CommandCode-Session-Id 请求头；已显式设置 AI_EXTRA_HEADERS 时不覆盖。
  if [ -z "${AI_EXTRA_HEADERS:-}" ]; then
    export AI_EXTRA_HEADERS='{"CommandCode-Session-Id":"salon-dev"}'
  fi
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

# 起 Jaeger（OTLP/HTTP 收 span，界面看 span 树）：只发布到 127.0.0.1；留标记文件，down 只在有标记时才删，免得动到别的 worktree 的同名容器。
jaeger_up() {
  jaeger_down
  mkdir -p "$JAEGER_DIR"
  touch "$JAEGER_DIR/.up"
  docker run -d --name "$JAEGER_APP" -e COLLECTOR_OTLP_ENABLED=true \
    -p "127.0.0.1:$JAEGER_UI_PORT:16686" -p "127.0.0.1:$JAEGER_OTLP_PORT:4318" "$JAEGER_IMAGE" >/dev/null
  wait_for jaeger curl --max-time 2 -sf "http://127.0.0.1:$JAEGER_UI_PORT/"
  log "jaeger:  http://127.0.0.1:$JAEGER_UI_PORT  (OTLP http://127.0.0.1:$JAEGER_OTLP_PORT)"
}

# 删掉 Jaeger 容器；没起就什么都不做。
jaeger_down() {
  docker rm -f "$JAEGER_APP" >/dev/null 2>&1 || true
  rm -rf "$JAEGER_DIR"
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

# AI 浏览器三个容器共用的隔离参数：只读根文件系统、不能提权、丢掉全部能力、限 CPU、内存和进程数；不传任何环境变量。
BROWSER_SANDBOX=(--read-only --cap-drop ALL --security-opt no-new-privileges)

# 起 AI 浏览器：编译代理和假商家后台的静态二进制再做镜像，浏览器镜像第一次构建要下载基础镜像、Alpine 的 Chromium 和 npm 包，慢。
browser_up() {
  browser_down
  mkdir -p "$BROWSER_DIR/build" "$BROWSER_DIR/proxy" "$BROWSER_DIR/merchant" "$BROWSER_DIR/sock"
  chmod 700 "$BROWSER_DIR/sock" # socket 所在目录只有当前用户进得去（socket 本身由服务设成 0600）
  touch "$BROWSER_DIR/.up" # 标记这个 worktree 起过浏览器；down 只在有标记时才清
  local allow="${DEV_BROWSER_ALLOW:-}" post_allow="${DEV_BROWSER_POST_ALLOW:-}" fake=0 proxy_flags=()
  if [ "${BROWSER_FAKE_MERCHANT:-}" = on ]; then
    fake=1
    # 假商家后台在私网里、监听 8080：只有开发时才放开这两项，代理默认只放 80/443、拒私网地址。
    proxy_flags=(-allow-private -http-ports 80,443,8080 -connect-ports 443,8080)
    allow="${allow:+$allow,}merchant.test"
    post_allow="${post_allow:-/api/query}"
  fi
  (cd "$ROOT/backend" && CGO_ENABLED=0 GOOS=linux go build -o "$BROWSER_DIR/proxy/browserproxy" ./cmd/browserproxy)
  cp "$ROOT/backend/cmd/browserproxy/Dockerfile" "$BROWSER_DIR/proxy/"
  cp "$ROOT/backend/cmd/browser/"{Dockerfile,package.json,package-lock.json,server.js} "$BROWSER_DIR/build/"
  docker build -q -t "$BROWSER_IMAGE" "$BROWSER_DIR/build" >/dev/null
  docker build -q -t "$BROWSER_PROXY_IMAGE" "$BROWSER_DIR/proxy" >/dev/null
  docker network create --internal --opt com.docker.network.bridge.inhibit_ipv4=true "$BROWSER_INT" >/dev/null
  docker network create "$BROWSER_EGRESS" >/dev/null
  # 代理先接内部网络创建，再接出站网络，最后启动：它是内部网络里唯一通向外面的地方。
  docker create --name "$BROWSER_PROXY" --network "$BROWSER_INT" --user 65534:65534 "${BROWSER_SANDBOX[@]}" --cpus 0.5 --memory 64m --pids-limit 64 \
    "$BROWSER_PROXY_IMAGE" -listen :3128 -allow "$allow" "${proxy_flags[@]}" >/dev/null
  docker network connect "$BROWSER_EGRESS" "$BROWSER_PROXY"
  docker start "$BROWSER_PROXY" >/dev/null
  if [ "$fake" = 1 ]; then
    (cd "$ROOT/backend" && CGO_ENABLED=0 GOOS=linux go build -o "$BROWSER_DIR/merchant/fakemerchant" ./cmd/fakemerchant)
    cp "$ROOT/backend/cmd/fakemerchant/Dockerfile" "$BROWSER_DIR/merchant/"
    docker build -q -t "$BROWSER_MERCHANT_IMAGE" "$BROWSER_DIR/merchant" >/dev/null
    docker run -d --name "$BROWSER_MERCHANT" --network "$BROWSER_EGRESS" --network-alias merchant.test --network-alias other.test --user 65534:65534 \
      "${BROWSER_SANDBOX[@]}" --cpus 0.25 --memory 32m --pids-limit 32 "$BROWSER_MERCHANT_IMAGE" -listen :8080 >/dev/null
  fi
  # --restart unless-stopped：Chromium 崩溃或被 OOM 杀掉时服务退出，由 Docker 拉起（browser-down 用 rm -f，照样清得掉）。
  docker run -d --name "$BROWSER_APP" --restart unless-stopped --network "$BROWSER_INT" --user "$(id -u):$(id -g)" -v "$BROWSER_DIR/sock:/sock" \
    --tmpfs /tmp:rw,noexec,nosuid,size=512m --shm-size 256m "${BROWSER_SANDBOX[@]}" --cpus 1 --memory 1g --memory-swap 1g --pids-limit 512 \
    "$BROWSER_IMAGE" --listen /sock/browser.sock --proxy "http://$BROWSER_PROXY:3128" --write-words "${DEV_BROWSER_WRITE_WORDS:-}" --post-allow "$post_allow" \
    --max-sessions "${DEV_BROWSER_MAX_SESSIONS:-4}" --idle-seconds "${DEV_BROWSER_IDLE_SECONDS:-600}" >/dev/null
  wait_for "browser service" curl --max-time 2 -sf --unix-socket "$BROWSER_DIR/sock/browser.sock" http://browser/healthz
  wait_for "browser proxy" docker exec "$BROWSER_PROXY" /browserproxy -probe 127.0.0.1:3128
  if [ "$fake" = 1 ]; then wait_for "fake merchant" docker exec "$BROWSER_PROXY" /browserproxy -probe merchant.test:8080; fi
  log "browser: unix:$BROWSER_DIR/sock/browser.sock  (sandboxed chromium; proxy allows: ${allow:-nothing})"
}

# 停掉并删除 AI 浏览器的容器、网络和镜像；没起就什么都不做。
browser_down() {
  docker rm -f "$BROWSER_APP" "$BROWSER_PROXY" "$BROWSER_MERCHANT" >/dev/null 2>&1 || true
  docker network rm "$BROWSER_INT" "$BROWSER_EGRESS" >/dev/null 2>&1 || true
  docker rmi "$BROWSER_IMAGE" "$BROWSER_PROXY_IMAGE" "$BROWSER_MERCHANT_IMAGE" >/dev/null 2>&1 || true
  rm -rf "$BROWSER_DIR"
}

up() {
  local port_status=0
  check_port backend "${BACKEND_ADDR##*:}" || port_status=1
  check_port admin "$ADMIN_PORT" || port_status=1
  [ "$port_status" = "0" ] || return 1
  start_db
  local mcp_servers="" analysis_socket=""
  if [ "${ANALYSIS_EXEC:-}" = on ]; then analysis_up; analysis_socket="$ANALYSIS_DIR/sock/analysis.sock"; fi
  if [ "${BROWSER_FAKE_MERCHANT:-}" = on ]; then browser_up; fi
  local otlp_endpoint=""
  if [ "${OTEL_JAEGER:-}" = on ]; then jaeger_up; otlp_endpoint="http://127.0.0.1:$JAEGER_OTLP_PORT"; fi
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
  # 浏览器服务（browser-up）起着时，把 socket 和开发用的固定密钥传给后端，「设置 → 连接商家后台」才可用；假商家后台起着时登录页指向它。
  local browser_socket="" platform_login_url=""
  if [ -S "$BROWSER_DIR/sock/browser.sock" ]; then
    browser_socket="$BROWSER_DIR/sock/browser.sock"
    if [ -x "$BROWSER_DIR/merchant/fakemerchant" ]; then platform_login_url="http://merchant.test:8080/login"; fi
  fi
  # 登录按来源地址限流，默认每分钟 60 次；e2e 全部从本机登录，会被挡成 429，所以本地放宽。账号锁定不受影响。
  JWT_SECRET=dev-secret-dev-secret-dev-secret-0123 HTTP_ADDR=$BACKEND_ADDR \
    BROWSER_SOCKET="$browser_socket" PLATFORM_CONN_KEY="${PLATFORM_CONN_KEY:-ZGV2LW9ubHktcGxhdGZvcm0tY29ubi1rZXktMDEyMzQ=}" \
    PLATFORM_LOGIN_URL_MEITUAN="$platform_login_url" PLATFORM_LOGIN_URL_DIANPING="$platform_login_url" \
    GROUPBUY_FAKE_PLATFORMS=meituan,douyin WECHAT_FAKE=1 PAYROLL_AUTO_LOCK=off DAY_AUTO_SEAL=off \
    LOGIN_RATE_LIMIT_MAX="${LOGIN_RATE_LIMIT_MAX:-6000}" \
    DEV_MODE=1 DEV_CLOCK_START="${DEV_CLOCK_START:-}" DEV_CLOCK_SPEED="${DEV_CLOCK_SPEED:-}" \
    OTEL_EXPORTER_OTLP_ENDPOINT="${otlp_endpoint:-${OTEL_EXPORTER_OTLP_ENDPOINT:-}}" \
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
  if [ -e "$BROWSER_DIR/.up" ]; then browser_down; fi
  if [ -e "$JAEGER_DIR/.up" ]; then jaeger_down; fi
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
  local extra=()
  if [ "${1:-0}" = 1 ]; then extra=(--with-payments); fi
  (cd "$ROOT/scripts" && python3 -m mgj visits --api "http://$BACKEND_ADDR" \
    --account "$OWNER_ACCOUNT" --password "$OWNER_PASSWORD" --container "$DB_CONTAINER" "${extra[@]}")
}

# 只有匿名卷（64 位十六进制名）的库才是本脚本自建、可以随时重来的；读不到挂载信息也按要保留处理。
refuse_kept_db() {
  local names mounts line
  names=$(docker ps -a --format '{{.Names}}') || { log "reset 已停止：连不上 docker，无法确认 $DB_CONTAINER 里是不是要保留的数据"; exit 1; }
  if ! grep -qxF "$DB_CONTAINER" <<<"$names"; then return; fi
  mounts=$(docker inspect -f '{{range .Mounts}}{{.Type}} {{.Name}} {{.Source}}{{println}}{{end}}' "$DB_CONTAINER") || { log "reset 已停止：读不到 $DB_CONTAINER 的数据卷"; exit 1; }
  while IFS= read -r line; do
    if [ -z "$line" ] || [[ "$line" =~ ^volume\ [0-9a-f]{64}\  ]]; then continue; fi
    log "reset 已拒绝：$DB_CONTAINER（端口 $DB_PORT）挂的是要保留的数据：$line"
    log "跑测试请换端口：DEV_DB_PORT=55542 DEV_BACKEND_ADDR=127.0.0.1:8190 DEV_ADMIN_PORT=3097 scripts/dev.sh reset"
    exit 1
  done <<<"$mounts"
}

reset() {
  local real=0 visits=0 with_payments=0 arg
  for arg in "$@"; do
    case "$arg" in
      --real) real=1 ;;
      --visits) visits=1 ;;
      --with-payments) with_payments=1 ;;
      *) log "usage: scripts/dev.sh reset [--real [--visits [--with-payments]]]"; exit 2 ;;
    esac
  done
  if [ "$visits" = 1 ] && [ "$real" != 1 ]; then log "--visits 只能和 --real 一起用：scripts/dev.sh reset --real --visits"; exit 2; fi
  if [ "$with_payments" = 1 ] && [ "$visits" != 1 ]; then log "--with-payments 只能和 --visits 一起用：scripts/dev.sh reset --real --visits --with-payments"; exit 2; fi
  refuse_kept_db
  # 存档找不到就在删库前报错，不退回假数据。
  if [ "$real" = 1 ]; then (cd "$ROOT/scripts" && python3 -m mgj real --check-archive); fi
  down
  docker rm -f "$DB_CONTAINER" >/dev/null 2>&1 || true
  up
  if [ "$real" = 1 ]; then real_import; fi
  if [ "$visits" = 1 ]; then real_visits "$with_payments"; fi
}

status() {
  for p in backend admin; do
    if proc_running $p; then echo "$p: running (pid $(cat "$STATE/$p.pid"))"; else echo "$p: stopped"; fi
  done
  if db_running; then echo "db: running ($DB_CONTAINER, port $DB_PORT)"; else echo "db: stopped"; fi
  if [ -e "$JAEGER_DIR/.up" ]; then
    if [ "$(docker inspect -f '{{.State.Running}}' "$JAEGER_APP" 2>/dev/null)" = "true" ]; then echo "jaeger: running (http://127.0.0.1:$JAEGER_UI_PORT)"; else echo "jaeger: stopped"; fi
  fi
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
  browser-up) browser_up ;;
  browser-down) browser_down ;;
  jaeger-up) jaeger_up ;;
  jaeger-down) jaeger_down ;;
  *) log "usage: scripts/dev.sh up|down|reset [--real [--visits [--with-payments]]]|status|mcp-up|mcp-down|analysis-up|analysis-down|browser-up|browser-down|jaeger-up|jaeger-down"; exit 2 ;;
esac
