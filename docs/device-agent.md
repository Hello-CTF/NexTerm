# 设备接入

**中文** | [English](device-agent.en.md) · [返回 README](../README.md)

设备代理让自托管服务端管理一台设备：设备主动外连服务端，上报 CPU、内存、磁盘指标，并提供终端和文件访问。设备无需开放入站端口。

Release 提供 Linux、macOS 和 Windows 的设备代理，各有 amd64 和 arm64 两种架构。

## 接入

1. 超级管理员在「设备管理」配置接入地址，并签发一次性接入码。
2. 在设备上执行面板给出的一行命令：Linux / macOS 用普通用户（不需要 root），Windows 用 PowerShell。脚本按同一版本的 `SHA256SUMS` 校验下载后才安装。
3. 设备代理随用户登录自动启动：Linux 为 systemd 用户服务，macOS 为 launchd，Windows 为登录计划任务。

## 常用命令

| 命令 | 作用 |
| --- | --- |
| `nexterm-agent status` | 查看设备、服务和持久终端组件的状态；加 `--verbose` 还显示当前使用的 Shell 和环境解析结果 |
| `nexterm-agent update` | 升级到最新正式版；`--check` 只检查版本，`--force` 允许重装同一版本或降级 |
| `nexterm-agent update --version <版本>` | 升级到指定版本，也用于在退避期间提前重试 |

## Shell 与环境变量

设备代理在运行时解析账户的登录 Shell 及其环境（先以交互式登录 Shell 读取，失败时退回登录 Shell），不在服务定义里记录安装时的 `SHELL` 或 `PATH`。安装时可用 `--shell <绝对路径>` 指定终端使用的 Shell，`--shell auto` 清除设置并改回账户登录 Shell。

## 自升级

- **触发**：服务端报告协议版本不兼容时，设备代理自动升级到服务端的版本；也可在设备上手动执行 `nexterm-agent update`。下载只来自官方 Release，并在升级前验证 Minisign 签名；未内置签名公钥的开发构建拒绝自升级。
- **替换前自检**：先运行下载的新程序（`nexterm-agent version`），自报版本与目标版本一致才替换，旧程序保留为 `nexterm-agent.nexterm-old`。
- **失败回滚**：新版本须在 120 秒内首次连上服务端，否则自动恢复旧程序，并在「设备管理」中显示为「后台服务出错」。之后服务端再次要求该版本时，第一次失败后等 1 小时再自动重试，每次失败加倍，最长 24 小时。
- **不回滚的情况**：没有安装服务、重启失败，或机器在等待期间重启时，保留新程序。
- **日志**：替换和重启的结果记录在数据目录的 `upgrade.log`。
