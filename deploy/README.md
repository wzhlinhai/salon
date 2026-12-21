# Salon 生产部署与运维手册

本目录提供 Salon 的生产容器编排、TLS/SSE 反向代理、可选自托管 Langfuse 追踪叠加层、自动回滚发布脚本以及 Prometheus / OpenTelemetry 观测参考配置。

## 目录结构

| 文件 | 用途 |
| :--- | :--- |
| `compose.prod.yml` | 生产核心栈：`postgres:18-alpine`、`migrate`（一次性迁移）、`backend`（非 root 只读）、`admin`（静态 SPA）、`caddy`（TLS + SSE 零缓冲）、隔离沙箱 `analysisexec` / `browser` / `browserproxy` |
| `compose.langfuse.yml` | **严格可选**的自托管 Langfuse v3 叠加层（独立 Postgres/ClickHouse/Redis/MinIO，仅绑定 `127.0.0.1:3000`） |
| `Caddyfile` | 边缘 TLS 与反向代理配置（`/api/*` 设置 `flush_interval -1` 与 `X-Accel-Buffering: no`，封禁 `/metrics*`） |
| `.env.example` | 环境变量模板（含必填安全项与可选 Langfuse 配置段） |
| `deploy.sh` | 自动化发布脚本：`pg_dump` 快照 → `salon check` → `salon migrate up` → 滚动替换 → `/readyz` 冒烟校验 → 失败自动回滚 |
| `observability/prometheus.yml` | **仅供参考，需外部部署**：Prometheus 内部指标抓取示例（当前 `compose.prod.yml` 未包含 Prometheus，且 backend 仅监听容器内回环 `127.0.0.1:9090`） |
| `observability/otel-collector.yaml` | **仅供参考，需外部部署**：OpenTelemetry Collector OTLP/HTTP 转发示例（当前绑定回环且无法从宿主机直连 `langfuse-web`） |

---

## 1. 首次初始化

1. 复制环境模板并填写生产密钥：
   ```bash
   cp deploy/.env.example deploy/.env
   chmod 600 deploy/.env
   # 生成 JWT_SECRET（>=32 字节）与数据库强密码
   openssl rand -base64 48
   ```
   - 生成 `JWT_SECRET`（至少 32 字节且不得为占位值或低熵值）与数据库强密码。
   - **低权限运行角色（#731）**：初始化迁移后建议运行 `deploy/init-app-role.sql` 创建 `salon_runtime`（`NOSUPERUSER NOBYPASSRLS`），并在 `deploy/.env` 中设置 `APP_DATABASE_URL` 与 `DB_REQUIRE_NONPRIV=1`；`migrate` 服务仍使用超管 `MIGRATE_DATABASE_URL`。
   - **AI 价格护栏（#728）**：配置 `AI_API_KEY` 时必须同时配置 `AI_MODEL_PRICES`（主模型及任何覆盖模型），否则 `salon check` 与 `serve` 会直接失败。
   - **登录限流代理（#736）**：经 Caddy 反代时配置 `LOGIN_TRUSTED_PROXIES`（例如 Docker 内网 CIDR），否则登录限流会按 Caddy 容器 IP 聚合。
   - **严禁**在生产设置 `DEV_MODE=1`、`WECHAT_FAKE=1`、`GROUPBUY_FAKE_PLATFORMS` 或 `DEV_CLOCK_*`（后端启动和 `salon check` 会强制拦截）。

2. 执行迁移并初始化首家门店与老板账号：
   ```bash
   docker compose --env-file deploy/.env -f deploy/compose.prod.yml up -d postgres
   docker compose --env-file deploy/.env -f deploy/compose.prod.yml run --rm migrate
   docker compose --env-file deploy/.env -f deploy/compose.prod.yml run --rm --no-deps \
     -e BOOTSTRAP_PASSWORD='CHANGE_ME_OWNER_PASSWORD' backend \
     bootstrap -tenant 我的门店 -store 总店 -owner-name 王老板 -owner-number 001 -owner-account boss
   ```

3. 启动完整生产栈：
   ```bash
   docker compose --env-file deploy/.env -f deploy/compose.prod.yml up -d
   ```

---

## 2. 发布与自动回滚（有短暂停机窗口）

由于生产环境采用单 `backend` 实例并通过 `--force-recreate` 替换，发布过程中存在**短暂停机窗口**（秒级，优雅排空后重建容器）。推荐使用 CI 产出的 `release-manifest.json`（包含全部 5 个镜像的不可变 `@sha256:` 摘要）进行发布：

```bash
deploy/deploy.sh --env-file deploy/.env --manifest release-manifest.json
```

也可显式指定单个镜像摘要：

```bash
deploy/deploy.sh --env-file deploy/.env \
  --backend-image ghcr.io/wzhlinhai/salon-backend@sha256:... \
  --admin-image ghcr.io/wzhlinhai/salon-admin@sha256:...
```

