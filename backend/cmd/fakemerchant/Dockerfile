# 假商家后台的镜像：只含一个静态二进制，没有 shell。二进制由调用方先在宿主机上编译（见 scripts/dev.sh 的 browser-up）：
#   CGO_ENABLED=0 GOOS=linux go build -o <构建目录>/fakemerchant ./cmd/fakemerchant
FROM scratch
COPY fakemerchant /fakemerchant
USER 65534:65534
ENTRYPOINT ["/fakemerchant"]
CMD ["-listen", ":8080"]
