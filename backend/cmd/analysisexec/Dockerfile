# syntax=docker/dockerfile:1.7
# 数据分析执行器的镜像（ADR-0016）：固定版本的 Python 3、pandas、numpy、matplotlib 和中文字体，加上执行器的静态二进制。
# 自包含多阶段构建（推荐，无需宿主机 Go）：
#   docker build -f backend/cmd/analysisexec/Dockerfile backend
# 同时兼容 scripts/dev.sh analysis-up 预编译上下文（目录内含 analysisexec、matplotlibrc、sock/）。
# 容器的只读根文件系统、无网络、用户、能力、资源限制和 /work 的 tmpfs 由 docker run / compose 参数给，不写在这里。

FROM --platform=$BUILDPLATFORM golang:1.27.2-bookworm AS builder

ARG TARGETOS=linux
ARG TARGETARCH

WORKDIR /src

# 先拷贝模块清单（若存在）以缓存依赖；Dockerfile 在两种构建上下文中都存在。
COPY Dockerfile go.mod* go.sum* ./
RUN if [ -f go.mod ]; then go mod download; fi

COPY . .
RUN set -eu; \
    mkdir -p /out/sock; \
    if [ -f go.mod ]; then \
      CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "-s -w" -o /out/analysisexec ./cmd/analysisexec; \
      cp cmd/analysisexec/matplotlibrc /out/matplotlibrc; \
    else \
      cp analysisexec /out/analysisexec; \
      cp matplotlibrc /out/matplotlibrc; \
    fi

# 基础镜像按 tag 加 digest 固定（index digest，多架构通用）。
FROM python:3.12.8-slim-bookworm@sha256:2199a62885a12290dc9c5be3ca0681d367576ab7bf037da120e564723292a2f0

# 字体：文泉驿微米黑（apt 包随 Debian bookworm 固定）。
RUN apt-get update \
 && apt-get install -y --no-install-recommends fonts-wqy-microhei \
 && rm -rf /var/lib/apt/lists/*

# Python 依赖写死版本。
RUN pip install --no-cache-dir --root-user-action=ignore numpy==2.2.1 pandas==2.2.3 matplotlib==3.10.0

# matplotlib 配置目录的模板（matplotlibrc 把中文字体设为默认）：构建时预热字体缓存，
# 运行时执行器给每个任务复制一份到它的工作目录，免得根文件系统只读时每次重建缓存。
COPY --from=builder /out/matplotlibrc /opt/mpl/matplotlibrc
RUN MPLCONFIGDIR=/opt/mpl python3 -c "import matplotlib.pyplot as plt; plt.figure().text(0.5, 0.5, '中文'); plt.savefig('/tmp/x.png')" \
 && rm /tmp/x.png && chmod -R a+rX /opt/mpl

COPY --from=builder /out/analysisexec /analysisexec
# /sock 是挂命名卷的位置：执行器没有网络，只在这里的 unix socket 上监听。目录属 root、0755：任务用户（65534）不能写；
# 启动时执行器按 -socket-uid/-socket-gid 把目录和 socket 交给后端的用户（开发里是宿主机用户，所以宿主机能清理绑定的目录）。
COPY --from=builder /out/sock /sock
# 执行器以 root 起（docker run 只保留 SETUID、SETGID、KILL、CHOWN、DAC_OVERRIDE、FOWNER 六个能力，见 scripts/dev.sh），
# 每个任务的子进程由执行器切到 65534:65534，切完没有任何能力。
USER 0:0
ENTRYPOINT ["/analysisexec"]
CMD ["-listen", "unix:/sock/analysis.sock"]
