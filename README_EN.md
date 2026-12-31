<div align="center">

<img src="website/public/brand/nexterm-mark-128.png" width="88" alt="NexTerm" />

# NexTerm

**One self-hostable workbench for every server you run.**

[![Website](https://img.shields.io/badge/website-nexterm.work-516cd6)](https://nexterm.work/)
[![Release](https://img.shields.io/github/v/release/Hello-CTF/NexTerm?color=516cd6)](https://github.com/Hello-CTF/NexTerm/releases/latest)
[![App Store](https://img.shields.io/badge/App%20Store-iOS%20%2F%20iPadOS-516cd6)](https://apps.apple.com/app/id6824263774)
![License](https://img.shields.io/badge/license-MIT-green)

**English** | [中文](README.md) · [Website and live demos](https://nexterm.work/) · [Download](#install) · [Deploy the server](#deploy-the-server)

</div>

<picture>
  <source media="(prefers-color-scheme: light)" srcset="website/public/images/shell-light.jpg" />
  <img src="website/public/images/shell-dark.jpg" alt="NexTerm terminal with command blocks (sample data)" />
</picture>

NexTerm brings SSH, remote desktops, files, containers, databases, Kubernetes and an AI assistant into one workbench. Use it standalone, or self-host the server to sync between desktop, phone and browser.

## Features

- **Persistent terminals**: keep running when the app closes or the network drops; take over from this or another device with missed output, live rename sync, mute sync and fullscreen mode restoration
- **Terminal tools**: command blocks, history search and replay, broadcast, splits and layout templates, keyword highlighting, trzsz file transfer
- **Sharing and replay**: share an expiring terminal preview link (read-only by default, with optional control) or an encrypted browser replay link of synced terminal history
- **AI assistant**: diagnoses from terminals, files, containers and clusters, with writes waiting for your approval; optional local AI data masking model and built-in MCP server for Claude Code and other clients
- **Voice input**: tap the microphone in the AI composer or terminal and speak, with multiple recognition providers, hotwords and corrections
- **Everyday ops**: remote file editing and pinch/wheel-zoomable image, SVG and PDF previews, folder upload and download, Docker, MySQL / PostgreSQL / Redis, port forwarding, host monitoring, services and logs
- **Kubernetes**: k9s-style cluster tabs, multi-cluster overview and cross-cluster search, Helm release views and uninstall
- **Every connection**: SSH, WinRM (PowerShell), Telnet, local shells, managed devices, RDP / VNC; paste an ssh command or import from OpenSSH, Termius, PuTTY, MobaXterm, Xshell and SecureCRT
- **Phones and tablets**: persistent terminals on iPhone, iPad and Android phones, tablets and foldables, with one-tap `^C` / copy / paste keys, native OS file sharing for diagnostics and downloads, and split panes on large screens
- **Self-hosted**: multi-user, two-factor authentication, audit logs, encrypted sync on SQLite, PostgreSQL, MySQL or MariaDB
- **Nine interface languages**: English, Simplified and Traditional Chinese, Japanese, Korean, German, French, Spanish and Russian

## Install

| Platform | Get it (desktop and Android packages from [Releases](https://github.com/Hello-CTF/NexTerm/releases/latest)) |
| --- | --- |
| iPhone / iPad | [App Store](https://apps.apple.com/app/id6824263774); join [TestFlight](https://testflight.apple.com/join/ds62pzPz) for early builds |
| Windows (amd64 / arm64) | `nexterm-desktop_windows_<arch>_x.y.z.exe` |
| macOS (Apple Silicon / Intel) | `nexterm-desktop_macos_<arch>_x.y.z.dmg` |
| Linux desktop (amd64 / arm64) | `nexterm-desktop_linux_<arch>_x.y.z.deb` |
| Android 8.0+ (arm64) | `nexterm-desktop_android_arm64_x.y.z.apk` |
| Linux server | See [Deploy the server](#deploy-the-server) |

The desktop app checks for updates and verifies their Minisign signature before installing; updates apply on restart. `.deb` and Android installs prompt you to download and install the new package.

<details>
<summary>Install tips</summary>

- **Windows**: installers are not Authenticode-signed; choose "More info → Run anyway" on the first launch.
- **macOS**: choose "Open Anyway" in System Settings → Privacy & Security; if macOS reports the app is damaged, run `xattr -dr com.apple.quarantine /Applications/NexTerm.app`.
- **Linux desktop**: install with `sudo apt install ./<package>.deb` (requires GTK 4.14+ and WebKitGTK 6.0); install `fonts-noto-color-emoji` for color emoji.

</details>

<details>
<summary>Uninstalling and erasing local data</summary>

Uninstalling the desktop app keeps local data by default. To erase it first, open Settings → Account and sync → Erase this device and choose "Sign out and erase local data" (available on desktop, Android, iPhone and iPad).

- **Deleted**: local hosts, credentials and keys, snippets, AI conversations and memory, settings, logs, caches and local persistent terminals.
- **Kept**: data on the server, and files already saved to Android's public Downloads folder or the iOS Files app.
- **Local paths**: Linux and macOS store data in `~/.config/nexterm` and persistent terminal component state in `~/.local/state/nexterm` (`~/Library/Application Support/NexTerm/shared` on macOS). On iOS/iPadOS, erase local data before uninstalling to clear the Keychain unlock key.

</details>

## Quick start

1. Add an SSH or WinRM asset, or use the built-in "This device" (phones have no local terminal).
2. Initialize the vault in Settings → Credential protection before saving passwords or keys (the protection password only unlocks this device and cannot be recovered if forgotten).
3. Optionally configure any OpenAI-compatible or Anthropic Claude model in Settings → Model.
4. Optionally sign in to a self-hosted server in Settings → Account and sync to sync across devices.

## Deploy the server

On a glibc-based Linux with systemd (amd64 / arm64), run:

```bash
curl -fsSL https://nexterm.work/install.sh | sudo bash
```

The installer prints the initial password for the `admin` super administrator once. The service listens on `127.0.0.1:8080`: forward it with `ssh -L 8080:127.0.0.1:8080 user@server` or put an HTTPS reverse proxy in front. Run the same command again to upgrade.

See the [server guide](deploy/systemd/README.md) for upgrades, backups, reverse proxies, external databases, outbound policy, MCP and logging.

## Device agent

Managed hosts connect outbound to your server via `nexterm-agent` (Linux / macOS / Windows, amd64 / arm64) without opening inbound ports, providing host metrics, persistent terminals and file access.

1. A super administrator configures the enrollment URL and issues a one-time token under Device management.
2. Run the enrollment command shown in the panel on the target device (no root needed on Linux/macOS; PowerShell on Windows; verified against `SHA256SUMS` and registered as a login service).
3. Useful commands: `nexterm-agent status` (agent and shell environment status) and `nexterm-agent update` (Minisign-verified self-upgrade with automatic rollback on failure). On macOS, grant Full Disk Access to `nexterm-agent` (and `nexterm-helper` if prompted) to access protected folders.

## Security

- **Sync and transport**: synced objects are encrypted on the client so the server stores ciphertext only; sign in only to servers you trust and always use HTTPS.
- **Credentials and keys**: desktop and mobile apps protect credentials with a vault password or OS protection (DPAPI / Keychain / biometrics); forgotten vault passwords cannot be recovered. Back up the server's `/etc/nexterm/master.key` separately to preserve browser-mode credentials.
- **Access and egress**: never expose `--auth off` to the public internet. Multi-user servers refuse cloud metadata endpoints and the server host itself by default; administrators can tune outbound rules under Settings → Account and sync → User management → Outbound connections.
- **Updates and privacy**: desktop and agent updates verify Minisign signatures before installing. Optional AI data masking runs a local pure-Go model (off by default; images are not masked).

## Guides & development

| Document | Covers |
| --- | --- |
| [Server guide](deploy/systemd/README.md) | Install, upgrade, reverse proxy, external databases, outbound policy, MCP and troubleshooting |
| [Development environment](deploy/dev/README.md) | Toolchain, local server and test databases |
| [AGENTS.md](AGENTS.md) | Toolchain, testing and collaboration rules |

```bash
pnpm install && pnpm build && go build ./...
task check
```

## License

[MIT](LICENSE)
