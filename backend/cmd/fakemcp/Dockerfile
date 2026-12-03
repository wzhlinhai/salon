# 假 MCP 服务的镜像：只含一个静态二进制，没有 shell。
# 二进制由调用方先在宿主机上编译（见 scripts/dev.sh 的 mcp-up 和 cmd/fakemcp/sandbox_test.go）：
#   mkdir <构建目录>/sock  （空目录，给镜像带上 /sock）
#   CGO_ENABLED=0 GOOS=linux go build -o <构建目录>/fakemcp ./cmd/fakemcp
# 镜像里用非 root 用户运行；容器的只读根文件系统、能力、资源限制由 docker run 参数给，不写在这里。
FROM scratch
COPY fakemcp /fakemcp
# /sock 是和转发容器共享的卷的挂载点：假服务没有网络，只在这里的 unix socket 上监听。目录属于 65534，新建的卷会带上这个属主。
COPY --chown=65534:65534 sock /sock
USER 65534:65534
ENTRYPOINT ["/fakemcp"]
CMD ["-listen", "unix:/sock/mcp.sock"]
