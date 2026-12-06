# 浏览器出站代理的镜像：只含一个静态二进制，没有 shell。二进制由调用方先在宿主机上编译（见 scripts/dev.sh 的 browser-up）：
#   CGO_ENABLED=0 GOOS=linux go build -o <构建目录>/browserproxy ./cmd/browserproxy
# 非 root、只读根文件系统、能力和资源限制由 docker run 参数给，不写在这里。
FROM scratch
COPY browserproxy /browserproxy
USER 65534:65534
ENTRYPOINT ["/browserproxy"]
CMD ["-listen", ":3128"]
