# syntax=docker/dockerfile:1.7
# 管理后台前端（Nuxt 4 SPA，ssr: false）自包含多阶段构建镜像。
# 构建方式：
#   docker build -f admin/Dockerfile admin
# 运行时使用轻量 Caddy 提供静态资源服务，并将 /api/* 反向代理到后端（禁用 SSE 缓冲）。

FROM node:24-alpine@sha256:c20202e30389495313c0525dea9595a486ff2b09dda6bdf40bf95706e2498a54 AS builder

WORKDIR /app

ENV NUXT_TELEMETRY_DISABLED=1

COPY package.json package-lock.json ./
RUN npm ci

COPY . .

ARG NUXT_PUBLIC_API_BASE=""
ARG NUXT_PUBLIC_E2E_HOOKS="0"
ENV NUXT_PUBLIC_API_BASE=${NUXT_PUBLIC_API_BASE} \
    NUXT_PUBLIC_E2E_HOOKS=${NUXT_PUBLIC_E2E_HOOKS}

RUN npm run build

FROM caddy:2-alpine AS runtime

COPY --from=builder /app/.output/public /srv

# 内置生产 Caddyfile：静态 SPA + 长缓存构建产物 + /api 反向代理（flush_interval -1 与 X-Accel-Buffering: no 保障 SSE 实时流式输出）。
RUN cat <<'EOF' > /etc/caddy/Caddyfile
{
	admin off
	auto_https off
}

:8080 {
	encode zstd gzip

	handle /healthz {
		respond "ok" 200
	}

	handle /api/* {
		reverse_proxy {$API_UPSTREAM:backend:8080} {
			flush_interval -1
			header_down X-Accel-Buffering no
		}
	}

	handle {
		root * /srv
		@immutable path /_nuxt/* /fonts/*
		header @immutable Cache-Control "public, max-age=31536000, immutable"
		@html path / /index.html /200.html
		header @html Cache-Control "no-cache"
		try_files {path} /index.html /200.html
		file_server
	}
}
EOF

ENV API_UPSTREAM=backend:8080 \
    XDG_CONFIG_HOME=/tmp/caddy/config \
    XDG_DATA_HOME=/tmp/caddy/data

EXPOSE 8080
USER 65534:65534

HEALTHCHECK --interval=15s --timeout=3s --start-period=5s --retries=3 \
    CMD ["wget", "-qO-", "http://127.0.0.1:8080/healthz"]

ENTRYPOINT ["caddy", "run", "--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile"]
