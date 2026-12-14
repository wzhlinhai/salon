# syntax=docker/dockerfile:1.7
# 后端主服务（salon）与评测工具（aieval）的自包含多阶段构建镜像。
# 默认目标为 salon：
#   docker build -f backend/Dockerfile backend
# 可选构建 aieval：
#   docker build --target aieval -f backend/Dockerfile backend

FROM --platform=$BUILDPLATFORM golang:1.27.2-bookworm AS builder

ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_TIME=unknown

WORKDIR /src

# 先拷贝模块清单以最大化依赖层缓存。
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# 静态编译 salon（内嵌 timetzdata 确保无宿主机 tzdata 时 Asia/Shanghai 也可稳定加载）。
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build \
    -trimpath \
    -tags timetzdata \
    -ldflags "-s -w -X github.com/wzhlinhai/salon/backend/internal/buildinfo.Version=${VERSION} -X github.com/wzhlinhai/salon/backend/internal/buildinfo.Commit=${COMMIT} -X github.com/wzhlinhai/salon/backend/internal/buildinfo.BuildTime=${BUILD_TIME}" \
    -o /out/salon ./cmd/salon

# 编译极简零外部依赖的 HTTP /readyz 探针，供 distroless 容器健康检查使用（无需 curl/wget/sh）。
RUN mkdir -p /tmp/hc && cat <<'EOF' > /tmp/hc/main.go
package main

import (
	"net"
	"os"
	"strings"
	"time"
)

func main() {
	addr := "127.0.0.1:8080"
	if len(os.Args) > 1 && os.Args[1] != "" {
		addr = os.Args[1]
	}
	path := "/readyz"
	if len(os.Args) > 2 && os.Args[2] != "" {
		path = os.Args[2]
	}
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		os.Exit(1)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte("GET " + path + " HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")); err != nil {
		os.Exit(1)
	}
	buf := make([]byte, 64)
	n, _ := conn.Read(buf)
	if n == 0 || !strings.HasPrefix(string(buf[:n]), "HTTP/1.1 200") {
		os.Exit(1)
	}
}
EOF
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build \
    -trimpath \
    -ldflags "-s -w" \
    -o /out/healthcheck /tmp/hc/main.go

# 可选目标阶段：aieval 离线/线上评测 CLI。
FROM builder AS aieval-builder
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build \
    -trimpath \
    -tags timetzdata \
    -ldflags "-s -w" \
    -o /out/aieval ./cmd/aieval

FROM gcr.io/distroless/static-debian12:nonroot AS aieval
COPY --from=aieval-builder /usr/share/zoneinfo /usr/share/zoneinfo
COPY --from=aieval-builder /out/aieval /aieval
ENV TZ=Asia/Shanghai
USER nonroot:nonroot
ENTRYPOINT ["/aieval"]

# 默认目标阶段：salon 生产运行时镜像（非 root UID 65532，带 CA 证书与 tzdata）。
FROM gcr.io/distroless/static-debian12:nonroot AS salon
COPY --from=builder /usr/share/zoneinfo /usr/share/zoneinfo
COPY --from=builder /out/salon /salon
COPY --from=builder /out/healthcheck /healthcheck

ENV TZ=Asia/Shanghai \
    HTTP_ADDR=:8080

EXPOSE 8080
USER nonroot:nonroot

HEALTHCHECK --interval=15s --timeout=3s --start-period=10s --retries=3 \
    CMD ["/healthcheck", "127.0.0.1:8080", "/readyz"]

ENTRYPOINT ["/salon"]
CMD ["serve"]
