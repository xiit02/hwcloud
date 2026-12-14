# CloudGrow · 华为云开发者成长中心助手

[![CI](https://github.com/xiit02/hwcloud/actions/workflows/ci.yml/badge.svg)](https://github.com/xiit02/hwcloud/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/xiit02/hwcloud?label=Release)](https://github.com/xiit02/hwcloud/releases/latest)
![Platform](https://img.shields.io/badge/Platform-Windows%20%7C%20Linux%20Docker-0078D6)
[![License](https://img.shields.io/github/license/xiit02/hwcloud)](LICENSE)
[![LINUX DO](https://img.shields.io/badge/Community-LINUX%20DO-1f2937)](https://linux.do)

> 面向 **Windows 桌面 / 云电脑** 与 **Linux Docker / NAS** 的华为云开发者成长中心任务自动化、会话保活与通知控制台。

Go 编写，内嵌 Web 控制台，支持 Windows 托盘运行与 Linux Docker 部署。

---

## 核心特性

- **多账号管理**：独立会话与浏览器 Profile，支持会话保活和自动重登。同一手机号关联多个华为云账号时，可分别保存各账号的唯一华为登录名；自动重登按已保存身份选择账号，无法唯一匹配时保留人工处理。
- **定时巡航**：每日主巡航、兜底补漏、周/月任务补齐与全跳过静默模式，无需另配系统定时任务。
- **按账号选择任务**：在「定时巡航 → 任务选择」分别开关每日签到、浏览体验、GitCode 任务及每月作品发布等任务，支持“仅签到”“关闭 GitCode 任务”等快捷配置及多账号一键 **「应用到全部账号」**；保存后，一键执行、定时巡航和周月补齐统一跳过关闭项。原有任务保持默认开启，码道签到需主动启用；关闭项不计入失败和完成进度。
- **GitCode 管理**：先验证账密再保存，独立核对 Agent、AI 云原生、鸿蒙三站 OAuth 绑定，支持会话令牌缓存预热与断连重试。
- **码道签到与积分**：可按账号启用码道每日签到；总览中分别显示成长中心积分和码道活动剩余积分，点击「刷新积分」更新当前账号的积分快照。
- **界面与日志优化**：优化总览积分卡片的信息层级，并精简每日任务完成日志中的重复汇总。
- **九种通知通道**：飞书、邮箱 SMTP、钉钉、企业微信、Telegram、Bark、PushPlus、Server酱、通用 Webhook（支持自定义方法/模板/请求头与 HMAC-SHA256 签名），支持独立启停和试发；统一区分完成、待同步、失败与待人工，突出异常明细，并分别展示成长中心及码道积分。待同步不代表平台已确认完成。
- **跨平台部署**：Windows 托盘与开机自启；Linux Docker 内置 Chromium 和受登录保护的 noVNC。

---

## 任务覆盖清单

> 以下是默认支持清单；以华为云实际任务清单为准。自动化需账号会话有效、必要绑定已完成且没有待人工安全验证，积分可能延迟同步。

| 周期 | 任务项 | 自动化支持 | 说明 |
| :--- | :--- | :---: | :--- |
| 每日 | 每日签到 (+10) | ✅ | 纯 API |
| 每日 | 体验 AI DevSpace (+30) | ✅ | 浏览器自动化 |
| 每日 | 浏览鸿蒙案例 (+10) | ✅ | 协议/浏览器自动化 |
| 每日 | Star 鸿蒙案例代码仓 (+30) | ✅ | 需绑定 GitCode |
| 每日 | 体验 AI 云原生实践案例 (+30) | ✅ | 无需安装本地码道 IDE |
| 每日 | 码道每日签到 | ✅ | 按账号启用，积分独立显示 |
| 每周 | Star Agent 实践代码仓 (+50) | ✅ | 需绑定 GitCode |
| 每周 | 给 Agent 实践仓提 Issue (+60) | ✅ | 支持 `data/issue_feature.md` 自定义内容 |
| 每周 | 鸿蒙云端实践案例 (+100) | ✅ | 使用免费体验版，按 35 天自动轮换不同案例 |
| 每周 | 给 AI 云原生实践中心提 Issue (+60) | ✅ | 需绑定 GitCode |
| 每月 | 作品展览馆发布作品 (+200) | ✅ | AI 创作与提交；审核结果以平台为准 |
| 一次性 | Star Grape 开源仓 / ICT 创新赛 | ⚠️ | 涉及 GitHub 绑定或实名授权时需人工处理 |

---

## 部署方式一：Windows 桌面 / 云电脑（最省心）

1. 前往本仓库的 **[Releases 下载页](https://github.com/xiit02/hwcloud/releases/latest)** 下载 `cloudgrow-win-amd64.zip`，解压到纯英文路径（例如 `D:\cloudgrow-win`）。
2. 确保本机已安装 Google Chrome（或 Edge）。
3. 直接双击 **`cloudgrow.exe`**，程序会无黑框驻留右下角系统托盘并自动打开 `http://127.0.0.1:8899`。
4. 首次访问设置本地管理员账号密码。
5. 进入 **「账号与会话」→「+ 添加华为云账号」→「Chrome 直接登录」**，扫码或账密登录（建议勾选「信任此浏览器」）。
6. 如需执行 Star / 提 Issue 任务，点击账号卡片的 **「GitCode」** 登录并核对华为云绑定状态。
7. 如需掉线/日报通知，前往 **「通知推送」** 按需配置飞书、邮箱 SMTP、钉钉、企业微信、Telegram、Bark、PushPlus、Server酱 或通用 Webhook 并一键测试发送。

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
docker compose -p cloudgrow up -d --build
```

已有源码时，在源码目录执行最后一条命令即可。

> **国内构建加速**：将 `docker-compose.yml` 中现有的 `USE_CN_MIRROR: "0"` 改为 `"1"`，按需启用 `GOPROXY`，再执行 `docker compose -p cloudgrow up -d --build`。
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
| `CLOUDGROW_HOME` | 自动探测（Docker 为 `/data`） | 数据根目录；建议显式设置。未设置时沿当前/可执行目录祖先查找运行数据标记，最后退回程序目录 |
| `HWCLOUD_HOME` | 空 | 旧名称，优先级低于 `CLOUDGROW_HOME` |
| `HWCLOUD_ACCOUNT` | 空 | CLI 默认账号，显式账号上下文优先 |
| `CLOUDGROW_ADDR` | `127.0.0.1:8899`（Docker 为 `0.0.0.0:8899`） | Web 面板监听地址 |
| `CHROME_PATH` / `CHROMIUM_PATH` | 自动探测 | 自定义 Chrome / Chromium 可执行文件路径 |
| `PLAYWRIGHT_DRIVER_PATH` | 自动探测内置驱动 | 指定 `playwright-driver` 目录 |
| `TZ` | `Asia/Shanghai` | 定时巡航时区 |

---

## 部署方式三：源码编译

要求：Go 1.23.1+。前端检查需要 Node.js 18+；普通构建使用 `CGO_ENABLED=0`，无需 GCC / MinGW。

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

### 构建与验证

```bash
go build ./cmd/... ./internal/...
go test -count=1 ./cmd/... ./internal/...
go vet ./cmd/... ./internal/...
node --check internal/web/static/app.js
node --test scripts/tests/*.test.cjs
```

运行 `go test -race` 还需安装对应平台的 C 工具链。

---

## 自动发版与 CI/CD

- **[CI](.github/workflows/ci.yml)**：Go 单测、前端回归、跨平台编译和 Docker 启动检查。
- **[Release](.github/workflows/release.yml)**：推送 `v*` 标签或手动触发，生成 Windows/Linux 发布包、校验和及多架构 Docker 镜像。发布说明按对应版本从 [更新日志](CHANGELOG.md) 生成。

维护者可用 Python 3 预览发布说明：

```bash
python scripts/release_notes.py --tag v3.2.6 --repo xiit02/hwcloud --output release-notes.md
```

---

## 使用须知

- **GitCode 登录与绑定不同**：三站已绑定不代表本机已登录。新账密验证成功才保存，失败保留原配置；删除本地数据不会解除远端绑定。
- 会话过期或平台风控时可能需要滑块、短信等人工验证。Docker 用户可通过 noVNC 完成，不能保证全程免验证。
- 绑定查询失败表示状态暂时未知，可稍后重试，不必据此重复授权。任务提交成功后，积分同步或作品审核仍可能需要等待。

## 隐私与安全说明

- 账号会话、密码和推送配置保存在本地数据目录；部分敏感字段为明文，**请保护数据目录及备份，勿提交到公开仓库**。
- 登录、任务和通知会向对应平台或所选推送服务发送必要数据。可选 Camoufox/验证码服务还可能接收认证信息或图片，启用前请确认服务可信。
- 分享日志前请脱敏；对外部署建议使用 HTTPS，并限制管理端口的访问范围。

---

## 社区与致谢

感谢 **[LINUX DO](https://linux.do)** 开源技术社区与各位佬友的支持和交流，欢迎访问：[https://linux.do](https://linux.do)

---

## 免责声明与许可

本项目仅供个人学习 Go、Playwright 自动化及提高日常开发效率使用，请遵守华为云及 GitCode 等平台服务协议，勿用于任何违规或高频滥用场景。  
基于 **MIT License** 开源，详见 [LICENSE](LICENSE)。
