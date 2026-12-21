#!/usr/bin/env bash
# Salon 生产发布与自动回滚脚本。
# 执行顺序：
#   1. 记录当前运行中的全部 5 个镜像摘要至 .last-good-release.env（用于失败自动回滚）
#   2. 执行部署前 pg_dump 快照（写入 BACKUP_DIR，权限 0600，校验非空）
#   3. 拉取新镜像并在新镜像上执行 salon check 预检（已有运行实例时在替换边车之前检查）
#   4. 执行一次性的 salon migrate up
#   5. 如启用 --with-langfuse，先启动并等待 Langfuse 健康（失败则不切换 backend）
#   6. 替换边车容器并再次运行 salon check 确认全项通过
#   7. 滚动替换 backend -> 校验 /readyz -> 替换 admin/caddy -> 最终冒烟校验
#   8. 若任一替换或 /readyz 校验失败，从 .last-good-release.env 读取并回滚全部 5 个镜像摘要
#
# 用法：
#   deploy/deploy.sh [--env-file deploy/.env] [--manifest release-manifest.json] \
#                    [--backend-image <ref>] [--admin-image <ref>] \
#                    [--with-langfuse] [--skip-backup] [--dry-run]
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ENV_FILE="${ENV_FILE:-$SCRIPT_DIR/.env}"
BACKUP_DIR="${BACKUP_DIR:-$SCRIPT_DIR/backups}"
STATE_FILE="${STATE_FILE:-$SCRIPT_DIR/.last-good-release.env}"
SMOKE_TIMEOUT="${SMOKE_TIMEOUT:-60}"
WITH_LANGFUSE=0
SKIP_BACKUP=0
DRY_RUN=0
MANIFEST_FILE=""
NEW_BACKEND_IMAGE=""
NEW_ADMIN_IMAGE=""
NEW_ANALYSISEXEC_IMAGE=""
NEW_BROWSER_IMAGE=""
NEW_BROWSERPROXY_IMAGE=""

log() { printf '[deploy %s] %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*" >&2; }
die() { log "ERROR: $*"; exit 1; }

usage() {
  cat <<'EOF'
Usage: deploy/deploy.sh [options]
  --env-file <path>          Path to .env file (default: deploy/.env)
  --manifest <path>          Path to release-manifest.json with @sha256: digests
  --backend-image <ref>      Override SALON_BACKEND_IMAGE
  --admin-image <ref>        Override SALON_ADMIN_IMAGE
  --analysisexec-image <ref> Override SALON_ANALYSISEXEC_IMAGE
  --browser-image <ref>      Override SALON_BROWSER_IMAGE
  --browserproxy-image <ref> Override SALON_BROWSERPROXY_IMAGE
  --backup-dir <dir>         Directory for pre-deploy pg_dump snapshots (default: deploy/backups)
  --smoke-timeout <seconds>  Max seconds to wait for /readyz smoke check (default: 60)
  --with-langfuse            Include opt-in deploy/compose.langfuse.yml overlay
  --skip-backup              Skip pre-deploy pg_dump (not recommended in production)
  --dry-run                  Validate inputs and print actions without mutating containers
  -h, --help                 Show this help
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --env-file) ENV_FILE="${2:?missing --env-file value}"; shift 2 ;;
    --manifest) MANIFEST_FILE="${2:?missing --manifest value}"; shift 2 ;;
    --backend-image) NEW_BACKEND_IMAGE="${2:?missing --backend-image value}"; shift 2 ;;
    --admin-image) NEW_ADMIN_IMAGE="${2:?missing --admin-image value}"; shift 2 ;;
    --analysisexec-image) NEW_ANALYSISEXEC_IMAGE="${2:?missing --analysisexec-image value}"; shift 2 ;;
    --browser-image) NEW_BROWSER_IMAGE="${2:?missing --browser-image value}"; shift 2 ;;
    --browserproxy-image) NEW_BROWSERPROXY_IMAGE="${2:?missing --browserproxy-image value}"; shift 2 ;;
    --backup-dir) BACKUP_DIR="${2:?missing --backup-dir value}"; shift 2 ;;
    --smoke-timeout) SMOKE_TIMEOUT="${2:?missing --smoke-timeout value}"; shift 2 ;;
    --with-langfuse) WITH_LANGFUSE=1; shift ;;
    --skip-backup) SKIP_BACKUP=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) die "unknown argument: $1" ;;
  esac
