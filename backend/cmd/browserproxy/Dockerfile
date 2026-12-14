# syntax=docker/dockerfile:1.7
# 浏览器出站代理的镜像：只含一个静态二进制，没有 shell。
# 自包含多阶段构建（推荐，无需宿主机 Go）：
#   docker build -f backend/cmd/browserproxy/Dockerfile backend
# 同时兼容 scripts/dev.sh browser-up 预编译上下文（目录内含 browserproxy 二进制）。
# 非 root、只读根文件系统、能力和资源限制由 docker run / compose 参数给，不写在这里。

FROM --platform=$BUILDPLATFORM golang:1.27.2-bookworm AS builder

ARG TARGETOS=linux
ARG TARGETARCH

WORKDIR /src

COPY Dockerfile go.mod* go.sum* ./
RUN if [ -f go.mod ]; then go mod download; fi

COPY . .
RUN set -eu; \
    mkdir -p /out; \
    if [ -f go.mod ]; then \
      CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "-s -w" -o /out/browserproxy ./cmd/browserproxy; \
    else \
      cp browserproxy /out/browserproxy; \
    fi

FROM scratch
COPY --from=builder /out/browserproxy /browserproxy
USER 65534:65534
ENTRYPOINT ["/browserproxy"]
CMD ["-listen", ":3128"]
