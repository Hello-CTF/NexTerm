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

- **持久终端**：关闭 App 或断网后继续运行，回来接管并补回输出，支持多设备实时同步改名、静音与全屏状态
- **终端工具**：命令块、历史搜索与回放、命令广播、分屏与布局模板、关键词高亮、trzsz 文件传输
- **分享与回放**：终端可生成限时预览链接（默认只读，可授予控制）；已同步的终端历史可分享为加密回放链接，无需登录即可在浏览器观看
- **AI 助手**：读取终端、文件、容器和集群排查问题，写操作经你确认；支持可选本地 AI 信息脱敏模型，也可通过 MCP 服务器开放工具给 Claude Code 等客户端
- **语音输入**：在 AI 输入框和终端里点麦克风说话输入，支持多种识别服务、热词与纠错
- **日常运维**：远程文件编辑与图片 / SVG / PDF 手势缩放预览、文件夹上传与下载、Docker、MySQL / PostgreSQL / Redis、端口转发、主机监控、服务与日志
- **Kubernetes**：k9s 风格的集群标签页、多集群总览与跨集群搜索、Helm release 查看与卸载
- **连接方式**：SSH、WinRM（PowerShell）、Telnet、本机终端、受管设备、RDP / VNC；可粘贴 ssh 命令添加主机，或从 OpenSSH、Termius、PuTTY、MobaXterm、Xshell、SecureCRT 导入
- **手机与平板**：iPhone、iPad 与 Android 手机、平板、折叠屏均支持持久终端、一键 `^C` / 复制粘贴快捷栏、诊断包与下载文件原生系统分享；大屏支持分屏
- **自托管**：多用户、两步验证、审计日志、加密同步，支持 SQLite、PostgreSQL、MySQL、MariaDB
- **多语言界面**：简体中文、繁體中文、English、日本語、한국어、Deutsch、Français、Español、Русский

## 安装

| 平台 | 获取方式（桌面和 Android 安装包见 [Releases](https://github.com/Hello-CTF/NexTerm/releases/latest)） |
| --- | --- |
| iPhone / iPad | [App Store](https://apps.apple.com/app/id6824263774)；抢先体验新版本可加入 [TestFlight](https://testflight.apple.com/join/ds62pzPz) |
| Windows (amd64 / arm64) | `nexterm-desktop_windows_<架构>_x.y.z.exe` |
| macOS (Apple Silicon / Intel) | `nexterm-desktop_macos_<架构>_x.y.z.dmg` |
| Linux 桌面 (amd64 / arm64) | `nexterm-desktop_linux_<架构>_x.y.z.deb` |
| Android 8.0+ (arm64) | `nexterm-desktop_android_arm64_x.y.z.apk` |
| Linux 服务端 | 见[部署服务端](#部署服务端) |

桌面版自动检查更新并在安装前验证 Minisign 签名，重启应用生效；`.deb` 版与 Android 版会提示下载新包自行安装。

<details>
<summary>安装提示</summary>

- **Windows**：安装包无代码签名，提示未知发布者时选择「更多信息 → 仍要运行」。
- **macOS**：无法验证开发者时，在「系统设置 → 隐私与安全性」选择「仍要打开」；提示已损坏时执行 `xattr -dr com.apple.quarantine /Applications/NexTerm.app`。
- **Linux 桌面**：使用 `sudo apt install ./<包名>.deb` 安装，需要 GTK 4.14+ 与 WebKitGTK 6.0；建议安装 `fonts-noto-color-emoji` 显示 emoji。

</details>

<details>
<summary>卸载与清除本机数据</summary>

卸载桌面版默认保留本机数据。如需彻底清除，请在卸载前打开「设置 → 账号与同步 → 清除本机数据」，选择「退出登录并清除本机数据」（桌面与移动端均支持）。

- **会删除**：本机主机、凭据与密钥、片段、AI 对话与记忆、设置、日志、缓存，以及本机持久终端。
- **会保留**：服务端数据，以及已保存到 Android「下载」或 iOS「文件」App 的文件。
- **本机目录**：Linux / macOS 数据位于 `~/.config/nexterm`，持久终端组件状态位于 `~/.local/state/nexterm`（macOS 为 `~/Library/Application Support/NexTerm/shared`）；iOS / iPadOS 建议卸载前先执行清除以清理钥匙串解锁密钥。

</details>

## 快速开始

1. 新建 SSH 或 WinRM 资产，或直接使用内置的「当前设备」（手机上没有本机终端）。
2. 在「设置 → 凭据保护」初始化凭据库后再保存密码或私钥（保护密码仅用于本机解锁，忘记无法恢复）。
3. （可选）在「设置 → 模型」接入任意 OpenAI 兼容模型或 Anthropic Claude 模型。
4. （可选）在「设置 → 账号与同步」登录自托管服务端，在多台设备间加密同步。

## 部署服务端

在带 systemd、基于 glibc 的 Linux（amd64 / arm64）上执行：

```bash
curl -fsSL https://nexterm.work/install.sh | sudo bash
```

安装输出会打印一次超级管理员 `admin` 的初始密码。服务默认仅监听 `127.0.0.1:8080`：可通过 `ssh -L 8080:127.0.0.1:8080 用户@服务器` 本地访问，或在前面配置 HTTPS 反向代理。再次运行同一条命令即可升级。

详细配置（升级、备份、反代、外部数据库、出站策略、MCP 与日志）见 [服务端部署说明](deploy/systemd/README.md)（英文）。

## 设备接入

受管设备通过设备代理（`nexterm-agent`，支持 Linux / macOS / Windows 的 amd64 / arm64）主动外连服务端，无需开放入站端口，提供指标上报、持久终端与文件访问。

1. 超级管理员在「设备管理」配置接入地址并签发一次性接入码。
2. 在目标设备上执行面板给出的一行安装命令（Linux / macOS 无需 root，Windows 使用 PowerShell；脚本按 `SHA256SUMS` 校验后安装并注册开机自启）。
3. 常用命令：`nexterm-agent status`（查看状态与 Shell 环境）、`nexterm-agent update`（带 Minisign 验签与失败自动回滚的自升级）。macOS 如需访问受保护目录，请在「完全磁盘访问权限」中授权 `nexterm-agent`（及提示时的 `nexterm-helper`）。

## 安全说明

- **同步与传输**：同步数据在客户端加密上传，服务端只存密文；请仅登录你信任的服务端并始终使用 HTTPS。
- **凭据与密钥**：桌面与移动端使用保护密码或系统级保护（DPAPI / Keychain / 生物识别），保护密码忘记无法恢复；服务端 `/etc/nexterm/master.key` 保护浏览器模式凭据，请务必单独备份。
- **访问与出站控制**：`--auth off` 绝不能用于公网；多用户服务端默认拒绝连接服务器本机与云元数据地址，可在「设置 → 账号与同步 → 用户管理 → 出站连接」按需调整。
- **更新与脱敏**：桌面端与设备代理更新前均校验 Minisign 签名；AI 信息脱敏默认关闭，可在设置中下载本地纯 Go 推理模型开启（图片不脱敏）。

## 开发与配置文档

| 文档 | 内容 |
| --- | --- |
| [服务端部署说明](deploy/systemd/README.md) | 服务端安装、升级、反代、数据库、出站策略、MCP 与排错 |
| [开发环境](deploy/dev/README.md) | 工具链、本地服务端与测试数据库 |
| [AGENTS.md](AGENTS.md) | 工具链、测试与协作规范 |

```bash
pnpm install && pnpm build && go build ./...
task check
```

## License

[MIT](LICENSE)
