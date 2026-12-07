#!/usr/bin/env bash
# CloudGrow Linux 一键源码构建与驱动安装脚本
# 用法：
#   bash scripts/install_linux.sh          # 默认官方源
#   bash scripts/install_linux.sh --cn     # 国内镜像加速（goproxy.cn + npmmirror）
set -euo pipefail

USE_CN=0
for arg in "$@"; do
  if [ "$arg" = "--cn" ]; then
    USE_CN=1
  fi
done

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT_DIR"

if [ "$USE_CN" = "1" ]; then
  export GOPROXY="https://goproxy.cn,direct"
  export PLAYWRIGHT_GO_NPM_REGISTRY="https://registry.npmmirror.com"
  export NODE_MIRROR="https://npmmirror.com/mirrors/node"
  echo "[*] 已启用国内镜像源加速"
fi

echo "[1/3] 编译 CloudGrow Linux 二进制..."
CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o dist/cloudgrow ./cmd/cloudgrow

echo "[2/3] 安装匹配的 playwright-driver 到 dist/third_party/playwright-driver ..."
./dist/cloudgrow install-driver "$ROOT_DIR/dist/third_party/playwright-driver"

echo "[3/3] 检查系统 Chromium/Chrome..."
if command -v google-chrome >/dev/null 2>&1 || command -v chromium >/dev/null 2>&1 || command -v chromium-browser >/dev/null 2>&1; then
  echo "[+] 检测到系统浏览器，可直接运行："
else
  echo "[!] 未检测到系统浏览器，请先安装 Chromium（例如：sudo apt-get update && sudo apt-get install -y chromium fonts-noto-cjk）"
fi
echo "    PLAYWRIGHT_DRIVER_PATH=\"$ROOT_DIR/dist/third_party/playwright-driver\" ./dist/cloudgrow serve --addr 0.0.0.0:8899 --no-tray --no-open"