done

[ -f "$ENV_FILE" ] || die "env file not found: $ENV_FILE (copy deploy/.env.example first)"

COMPOSE_FILES=(-f "$SCRIPT_DIR/compose.prod.yml")
if [ "$WITH_LANGFUSE" = "1" ]; then
  COMPOSE_FILES+=(-f "$SCRIPT_DIR/compose.langfuse.yml")
fi

compose() {
  docker compose --env-file "$ENV_FILE" "${COMPOSE_FILES[@]}" "$@"
}

# 读取 release-manifest.json 中的不可变镜像引用。
if [ -n "$MANIFEST_FILE" ]; then
  [ -f "$MANIFEST_FILE" ] || die "manifest not found: $MANIFEST_FILE"
  manifest_ref() {
    python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("images",{}).get(sys.argv[2],{}).get("ref",""))' "$MANIFEST_FILE" "$1"
  }
  [ -n "$NEW_BACKEND_IMAGE" ] || NEW_BACKEND_IMAGE="$(manifest_ref salon-backend)"
  [ -n "$NEW_ADMIN_IMAGE" ] || NEW_ADMIN_IMAGE="$(manifest_ref salon-admin)"
  [ -n "$NEW_ANALYSISEXEC_IMAGE" ] || NEW_ANALYSISEXEC_IMAGE="$(manifest_ref salon-analysisexec)"
  [ -n "$NEW_BROWSER_IMAGE" ] || NEW_BROWSER_IMAGE="$(manifest_ref salon-browser)"
  [ -n "$NEW_BROWSERPROXY_IMAGE" ] || NEW_BROWSERPROXY_IMAGE="$(manifest_ref salon-browserproxy)"
fi

