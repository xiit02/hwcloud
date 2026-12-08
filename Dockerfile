# syntax=docker/dockerfile:1

# ======================== Stage 1: Go Static Build ========================
FROM --platform=$BUILDPLATFORM golang:1.23-bookworm AS builder

ARG GOPROXY=https://proxy.golang.org,direct
# Redeclare BuildKit platform args without defaults. A default of amd64 would
# override the actual target during multi-architecture builds.
ARG TARGETOS
ARG TARGETARCH

ENV CGO_ENABLED=0 \
    GOOS=${TARGETOS} \
    GOARCH=${TARGETARCH} \
    GOPROXY=${GOPROXY}

WORKDIR /src
COPY go.mod go.sum ./
COPY third_party ./third_party
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
RUN go build -trimpath -ldflags="-s -w" -o /out/cloudgrow ./cmd/cloudgrow


# ======================== Stage 2: Runtime (Chromium + noVNC) ========================
FROM debian:bookworm-slim AS runtime

ARG USE_CN_MIRROR=0
ARG PLAYWRIGHT_GO_NPM_REGISTRY=
ARG NODE_MIRROR=

ENV DEBIAN_FRONTEND=noninteractive \
    TZ=Asia/Shanghai \
    LANG=zh_CN.UTF-8 \
    DISPLAY=:99 \
    CLOUDGROW_HOME=/data \
    CLOUDGROW_ADDR=0.0.0.0:8899 \
    CHROME_PATH=/usr/bin/chromium \
    PLAYWRIGHT_DRIVER_PATH=/app/third_party/playwright-driver

RUN set -eux; \
    if [ "${USE_CN_MIRROR}" = "1" ]; then \
      sed -i 's|deb.debian.org|mirrors.aliyun.com|g; s|security.debian.org|mirrors.aliyun.com|g' /etc/apt/sources.list.d/debian.sources; \
    fi; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      ca-certificates \
      tzdata \
      curl \
      bash \
      procps \
      chromium \
      fonts-noto-cjk \
      xvfb \
      x11vnc \
      novnc \
      websockify \
      fluxbox; \
    ln -snf /usr/share/zoneinfo/Asia/Shanghai /etc/localtime; \
    echo "Asia/Shanghai" > /etc/timezone; \
    apt-get clean; \
    rm -rf /var/lib/apt/lists/*

WORKDIR /app
# 单独安装轻量 tini 作为 PID 1，自动回收容器内退出的 Chromium 僵尸子进程（仅 ~250KB，复用上方缓存层）
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends tini; \
    apt-get clean; \
    rm -rf /var/lib/apt/lists/*
COPY --from=builder /out/cloudgrow /app/cloudgrow
COPY docker-entrypoint.sh /app/docker-entrypoint.sh
COPY scripts/verify_container_arch.sh /app/verify_container_arch.sh
RUN chmod +x /app/cloudgrow /app/docker-entrypoint.sh /app/verify_container_arch.sh \
    && /app/verify_container_arch.sh /app/cloudgrow

# 预装与当前 playwright-go 精确匹配的 Linux playwright-driver（容器启动零下载）
RUN set -eux; \
    if [ "${USE_CN_MIRROR}" = "1" ]; then \
      export PLAYWRIGHT_GO_NPM_REGISTRY="${PLAYWRIGHT_GO_NPM_REGISTRY:-https://registry.npmmirror.com}"; \
      export NODE_MIRROR="${NODE_MIRROR:-https://npmmirror.com/mirrors/node}"; \
    fi; \
    /app/cloudgrow install-driver /app/third_party/playwright-driver; \
    /app/verify_container_arch.sh /app/cloudgrow /app/third_party/playwright-driver/node

RUN mkdir -p /data
VOLUME ["/data"]
EXPOSE 8899

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
  CMD curl -sf http://127.0.0.1:8899/api/auth/state >/dev/null || exit 1

ENTRYPOINT ["/usr/bin/tini", "--", "/app/docker-entrypoint.sh"]