发布流程：
1. 记录当前运行中全部 5 个容器的不可变摘要至 `deploy/.last-good-release.env`（权限 `0600`）。
2. 对核心数据库执行 `pg_dump -Fc` 快照并保存到 `deploy/backups/pre-deploy-<timestamp>.dump`（权限 `0600`）。
3. 拉取新镜像，并在替换边车之前于新镜像上执行 `salon check`（校验环境变量、`JWT_SECRET` 长度与占位/低熵拒绝、数据库连接、AI/OTLP/Langfuse 密钥配对与占位值拒绝、以及边车 socket；仅允许存在待执行迁移）。
4. 运行一次性 `salon migrate up`（由 `pg_advisory_lock` 保证并发安全）。
5. 若启用 `--with-langfuse`，先启动并等待 `langfuse-web` 健康；失败则中止发布，不切换 `backend` 或边车。
6. 更新边车容器（`analysisexec`、`browserproxy`、`browser`），再次运行 `salon check` 确认全项 `PASS`。
7. 重建 `backend`（短暂停机窗口）并轮询 `/readyz`（通过容器内 `/healthcheck` 探针），健康后再切换 `admin` 和 `caddy`。
8. 若更新边车、迁移后检查、容器替换或 `/readyz` 冒烟失败，脚本从 `.last-good-release.env` 读取并自动回滚全部 5 个镜像摘要，再复验 `/readyz`。

> **数据库迁移策略**：所有新迁移受 `scripts/check_migrations.py` Expand-Contract 策略保护（禁止未经 `-- allow-destructive` 声明的破坏性 DDL），确保老版本二进制可直接无损回滚。若需从部署前快照恢复：
> ```bash
> docker compose --env-file deploy/.env -f deploy/compose.prod.yml exec -T postgres \
>   pg_restore --clean --if-exists -U salon -d salon < deploy/backups/pre-deploy-<timestamp>.dump
> ```

---

## 3. 可选自托管 Langfuse 追踪（Opt-In）

> **资源与隐私警告**：
> - 自托管 Langfuse v3 会额外拉起 6 个容器（Web、Worker、ClickHouse、独立 Postgres、Redis、MinIO）。核心 8 个服务与 Langfuse 6 个服务的容器限额合计约 **10.3 GiB 内存、9.75 CPU**（核心约 5.06 GiB / 6.0 CPU，Langfuse 约 5.25 GiB / 3.75 CPU）。带 Langfuse 部署时的**最低建议配置为 12–16 GiB 内存、10 vCPU**，避免小内存主机触发 OOM 影响核心业务库。
> - Langfuse Web 仅绑定 `127.0.0.1:3000`，请通过 SSH 隧道（`ssh -L 3000:127.0.0.1:3000 user@host`）或内网零信任代理访问，**绝不公网暴露**，也**绝不指向 Langfuse Cloud**。
> - `AI_OTEL_CAPTURE_CONTENT` 默认保持 `off`（仅采集去标识后的调用拓扑、延迟与 token 指标，不落库正文）。

启用方式：
1. 在 `deploy/.env` 中补全 `LANGFUSE_*` 配置段（尤其是 64 位十六进制 `LANGFUSE_ENCRYPTION_KEY` 与 `LANGFUSE_PUBLIC_KEY`/`LANGFUSE_SECRET_KEY`）。
2. 叠加启动：
   ```bash
   docker compose --env-file deploy/.env \
     -f deploy/compose.prod.yml \
     -f deploy/compose.langfuse.yml up -d
   ```
   或随发布脚本一起部署：
   ```bash
   deploy/deploy.sh --env-file deploy/.env --manifest release-manifest.json --with-langfuse
   ```

---

## 4. 指标与日志观测

- **结构化 JSON 日志**：默认 `LOG_FORMAT=json`，自动注入 `trace_id` / `span_id` 与请求 `request_id`，不包含姓名、手机号或令牌。
- **内部 Prometheus 指标**：`METRICS_ADDR=127.0.0.1:9090` 仅在容器内独立回环端口暴露 `/metrics`（不会挂在公网 `:8080` 上，也未发布到宿主机，且 `Caddyfile` 对 `/metrics*` 返回 404）。`deploy/observability/prometheus.yml` 与 `deploy/observability/otel-collector.yaml` **仅供参考，需外部部署**（当前 `compose.prod.yml` 不包含 Prometheus / OTel Collector 服务）。
- **外部告警 Webhook**：配置 `ALERT_WEBHOOK_URL`（及可选 `ALERT_WEBHOOK_SECRET` 用于 HMAC-SHA256 `X-Salon-Signature` 验签）后，异常触发与恢复将发送零 PII 告警载荷。
