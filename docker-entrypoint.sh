#!/usr/bin/env bash
set -euo pipefail

export DISPLAY="${DISPLAY:-:99}"
export CLOUDGROW_HOME="${CLOUDGROW_HOME:-/data}"
export PLAYWRIGHT_DRIVER_PATH="${PLAYWRIGHT_DRIVER_PATH:-/app/third_party/playwright-driver}"
export CHROME_PATH="${CHROME_PATH:-/usr/bin/chromium}"

mkdir -p "${CLOUDGROW_HOME}/accounts" "${CLOUDGROW_HOME}/state" "${CLOUDGROW_HOME}/logs" "${CLOUDGROW_HOME}/data"

# 清理容器异常重启残留的 X11 锁文件
rm -f /tmp/.X99-lock /tmp/.X11-unix/X99

# 启动虚拟桌面（供 noVNC 扫码登录及有头浏览器任务使用；不启用 GLX 避免无显卡容器白屏）
Xvfb "${DISPLAY}" -screen 0 1440x900x24 -ac +render -noreset >/tmp/xvfb.log 2>&1 &
sleep 1

# 静默禁用 fluxbox 默认壁纸脚本（避免 noVNC 弹出 fbsetbg 找不到壁纸工具的提示框）
ln -sf /bin/true /usr/local/bin/fbsetbg
mkdir -p /root/.fluxbox
cat >/root/.fluxbox/init <<'EOF'
session.screen0.rootCommand: true
session.screen0.toolbar.visible: false
EOF
cat >/root/.fluxbox/overlay <<'EOF'
background: none
EOF

fluxbox >/tmp/fluxbox.log 2>&1 &

# 仅绑定 127.0.0.1，绝不直接暴露 VNC 端口；统一经 CloudGrow 登录鉴权后的 /vnc/ 反代访问
x11vnc -display "${DISPLAY}" -rfbport 5900 -localhost -forever -shared -nopw -quiet >/tmp/x11vnc.log 2>&1 &
sleep 1
websockify --web /usr/share/novnc 127.0.0.1:6080 127.0.0.1:5900 >/tmp/novnc.log 2>&1 &

# 等待 websockify 监听 :6080 就绪后再启动 CloudGrow，避免启动初期 /vnc/ 返回 502
for _ in $(seq 1 15); do
  if curl -sf http://127.0.0.1:6080/vnc.html >/dev/null 2>&1; then
    echo "[entrypoint] noVNC (127.0.0.1:6080) ready"
    break
  fi
  sleep 0.5
done
if ! curl -sf http://127.0.0.1:6080/vnc.html >/dev/null 2>&1; then
  echo "[entrypoint] WARNING: noVNC not ready on 127.0.0.1:6080"
  cat /tmp/novnc.log /tmp/x11vnc.log 2>/dev/null || true
fi

echo "[entrypoint] CloudGrow starting on ${CLOUDGROW_ADDR:-0.0.0.0:8899} (CLOUDGROW_HOME=${CLOUDGROW_HOME})"
exec /app/cloudgrow serve --addr "${CLOUDGROW_ADDR:-0.0.0.0:8899}" --no-tray --no-open
