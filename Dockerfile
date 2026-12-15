# syntax=docker/dockerfile:1

# ======================== Stage 1: Go Dependency Base ========================
FROM --platform=$BUILDPLATFORM golang:1.23-bookworm AS go-deps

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


# ======================== Stage 2: Isolated Driver Installer ========================
# Only depends on go.mod/third_party/cmd/install-driver so app code changes never
# invalidate the ~100MB playwright-driver layer in the runtime image.
FROM go-deps AS driver-builder
COPY cmd/install-driver ./cmd/install-driver
RUN go build -trimpath -ldflags="-s -w" -o /out/install-driver ./cmd/install-driver


# ======================== Stage 3: CloudGrow App Build ========================
FROM go-deps AS builder
COPY cmd ./cmd
COPY internal ./internal
RUN go build -trimpath -ldflags="-s -w" -o /out/cloudgrow ./cmd/cloudgrow


# ======================== Stage 4: Runtime (Chromium + noVNC) ========================
# Layers are ordered from least-frequently changed to most-frequently changed so
# version upgrades only pull the final ~12MB cloudgrow binary layer.
FROM debian:bookworm-slim AS runtime

ARG USE_CN_MIRROR=0

ENV DEBIAN_FRONTEND=noninteractive \
    TZ=Asia/Shanghai \
    LANG=zh_CN.UTF-8 \
    DISPLAY=:99 \
    CLOUDGROW_HOME=/data \
    CLOUDGROW_ADDR=0.0.0.0:8899 \
    CHROME_PATH=/usr/bin/chromium \
    PLAYWRIGHT_DRIVER_PATH=/app/third_party/playwright-driver

# 1) 基础浏览器与虚拟桌面层（~500MB，几乎不变；内置 tini 回收 Chromium 僵尸进程）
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
      tini \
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

# 2) Playwright 驱动层（~100MB，仅升级 playwright-go 时变化，改业务代码或脚本不失效）
ARG PLAYWRIGHT_GO_NPM_REGISTRY=
ARG NODE_MIRROR=
RUN --mount=type=bind,from=driver-builder,source=/out/install-driver,target=/tmp/install-driver \
    set -eux; \
    if [ "${USE_CN_MIRROR}" = "1" ]; then \
      export PLAYWRIGHT_GO_NPM_REGISTRY="${PLAYWRIGHT_GO_NPM_REGISTRY:-https://registry.npmmirror.com}"; \
      export NODE_MIRROR="${NODE_MIRROR:-https://npmmirror.com/mirrors/node}"; \
    fi; \
    /tmp/install-driver /app/third_party/playwright-driver

# 3) 启动/校验脚本与数据目录（几 KB）
COPY --chmod=755 docker-entrypoint.sh /app/docker-entrypoint.sh
COPY --chmod=755 scripts/verify_container_arch.sh /app/verify_container_arch.sh
RUN mkdir -p /data

# 4) 最后一层：主程序二进制（~12MB，直接带 755 权限避免 chmod copy-up 翻倍体积，后续升级仅拉此层）
COPY --chmod=755 --from=builder /out/cloudgrow /app/cloudgrow
RUN /app/verify_container_arch.sh /app/cloudgrow /app/third_party/playwright-driver/node

VOLUME ["/data"]
EXPOSE 8899

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
  CMD curl -sf http://127.0.0.1:8899/api/auth/state >/dev/null || exit 1

ENTRYPOINT ["/usr/bin/tini", "--", "/app/docker-entrypoint.sh"]
