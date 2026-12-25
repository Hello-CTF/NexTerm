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

NexTerm brings SSH, remote desktops, files, containers, databases, Kubernetes and an AI assistant into one workbench. Use it on its own, or self-host the server to sync between desktop, phone and browser.

## Features

- **Persistent terminals**: keep running when the app closes or the network drops; take them over later, from this or another device, with the missed output
- **Terminal tools**: command blocks, history search and replay, broadcast, splits and layout templates, keyword highlighting, trzsz file transfer
- **Sharing and replay**: give a terminal an expiring preview link, read-only by default, with optional control; share a synced terminal history as an encrypted replay link anyone can watch in a browser without signing in
- **AI assistant**: diagnoses from terminals, files, containers and clusters, and writes wait for you; the MCP server offers the same tools to Claude Code and other clients
- **Voice input**: tap the microphone in the AI input box or a terminal and speak, or use the shortcut to write into other text fields in the app; with several recognition services, hotwords and corrections
- **Everyday ops**: remote file editing and previews, folder upload and download, Docker, MySQL / PostgreSQL / Redis, port forwarding, host monitoring, services and logs
- **Kubernetes**: k9s-style cluster tabs, a multi-cluster overview and cross-cluster search, Helm release views and uninstall
- **Every connection**: SSH, WinRM (PowerShell), Telnet, local shells, managed devices, RDP / VNC; paste an ssh command to add a host, or import from OpenSSH config, Termius, PuTTY, MobaXterm, Xshell, SecureCRT
- **Phones and tablets**: persistent terminals on iPhone, iPad and Android phones, tablets and foldables, with split panes on large screens
- **Self-hosted**: multi-user, two-factor authentication, audit logs, encrypted sync, on SQLite, PostgreSQL, MySQL or MariaDB
- **Nine interface languages**: Simplified and Traditional Chinese, English, Japanese, Korean, German, French, Spanish, Russian

See [Features](docs/features.en.md) for details. By default, sync is not end-to-end encrypted and the server operator can read it: sign in only to servers you trust, over HTTPS (see [Security](docs/security.en.md)). From version 2.1, an account can turn on [end-to-end encryption](docs/e2ee.en.md) in the app. This is a preview without an external cryptographic review; try it with a test account first.

## Install

| Platform | Get it (desktop and Android packages from [Releases](https://github.com/Hello-CTF/NexTerm/releases/latest)) |
| --- | --- |
| iPhone / iPad | [App Store](https://apps.apple.com/app/id6824263774); join [TestFlight](https://testflight.apple.com/join/ds62pzPz) for early builds |
| Windows (amd64 / arm64) | `nexterm-desktop_windows_<arch>_x.y.z.exe` |
| macOS (Apple Silicon / Intel) | `nexterm-desktop_macos_<arch>_x.y.z.dmg` |
| Linux desktop (amd64 / arm64) | `nexterm-desktop_linux_<arch>_x.y.z.deb` |
| Android 8.0+ (arm64) | `nexterm-desktop_android_arm64_x.y.z.apk` |
| Linux server | See [Deploy the server](#deploy-the-server) |

The desktop app checks for updates and verifies their Minisign signature before installing; an update takes effect when the app restarts. A Linux install from the `.deb` package is pointed to the new package instead of replacing system files in place. The Android app also reports new versions; download the APK and install it yourself.

<details>
<summary>Install tips</summary>

- **Windows**: installers are not code-signed; if Windows reports an unknown publisher, choose "More info → Run anyway".
- **macOS**: if macOS cannot verify the developer, choose "Open Anyway" in System Settings → Privacy & Security; if it reports the app is damaged, run `xattr -dr com.apple.quarantine /Applications/NexTerm.app`.
- **Linux desktop**: install with `sudo apt install ./<package>.deb`; it needs GTK 4.14+ and WebKitGTK 6.0, and the `.deb` declares the minimum glibc it requires, so apt refuses older systems. Install `fonts-noto-color-emoji` for color emoji.

</details>

### Uninstalling and erasing data

Uninstalling the desktop app keeps this device's data by default, so a reinstall picks it up again. To erase it, open Settings → Account and sync → Erase this device before you uninstall and choose "Sign out and erase local data". The desktop, Android, iPhone and iPad apps all have it.

- **Deleted**: the hosts, credentials and keys, snippets, AI conversations and memory, settings, logs and caches stored on this device. Its local persistent terminals end.
- **Kept**: data on the server, and files saved to the public Downloads folder on Android or to the Files app on iOS. Downloads that exist only inside the app are deleted.
- **Afterwards**: the desktop app restarts by itself; on a phone or tablet, close NexTerm and open it again.

<details>
<summary>What uninstalling leaves behind on each platform</summary>

- **Windows**: the uninstaller asks whether to delete the data as well. It does not by default, and a silent uninstall never does.
- **Linux and macOS**: removing the `.deb` package or the app does not clean up your home directory. The data is in `~/.config/nexterm`, and the persistent terminal component keeps its state in `~/.local/state/nexterm` (`~/Library/Application Support/NexTerm/shared` on macOS).
- **Android**: the app is excluded from system backup and device-to-device transfer, and uninstalling it deletes its data.
- **iPhone and iPad**: the unlock key in the system Keychain can outlive the app, so erase the data first.

</details>

## Quick start

1. Add an SSH or WinRM asset, or use the built-in "This device" (phones have no local terminal).
2. Initialize the vault in Settings → Credential protection, then save passwords or keys. The protection password only unlocks this device; if you forget it, saved credentials cannot be recovered.
3. Optionally add any OpenAI-compatible model, or a Claude model through the Anthropic Messages API, in Settings → Model.
4. Optionally sign in to a server in Settings → Account and sync to sync across devices.

On phones and tablets, long-press in a terminal to select text, drag the handles at both ends to adjust it, then copy, paste or ask AI. Paste, uploading files or photos, multi-line commands and exporting output are in the ⋯ menu of the terminal toolbar. On a phone in landscape, the arrow at the end of the tab strip opens the sidebar together with the navigation bar.

## Deploy the server

On a glibc-based Linux with systemd (amd64 / arm64), run:

```bash
curl -fsSL https://nexterm.work/install.sh | sudo bash
```

The installer prints the initial password of the `admin` super administrator once. The service listens on `127.0.0.1:8080`: run `ssh -L 8080:127.0.0.1:8080 user@server` and open `http://localhost:8080`, or put an HTTPS reverse proxy in front. Run the same command again to upgrade.

See the [server guide](deploy/systemd/README.md) for upgrades, backup, reverse proxies, external databases, health checks and logging.

## Documentation

| Document | Covers |
| --- | --- |
| [Features](docs/features.en.md) | What each feature does, its scope and limits |
| [Security](docs/security.en.md) | Sync encryption, stored credentials, the server outbound policy, MCP tokens, AI data masking |
| [End-to-end encrypted accounts](docs/e2ee.en.md) | Preview: what the server still sees, keys, adding and losing devices, turning it on and off |
| [Device enrollment](docs/device-agent.en.md) | Installing the device agent, its shell environment and self-upgrade |
| [Server guide](deploy/systemd/README.md) | Install, upgrade, configuration, reverse proxy, backup and troubleshooting |
| [Development environment](deploy/dev/README.md) | Toolchain, a local server and the test databases |

## Development

```bash
pnpm install && pnpm build && go build ./...
task check
```

See [AGENTS.md](AGENTS.md) for the toolchain, testing, and collaboration rules.

## License

[MIT](LICENSE)
