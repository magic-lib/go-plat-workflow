# 流程执行路径截图服务镜像。页面由流程服务提供，改页面不用更新本镜像。
# 构建上下文为 go-plat-workflow/：
#   docker build -t go-plat-workflow-flowshot:latest -f workflow/flowshot/Dockerfile .
ARG GOLANG_IMAGE=golang:1.24.6
ARG ALPINE_IMAGE=alpine:3.21.3

FROM ${GOLANG_IMAGE} AS builder
WORKDIR /src
ENV GOPROXY="https://goproxy.io|https://goproxy.cn|https://proxy.golang.org,direct"
ENV GOSUMDB="off"
ENV CGO_ENABLED=0
COPY go.mod go.sum ./
COPY workflow/flowshot ./workflow/flowshot
RUN --mount=type=cache,id=gomod,target=/go/pkg/mod \
    --mount=type=cache,id=gobuild,target=/root/.cache/go-build \
    go build -ldflags="-s -w" -o /src/flowshot ./workflow/flowshot/cmd/

FROM ${ALPINE_IMAGE}
# 中文、emoji、符号字体用于画出节点文字和图标；pngquant 压缩 PNG；tini 作 1 号进程，回收 chromium 退出后留下的子进程
RUN apk add --no-cache tini tzdata chromium pngquant font-wqy-zenhei font-noto-emoji font-noto-symbols && \
    adduser -D -u 10001 appuser
COPY --from=builder /src/flowshot /app/flowshot
# 图片上的执行时间按此时区显示，应与业务所在地一致
ENV TZ=Africa/Lusaka
USER appuser
WORKDIR /tmp
EXPOSE 8687
ENTRYPOINT ["/sbin/tini", "--", "/app/flowshot"]
