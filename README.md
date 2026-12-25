<div align="center">

<img src="website/public/brand/nexterm-mark-128.png" width="88" alt="NexTerm" />

# NexTerm

**一个可自托管的工作台，管好每一台服务器。**

[![Website](https://img.shields.io/badge/%E5%AE%98%E7%BD%91-nexterm.work-516cd6)](https://nexterm.work/)
[![Release](https://img.shields.io/github/v/release/Hello-CTF/NexTerm?color=516cd6)](https://github.com/Hello-CTF/NexTerm/releases/latest)
[![App Store](https://img.shields.io/badge/App%20Store-iOS%20%2F%20iPadOS-516cd6)](https://apps.apple.com/app/id6824263774)
![License](https://img.shields.io/badge/license-MIT-green)

**中文** | [English](README_EN.md) · [官网与在线演示](https://nexterm.work/) · [下载](#安装) · [部署服务端](#部署服务端)

</div>

<picture>
  <source media="(prefers-color-scheme: light)" srcset="website/public/images/shell-light.jpg" />
  <img src="website/public/images/shell-dark.jpg" alt="NexTerm 的终端与命令块界面（示例数据）" />
</picture>

NexTerm 把 SSH、远程桌面、文件、容器、数据库、Kubernetes 和 AI 助手放进同一个工作台。可以单机使用，也可以自托管服务端，在桌面、手机和浏览器之间同步。

## 核心特性

- **持久终端**：关闭 App 或断网后继续运行，回来接管并补回输出，也可以从另一台设备接管
- **终端工具**：命令块、历史搜索与回放、命令广播、分屏与布局模板、关键词高亮、trzsz 文件传输
- **分享与回放**：终端可生成限时的预览链接，默认只读，可授予控制；已同步的终端历史可分享为加密的回放链接，对方无需登录即可在浏览器观看
- **AI 助手**：读取终端、文件、容器和集群排查问题，写操作经你确认；也可以通过 MCP 服务器把这些工具开放给 Claude Code 等客户端
- **语音输入**：在 AI 输入框和终端里点麦克风说话输入，用快捷键还可以写入 App 内的其他文本框；支持多种识别服务、热词和纠错
- **日常运维**：远程文件编辑与预览、文件夹上传与下载、Docker、MySQL / PostgreSQL / Redis、端口转发、主机监控、服务与日志
- **Kubernetes**：k9s 风格的集群标签页、多集群总览与跨集群搜索、Helm release 查看与卸载
- **连接方式**：SSH、WinRM（PowerShell）、Telnet、本机终端、受管设备、RDP / VNC；可粘贴 ssh 命令添加主机，或从 OpenSSH 配置、Termius、PuTTY、MobaXterm、Xshell、SecureCRT 导入主机
- **手机与平板**：iPhone、iPad 和 Android 手机、平板、折叠屏都能使用持久终端；大屏可以分屏
- **自托管**：多用户、两步验证、审计日志、加密同步，支持 SQLite、PostgreSQL、MySQL、MariaDB
- **多语言界面**：简体中文、繁體中文、English、日本語、한국어、Deutsch、Français、Español、Русский

完整功能见[功能说明](docs/features.md)。同步默认不是端到端加密，服务端运营者可以读取，请只登录你信任的服务端并使用 HTTPS，详见[安全说明](docs/security.md)。从 2.1 版起，账号可以在 App 中开启[端到端加密](docs/e2ee.md)。这是预览功能，尚未经过外部密码学专家审查，请先用测试账号试用。

## 安装

| 平台 | 获取方式（桌面和 Android 安装包见 [Releases](https://github.com/Hello-CTF/NexTerm/releases/latest)） |
| --- | --- |
| iPhone / iPad | [App Store](https://apps.apple.com/app/id6824263774)；抢先体验新版本可加入 [TestFlight](https://testflight.apple.com/join/ds62pzPz) |
| Windows (amd64 / arm64) | `nexterm-desktop_windows_<架构>_x.y.z.exe` |
| macOS (Apple Silicon / Intel) | `nexterm-desktop_macos_<架构>_x.y.z.dmg` |
| Linux 桌面 (amd64 / arm64) | `nexterm-desktop_linux_<架构>_x.y.z.deb` |
| Android 8.0+ (arm64) | `nexterm-desktop_android_arm64_x.y.z.apk` |
| Linux 服务端 | 见[部署服务端](#部署服务端) |

桌面版自动检查更新，安装前验证 Minisign 签名，更新在重启应用时生效；通过 `.deb` 安装的 Linux 版本会提示下载新的软件包，不在应用内替换系统文件。Android 版同样会提示新版本，下载 APK 后自行安装。

<details>
<summary>安装提示</summary>

- **Windows**：安装包没有代码签名，提示未知发布者时选择「更多信息 → 仍要运行」。
- **macOS**：无法验证开发者时，在「系统设置 → 隐私与安全性」选择「仍要打开」；提示已损坏时执行 `xattr -dr com.apple.quarantine /Applications/NexTerm.app`。
- **Linux 桌面**：用 `sudo apt install ./<包名>.deb` 安装；需要 GTK 4.14+ 与 WebKitGTK 6.0，`.deb` 声明了所需的最低 glibc，系统不满足时 apt 会拒绝安装。建议安装 `fonts-noto-color-emoji` 以正常显示 emoji。

</details>

### 卸载与清除数据

卸载桌面版默认保留本机数据，便于重新安装。要清除数据，请在卸载前打开「设置 → 账号与同步 → 清除本机数据」，选择「退出登录并清除本机数据」。桌面版、Android、iPhone 和 iPad 都有此功能。

- **会删除**：本机保存的主机、凭据与密钥、片段、AI 对话与记忆、设置、日志和缓存。本机的持久终端也会结束。
- **会保留**：服务端上的数据，以及保存到 Android 公共「下载」文件夹或 iOS「文件」App 的文件。仅存在于应用内部的下载会删除。
- **清除之后**：桌面版自动重启；手机和平板应用需要关闭后重新打开。

<details>
<summary>各平台卸载后留下的数据</summary>

- **Windows**：卸载程序会询问是否同时删除数据，默认不删除，静默卸载从不删除。
- **Linux 和 macOS**：卸载 `.deb` 或删除应用不会清理用户目录。数据位于 `~/.config/nexterm`，持久终端组件的状态位于 `~/.local/state/nexterm`（macOS 为 `~/Library/Application Support/NexTerm/shared`）。
- **Android**：不参与系统备份和设备间迁移，卸载即删除应用数据。
- **iPhone 和 iPad**：卸载后，系统钥匙串中的解锁密钥可能仍然保留，请先清除本机数据。

</details>

## 快速开始

1. 新建 SSH 或 WinRM 资产，或直接使用内置的「当前设备」（手机上没有本机终端）。
2. 在「设置 → 凭据保护」初始化凭据库，再保存密码或私钥。保护密码只用于本机解锁，忘记后已保存的凭据无法恢复。
3. （可选）在「设置 → 模型」接入任意 OpenAI 兼容模型，或通过 Anthropic Messages API 接入 Claude 模型。
4. （可选）在「设置 → 账号与同步」登录服务端，在多台设备间同步。

手机和平板上，在终端里长按即可选中文字，拖动两端手柄调整范围，再复制、粘贴或交给 AI；粘贴、上传文件或照片、多行命令、导出输出等操作在终端工具栏的「⋯」菜单里。手机横屏时，从标签栏右端的箭头打开侧栏，导航栏会一起出现。

## 部署服务端

在带 systemd、基于 glibc 的 Linux（amd64 / arm64）上执行：

```bash
curl -fsSL https://nexterm.work/install.sh | sudo bash
```

安装输出会打印一次超级管理员 `admin` 的初始密码。服务默认只监听 `127.0.0.1:8080`：执行 `ssh -L 8080:127.0.0.1:8080 用户@服务器` 后打开 `http://localhost:8080`，或在前面放一个 HTTPS 反向代理。再次运行同一条命令即可升级。

升级、备份、反向代理、外部数据库、健康检查和日志见[服务端部署说明](deploy/systemd/README.md)（英文）。

## 文档

| 文档 | 内容 |
| --- | --- |
| [功能说明](docs/features.md) | 各功能的用法、范围和限制 |
| [安全说明](docs/security.md) | 同步加密、凭据保存、服务端出站策略、MCP 令牌、AI 信息脱敏 |
| [端到端加密账号](docs/e2ee.md) | 预览功能：服务端仍能看到什么、密钥、添加和丢失设备、开启与关闭 |
| [设备接入](docs/device-agent.md) | 设备代理的安装、Shell 环境和自升级 |
| [服务端部署说明](deploy/systemd/README.md) | 安装、升级、配置、反向代理、备份与排错 |
| [开发环境](deploy/dev/README.md) | 工具链、本地服务端和测试数据库 |

## 开发

```bash
pnpm install && pnpm build && go build ./...
task check
```

工具链、测试与协作约定见 [AGENTS.md](AGENTS.md)。

## License

[MIT](LICENSE)