# 安全读取 env 文件中的单个键值（避免 source 执行含空格或特殊字符的值）。
read_env_var_from() {
  local file=$1 key=$2 raw
  [ -f "$file" ] || return 0
  raw="$(grep -E "^[[:space:]]*${key}=" "$file" | tail -n 1 | cut -d= -f2- || true)"
  raw="${raw%$'\r'}"
  if [[ "$raw" == \"*\" && "$raw" == *\" ]]; then
    raw="${raw#\"}"
    raw="${raw%\"}"
  elif [[ "$raw" == \'*\' && "$raw" == *\' ]]; then
    raw="${raw#\'}"
    raw="${raw%\'}"
  fi
  printf '%s' "$raw"
}

read_env_var() {
  read_env_var_from "$ENV_FILE" "$1"
}

POSTGRES_USER="${POSTGRES_USER:-$(read_env_var POSTGRES_USER)}"
POSTGRES_USER="${POSTGRES_USER:-salon}"
POSTGRES_DB="${POSTGRES_DB:-$(read_env_var POSTGRES_DB)}"
POSTGRES_DB="${POSTGRES_DB:-salon}"
ENV_BACKEND_IMAGE="$(read_env_var SALON_BACKEND_IMAGE)"
ENV_ADMIN_IMAGE="$(read_env_var SALON_ADMIN_IMAGE)"
ENV_ANALYSISEXEC_IMAGE="$(read_env_var SALON_ANALYSISEXEC_IMAGE)"
ENV_BROWSER_IMAGE="$(read_env_var SALON_BROWSER_IMAGE)"
ENV_BROWSERPROXY_IMAGE="$(read_env_var SALON_BROWSERPROXY_IMAGE)"

# 获取当前正在运行的容器的不可变镜像摘要（优先 RepoDigests，退回到 Config.Image）。
running_image_digest() {
  local service=$1 cid img digest
  cid="$(compose ps -q "$service" 2>/dev/null | head -n 1 || true)"
  if [ -z "$cid" ]; then
    return 0
  fi
  img="$(docker inspect --format '{{.Image}}' "$cid" 2>/dev/null || true)"
  if [ -n "$img" ]; then
    digest="$(docker image inspect --format '{{if .RepoDigests}}{{index .RepoDigests 0}}{{end}}' "$img" 2>/dev/null || true)"
    if [ -n "$digest" ]; then
      printf '%s\n' "$digest"
      return 0
    fi
  fi
  docker inspect --format '{{.Config.Image}}' "$cid" 2>/dev/null || true
}

PREV_BACKEND_IMAGE="$(running_image_digest backend)"
PREV_ADMIN_IMAGE="$(running_image_digest admin)"
PREV_ANALYSISEXEC_IMAGE="$(running_image_digest analysisexec)"
PREV_BROWSER_IMAGE="$(running_image_digest browser)"
PREV_BROWSERPROXY_IMAGE="$(running_image_digest browserproxy)"

# 导出目标镜像覆盖（未传覆盖则沿用 .env 中的镜像引用）。
export SALON_BACKEND_IMAGE="${NEW_BACKEND_IMAGE:-${SALON_BACKEND_IMAGE:-${ENV_BACKEND_IMAGE:-ghcr.io/wzhlinhai/salon-backend:latest}}}"
export SALON_ADMIN_IMAGE="${NEW_ADMIN_IMAGE:-${SALON_ADMIN_IMAGE:-${ENV_ADMIN_IMAGE:-ghcr.io/wzhlinhai/salon-admin:latest}}}"
export SALON_ANALYSISEXEC_IMAGE="${NEW_ANALYSISEXEC_IMAGE:-${SALON_ANALYSISEXEC_IMAGE:-${ENV_ANALYSISEXEC_IMAGE:-ghcr.io/wzhlinhai/salon-analysisexec:latest}}}"
export SALON_BROWSER_IMAGE="${NEW_BROWSER_IMAGE:-${SALON_BROWSER_IMAGE:-${ENV_BROWSER_IMAGE:-ghcr.io/wzhlinhai/salon-browser:latest}}}"
export SALON_BROWSERPROXY_IMAGE="${NEW_BROWSERPROXY_IMAGE:-${SALON_BROWSERPROXY_IMAGE:-${ENV_BROWSERPROXY_IMAGE:-ghcr.io/wzhlinhai/salon-browserproxy:latest}}}"

log "Target backend image:      $SALON_BACKEND_IMAGE"
log "Target admin image:        $SALON_ADMIN_IMAGE"
log "Previous backend digest:   ${PREV_BACKEND_IMAGE:-<none>}"
log "Previous admin digest:     ${PREV_ADMIN_IMAGE:-<none>}"

# 先做 Compose 配置语法校验。
compose config --quiet

if [ "$DRY_RUN" = "1" ]; then
  log "Dry-run mode: compose config valid; skipping backup, migrate, and container swap."
  exit 0
fi

# 1. 记录上一个健康版本的全部 5 个不可变镜像摘要，供回滚使用。
if [ -n "$PREV_BACKEND_IMAGE" ]; then
  (
    umask 077
    {
      printf 'SALON_BACKEND_IMAGE=%q\n' "$PREV_BACKEND_IMAGE"
      [ -n "$PREV_ADMIN_IMAGE" ] && printf 'SALON_ADMIN_IMAGE=%q\n' "$PREV_ADMIN_IMAGE"
      [ -n "$PREV_ANALYSISEXEC_IMAGE" ] && printf 'SALON_ANALYSISEXEC_IMAGE=%q\n' "$PREV_ANALYSISEXEC_IMAGE"
      [ -n "$PREV_BROWSER_IMAGE" ] && printf 'SALON_BROWSER_IMAGE=%q\n' "$PREV_BROWSER_IMAGE"
      [ -n "$PREV_BROWSERPROXY_IMAGE" ] && printf 'SALON_BROWSERPROXY_IMAGE=%q\n' "$PREV_BROWSERPROXY_IMAGE"
    } > "$STATE_FILE"
  )
  chmod 0600 "$STATE_FILE"
fi

# 确保数据库处于运行与健康状态。
log "Ensuring postgres is up and healthy..."
compose up -d postgres
for _ in $(seq 1 30); do
  if compose exec -T postgres pg_isready -U "$POSTGRES_USER" -d "$POSTGRES_DB" >/dev/null 2>&1; then
    break
  fi
  sleep 2
done
compose exec -T postgres pg_isready -U "$POSTGRES_USER" -d "$POSTGRES_DB" >/dev/null 2>&1 \
  || die "postgres is not ready"

# 2. 部署前 pg_dump 快照（收紧目录与文件权限为 0700/0600）。
SNAPSHOT_PATH=""
if [ "$SKIP_BACKUP" != "1" ]; then
  mkdir -p -m 0700 "$BACKUP_DIR"
  ts="$(date -u +%Y%m%dT%H%M%SZ)"
  SNAPSHOT_PATH="$BACKUP_DIR/pre-deploy-${ts}.dump"
  log "Taking pre-deploy pg_dump snapshot -> $SNAPSHOT_PATH"
  (umask 077 && compose exec -T postgres pg_dump -Fc -U "$POSTGRES_USER" "$POSTGRES_DB" > "$SNAPSHOT_PATH")
  chmod 0600 "$SNAPSHOT_PATH"
  [ -s "$SNAPSHOT_PATH" ] || die "pre-deploy pg_dump produced an empty file: $SNAPSHOT_PATH"
  log "Snapshot complete ($(wc -c < "$SNAPSHOT_PATH") bytes)."
else
  log "WARNING: skipping pre-deploy pg_dump (--skip-backup)."
fi

# 3. 拉取新镜像。已有运行实例时不提前替换边车，等迁移前检查通过后再动边车。
log "Pulling target images..."
compose pull backend admin analysisexec browser browserproxy
if [ -z "$PREV_BACKEND_IMAGE" ]; then
  log "No previous backend running; starting sandbox sidecars before pre-migration check..."
  compose up -d analysisexec browserproxy browser
fi

# 4. 迁移前执行 salon check：拦截所有非迁移类配置/密钥/数据库错误。
log "Running pre-migration 'salon check' on new backend image..."
check_out=""
if ! check_out="$(compose run --rm --no-deps backend check 2>&1)"; then
  printf '%s\n' "$check_out" >&2
  # 仅当存在待执行 migrations 失败且无其它非迁移失败时才允许继续执行 migrate up。
  mig_fails="$(printf '%s\n' "$check_out" | grep '^\[FAIL\] migrations[[:space:]]' || true)"
  non_mig_fails="$(printf '%s\n' "$check_out" | grep '^\[FAIL\]' | grep -v '^\[FAIL\] migrations[[:space:]]' || true)"
  if [ -n "$non_mig_fails" ] || [ -z "$mig_fails" ]; then
    die "pre-migration 'salon check' failed on non-migration checks (or crashed without migration failure); aborting before DB migration."
  fi
  log "Only pending migrations detected by pre-migration check; proceeding to 'salon migrate up'."
else
  printf '%s\n' "$check_out" >&2
fi

# 5. 执行一次性数据库迁移（带 advisory lock，支持幂等与并发安全）。
log "Running 'salon migrate up'..."
compose run --rm migrate

# 若启用了 Langfuse overlay，先启动并等待健康；失败则不切换 backend 与边车。
wait_langfuse_healthy() {
  local deadline=$((SECONDS + SMOKE_TIMEOUT))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if compose exec -T langfuse-web wget -qO- http://127.0.0.1:3000/api/public/health >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  return 1
}

if [ "$WITH_LANGFUSE" = "1" ]; then
  log "Ensuring opt-in Langfuse overlay services are running before backend swap..."
  compose up -d langfuse-postgres langfuse-clickhouse langfuse-redis langfuse-minio langfuse-worker langfuse-web \
    || die "failed to start Langfuse overlay; aborting before swapping backend/sidecars."
  if ! wait_langfuse_healthy; then
    compose logs --tail=50 langfuse-web >&2 || true
    die "langfuse-web did not become healthy within ${SMOKE_TIMEOUT}s; aborting before swapping backend/sidecars."
  fi
fi

# 6. 迁移前检查（和可选 Langfuse 就绪）已通过，定义全量回滚函数后再替换边车与主服务。
load_last_good_images() {
  local rb_backend rb_admin rb_analysis rb_browser rb_proxy
  if [ -f "$STATE_FILE" ]; then
    rb_backend="$(read_env_var_from "$STATE_FILE" SALON_BACKEND_IMAGE)"
    rb_admin="$(read_env_var_from "$STATE_FILE" SALON_ADMIN_IMAGE)"
    rb_analysis="$(read_env_var_from "$STATE_FILE" SALON_ANALYSISEXEC_IMAGE)"
    rb_browser="$(read_env_var_from "$STATE_FILE" SALON_BROWSER_IMAGE)"
    rb_proxy="$(read_env_var_from "$STATE_FILE" SALON_BROWSERPROXY_IMAGE)"
  fi
  SALON_BACKEND_IMAGE="${rb_backend:-$PREV_BACKEND_IMAGE}"
  SALON_ADMIN_IMAGE="${rb_admin:-$PREV_ADMIN_IMAGE}"
  SALON_ANALYSISEXEC_IMAGE="${rb_analysis:-$PREV_ANALYSISEXEC_IMAGE}"
  SALON_BROWSER_IMAGE="${rb_browser:-$PREV_BROWSER_IMAGE}"
  SALON_BROWSERPROXY_IMAGE="${rb_proxy:-$PREV_BROWSERPROXY_IMAGE}"
  export SALON_BACKEND_IMAGE SALON_ADMIN_IMAGE SALON_ANALYSISEXEC_IMAGE SALON_BROWSER_IMAGE SALON_BROWSERPROXY_IMAGE
}

wait_readyz() {
  local deadline=$((SECONDS + SMOKE_TIMEOUT))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if compose exec -T backend /healthcheck 127.0.0.1:8080 /readyz >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  return 1
}

rollback() {
  local reason=$1
  log "DEPLOY FAILED ($reason) — initiating full automatic rollback!"
  load_last_good_images
  if [ -z "${SALON_BACKEND_IMAGE:-}" ]; then
    log "No previous backend image recorded in $STATE_FILE; cannot auto-rollback. Snapshot: ${SNAPSHOT_PATH:-none}"
    exit 1
  fi
  local sidecars=()
  [ -n "${SALON_ANALYSISEXEC_IMAGE:-}" ] && sidecars+=(analysisexec)
  [ -n "${SALON_BROWSERPROXY_IMAGE:-}" ] && sidecars+=(browserproxy)
  [ -n "${SALON_BROWSER_IMAGE:-}" ] && sidecars+=(browser)
  if [ "${#sidecars[@]}" -gt 0 ]; then
    log "Rolling back sidecars (${sidecars[*]})..."
    compose up -d --no-deps --force-recreate "${sidecars[@]}" || log "WARNING: sidecar rollback failed"
  fi
  log "Rolling back backend -> $SALON_BACKEND_IMAGE"
  compose up -d --no-deps --force-recreate backend
  if [ -n "${SALON_ADMIN_IMAGE:-}" ]; then
    log "Rolling back admin -> $SALON_ADMIN_IMAGE"
    compose up -d --no-deps --force-recreate admin
  fi
  if wait_readyz; then
    log "Rollback succeeded: previous release is healthy on /readyz."
  else
    log "CRITICAL: rollback /readyz check ALSO failed! Pre-deploy DB snapshot: ${SNAPSHOT_PATH:-none}"
  fi
  exit 1
}

# 更新沙箱边车并复验迁移后全量 salon check。
if [ -n "$PREV_BACKEND_IMAGE" ]; then
  log "Updating sandbox sidecars (analysisexec, browserproxy, browser)..."
  if ! compose up -d analysisexec browserproxy browser; then
    rollback "failed to update sandbox sidecars"
  fi
fi

log "Running post-migration 'salon check'..."
if ! compose run --rm --no-deps backend check; then
  rollback "post-migration 'salon check' failed"
fi

# 7. 替换 backend 并执行 /readyz 冒烟检查（单实例存在短暂停机窗口）。
log "Swapping backend container..."
if ! compose up -d --no-deps --force-recreate backend; then
  rollback "failed to recreate backend container"
fi

log "Waiting for backend /readyz smoke check (timeout: ${SMOKE_TIMEOUT}s)..."
if ! wait_readyz; then
  compose logs --tail=50 backend >&2 || true
  rollback "backend /readyz failed smoke check within ${SMOKE_TIMEOUT}s"
fi

# 8. 替换 admin 与 caddy，并验证前端与边缘代理存活。
log "Swapping admin and caddy containers..."
if ! compose up -d --no-deps admin caddy; then
  rollback "failed to update admin/caddy containers"
fi

if ! compose exec -T admin wget -qO- http://127.0.0.1:8080/healthz >/dev/null 2>&1; then
  rollback "admin /healthz smoke check failed"
fi

log "Deploy succeeded! Backend /readyz and admin /healthz are healthy."
if [ -n "$SNAPSHOT_PATH" ]; then
  log "Pre-deploy backup retained at: $SNAPSHOT_PATH"
fi
