# 假 MCP 服务的镜像：只含一个静态二进制，没有 shell。
# 二进制由调用方先在宿主机上编译（见 scripts/dev.sh 的 mcp-up 和 cmd/fakemcp/sandbox_test.go）：
#   CGO_ENABLED=0 GOOS=linux go build -o <构建目录>/fakemcp ./cmd/fakemcp
# 镜像里用非 root 用户运行；容器的只读根文件系统、能力、资源限制由 docker run 参数给，不写在这里。
FROM scratch
COPY fakemcp /fakemcp
USER 65534:65534
EXPOSE 8080
ENTRYPOINT ["/fakemcp"]
CMD ["-listen", ":8080"]
