# CloudGrow · 华为云开发者成长中心助手 v3.2

[![CI](https://github.com/xiit02/hwcloud/actions/workflows/ci.yml/badge.svg)](https://github.com/xiit02/hwcloud/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/xiit02/hwcloud?label=Release)](https://github.com/xiit02/hwcloud/releases/latest)
![Platform](https://img.shields.io/badge/Platform-Windows%20%7C%20Linux%20Docker-0078D6)
[![License](https://img.shields.io/github/license/xiit02/hwcloud)](LICENSE)
[![LINUX DO](https://img.shields.io/badge/Community-LINUX%20DO-1f2937)](https://linux.do)

> 面向 **Windows 桌面 / 云电脑** 与 **Linux Docker / NAS** 的华为云开发者成长中心 24 小时自动化与长效会话保活控制台。

基于 **Go 单文件静态后端（`CGO_ENABLED=0`） + 内嵌暗色 Web 控制台 + 纯 Go Win32 无黑框托盘**，支持多账号数据隔离、统一周期巡航、无头自动重登与多通道消息推送告警（飞书 / 邮箱 SMTP / 钉钉 / 企业微信 / Telegram / Bark / PushPlus）。

---

## 核心特性

- **开箱即用的双层长效保活（无需修改华为云 IAM 默认超时）**
  - 轻量纯协议 CAS 触活（`/authui/login?service=...`）+ 定期无头 Chrome 控制台真续期，精准捕获并合并 `Set-Cookie`（保留 `Domain` / `Path` / `Expires` / `HttpOnly` / `Secure` / `SameSite`）。
  - 单次检测异常时 20 秒后自动复检一次，有效过滤偶发抖动与半夜假告警。
- **已信任设备无头自动重登**
  - 复用持久化 Chrome Profile（不覆盖设备信任 Cookie），拟人化输入账密，自动识别密码错误、滑块与二次验证；仅在触发强人机校验/短信验证时推送手机提醒。
- **每日 / 每周 / 每月统一巡航调度**
  - 内置串行调度器，无需外部 crontab 或 Windows 计划任务；支持每日主巡航 + 兜底补漏时间点、周/月独立补齐开关、全跳过静默免打扰。
- **覆盖完整成长中心任务链路**
  - **每日（5 项全自动）**：每日签到、体验 AI DevSpace、鸿蒙浏览案例、鸿蒙代码仓 Star、AI 云原生实践案例（无需安装本地码道 IDE，内置 504 自动重试）。
  - **每周（4 项全自动）**：Agent 实践仓 Star、Agent 实践仓提 Issue（内置默认模板）、鸿蒙云端实践（自动走新版免费「体验版」不耗核时）、AI 云原生提 Issue。
  - **每月（1 项全自动）**：开发者作品展览馆 AI 创作发布。
  - **GitCode 绑定管理**：一键查询/绑定华为云关联状态，输入错误密码 1~2 秒即时反馈并自动提示重输。
- **多通道独立消息推送（免实名 / 全平台覆盖）**
  - 原生纯标准库内置 **飞书机器人**（支持加签与红/绿彩色交互卡片）、**邮箱 SMTP**（内置 QQ / 163 / Gmail / Outlook 预设，支持 465 SSL 与 587 STARTTLS）、**钉钉机器人**（支持加签）、**企业微信机器人**、**Telegram Bot**（支持反代 API）、**Bark（iOS 强提醒）**、**PushPlus（微信）**，7 个通道互不影响、可任意组合启用与独立测试。
- **双平台原生支持**
  - **Windows**：无黑框系统托盘常驻（内存约 5~15 MB），右键快捷菜单 + 一键开机自启。
  - **Linux / Docker**：多架构容器镜像（`amd64` / `arm64`），内置 Chromium + 匹配版 `playwright-driver` + 经鉴权保护的 `/vnc/` 网页远程桌面，浏览器里直接扫码登录华为云。

---

## 任务覆盖清单

| 周期 | 任务项 | 自动化支持 | 说明 |
| :--- | :--- | :---: | :--- |
| 每日 | 每日签到 (+10) | ✅ 全自动 | 纯 API |
| 每日 | 体验 AI DevSpace (+30) | ✅ 全自动 | 浏览器自动完成 |
| 每日 | 每日浏览一个鸿蒙案例 (+10) | ✅ 全自动 | 协议/浏览器自动完成 |
| 每日 | Star 一个鸿蒙案例代码仓 (+30) | ✅ 全自动 | 需绑定 GitCode |
| 每日 | 体验 AI 云原生实践案例 (+30) | ✅ 全自动 | 浏览器上报，**无需装本地码道 IDE** |
| 每周 | Star Agent 实践代码仓 (+50) | ✅ 全自动 | 需绑定 GitCode |
| 每周 | 给 Agent 实践仓提 Issue (+60) | ✅ 全自动 | 内置默认模板，支持 `data/issue_feature.md` 自定义 |
| 每周 | 鸿蒙云端实践案例 (+100) | ✅ 全自动 | 自动使用新版免费「体验版」，不耗核时 |
| 每周 | 给 AI 云原生实践中心提 Issue (+60) | ✅ 全自动 | 需绑定 GitCode |
| 每月 | 作品展览馆发布作品 (+200) | ✅ 全自动 | AI 自动创作提交 |
| 一次性 | Star Grape 开源仓 / ICT 创新赛 | ⚠️ 待人工提示 | 需绑定 GitHub / 实名认证授权，控制台会给出状态提示 |

---

## 部署方式一：Windows 桌面 / 云电脑（最省心）

1. 前往本仓库的 **[Releases 下载页](https://github.com/xiit02/hwcloud/releases/latest)** 下载 `cloudgrow-win-amd64.zip`，解压到纯英文路径（例如 `D:\cloudgrow-win`）。
2. 确保本机已安装 Google Chrome（或 Edge）。
3. 直接双击 **`cloudgrow.exe`**，程序会无黑框驻留右下角系统托盘并自动打开 `http://127.0.0.1:8899`。
4. 首次访问设置本地管理员账号密码。
5. 进入 **「账号与会话」→「+ 添加华为云账号」→「Chrome 直接登录」**，扫码或账密登录（建议勾选「信任此浏览器」）。
6. 如需执行 Star / 提 Issue 任务，点击账号卡片的 **「GitCode」** 登录并核对华为云绑定状态。
7. 如需掉线/日报通知，前往 **「通知推送」** 按需配置飞书、邮箱 SMTP、钉钉、企业微信、Telegram、Bark 或 PushPlus 并一键测试发送。

---

## 部署方式二：Linux Docker / NAS 一键部署（推荐服务器）

容器内置 Chromium、中文字体、匹配的 `playwright-driver` 以及网页远程桌面（**仅暴露 8899 端口**，远程桌面复用面板登录鉴权，无裸奔 VNC 风险）。

### 1. 启动容器（二选一）

**方式 A：直接拉取预构建镜像（最快，免编译）**

```bash
docker run -d \
  --name cloudgrow \
  --restart unless-stopped \
  --shm-size=1g \
  -p 8899:8899 \
  -e TZ=Asia/Shanghai \
  -v $(pwd)/cloudgrow-data:/data \
  ghcr.io/xiit02/hwcloud:latest
```

**方式 B：使用 `docker-compose.yml` 本地构建启动**

```bash
git clone https://github.com/xiit02/hwcloud.git
cd hwcloud
docker compose up -d
```

> **国内服务器加速构建**：编辑 `docker-compose.yml`，把 `build.args` 下的 `USE_CN_MIRROR: "1"` 与 `GOPROXY: "https://goproxy.cn,direct"` 取消注释后再执行 `docker compose up -d --build`。
>
> **在 Compose 中使用预构建镜像**：将 `docker-compose.yml` 里的 `build:` 块注释掉，取消 `# image: ghcr.io/xiit02/hwcloud:latest` 的注释即可直接拉取运行。

### 2. 登录与扫码（经网页远程桌面 noVNC）

1. 浏览器访问 `http://你的服务器IP:8899`，创建本地管理员账号密码。
2. 进入 **「账号与会话」→「+ 添加华为云账号」→「Chrome 直接登录」**。
3. 在弹出的引导弹窗中点击 **「打开远程桌面 (noVNC) 扫码」**（地址为 `http://你的服务器IP:8899/vnc/`），即可在浏览器里看到容器内的 Chrome 窗口，扫码或账密登录华为云（记得勾选信任设备）。
4. 登录成功后自动保存持久化 Profile 到宿主机挂载卷 `./cloudgrow-data`（容器重建不丢登录态）。

### 环境变量说明

| 变量 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `CLOUDGROW_HOME` | 程序所在目录（Docker 为 `/data`） | 账号、状态、日志与配置存储根目录 |
| `CLOUDGROW_ADDR` | `127.0.0.1:8899`（Docker 为 `0.0.0.0:8899`） | Web 面板监听地址 |
| `CHROME_PATH` | 自动探测 | 自定义 Chrome / Chromium 可执行文件路径 |
| `PLAYWRIGHT_DRIVER_PATH` | 自动探测内置驱动 | 指定 `playwright-driver` 目录 |
| `TZ` | `Asia/Shanghai` | 定时巡航时区 |

---

## 部署方式三：源码编译

要求：Go 1.23+（无需 GCC / MinGW，`CGO_ENABLED=0` 纯静态编译）。

### Windows 编译

```powershell
powershell -ExecutionPolicy Bypass -File scripts\build_windows.ps1
# 国内网络加速安装浏览器驱动：
powershell -ExecutionPolicy Bypass -File scripts\build_windows.ps1 -UseCnMirror
```

或手动编译并安装驱动：

```powershell
$env:CGO_ENABLED="0"; $env:GOOS="windows"; $env:GOARCH="amd64"
go build -trimpath -ldflags="-s -w -H=windowsgui" -o dist\cloudgrow.exe ./cmd/cloudgrow
go run ./cmd/cloudgrow install-driver dist\third_party\playwright-driver
```

### Linux 裸机编译（支持 `--cn` 国内镜像加速）

```bash
bash scripts/install_linux.sh --cn
```

### 运行单元测试

```bash
go test -count=1 ./cmd/... ./internal/...
```

---

## 自动发版与 CI/CD

仓库已内置两套 GitHub Actions 工作流：
- **[.github/workflows/ci.yml](.github/workflows/ci.yml)**：每次 Push / PR 自动在 Linux 与 Windows 上跑前端语法检查、全量 Go 单测、跨平台编译与 Docker 实机启动自检。
- **[.github/workflows/release.yml](.github/workflows/release.yml)**：推送 `v*` 标签（或在 Actions 页面手动点击运行）自动打包发布 `cloudgrow-win-amd64.zip`、`cloudgrow-linux-amd64.tar.gz`、`SHA256SUMS.txt` 到 **[Releases](https://github.com/xiit02/hwcloud/releases)**，并推送 `linux/amd64` + `linux/arm64` 多架构镜像至 `ghcr.io/xiit02/hwcloud`。

---

## 隐私与安全说明

- 所有账号 Cookie、Chrome Profile、可选密码、管理员凭据（加盐哈希）及推送 Key 均仅保存在本地 `accounts/`、`state/`、`logs/` 目录（Docker 下为 `/data` 挂载卷），绝不上传任何第三方服务器。
- `.gitignore` 与 `.dockerignore` 默认屏蔽上述运行目录，请勿将运行数据提交至公开仓库。
- 自动重登仅在已信任设备的正常会话过期场景下辅助恢复；如遇平台图形滑块或短信二次验证，程序会立即停止并推送告警等待人工确认，不会尝试绕过人机验证。

---

## 社区与致谢

感谢 **[LINUX DO](https://linux.do)** 开源技术社区与各位佬友的支持和交流，欢迎访问：[https://linux.do](https://linux.do)

---

## 免责声明与许可

本项目仅供个人学习 Go、Playwright 自动化及提高日常开发效率使用，请遵守华为云及 GitCode 等平台服务协议，勿用于任何违规或高频滥用场景。  
基于 **MIT License** 开源，详见 [LICENSE](LICENSE)。
