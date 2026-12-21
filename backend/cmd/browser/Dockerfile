# AI 浏览器服务的镜像（ADR-0017）：Alpine 加系统的 chromium-headless-shell 和 Node，playwright-core 只当驱动用（不下载它自带的浏览器）。
# 构建目录就是本目录（见 scripts/dev.sh 的 browser-up 和 internal/browser/sandbox_test.go）。
# 非 root、只读根文件系统、能力、资源限制、tmpfs 和网络由 docker run 参数给，不写在这里。
# 基础镜像按 tag 加 digest 固定；Chromium 和 Node 的版本随 Alpine 包源（固定的 Alpine 版本里的包），playwright-core 在 package-lock.json 里固定。
FROM node:24-alpine@sha256:c20202e30389495313c0525dea9595a486ff2b09dda6bdf40bf95706e2498a54 AS deps
WORKDIR /app
COPY package.json package-lock.json ./
RUN PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm ci --omit=dev --ignore-scripts

FROM alpine@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
RUN apk add --no-cache nodejs chromium-headless-shell font-wqy-zenhei
WORKDIR /app
COPY --from=deps /app/node_modules ./node_modules
COPY server.js ./
# 预建 /sock 并交给运行用户 65532:65532，使首次挂载空命名卷时可直接创建 Unix socket。
# 根文件系统只读，Chromium 的配置和缓存写在 tmpfs 的 /tmp。
RUN mkdir -p /sock && chown 65532:65532 /sock && chmod 0700 /sock
ENV HOME=/tmp
USER 65532:65532
ENTRYPOINT ["node", "/app/server.js"]
