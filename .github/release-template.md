<!-- The changes section is generated at release time by .github/scripts/release-notes.mjs from conventional commits between the previous and current release tags; this template keeps only the hand-written sections below. -->

### Downloads

**Desktop client**

| Platform | File |
|---|---|
| Windows 10/11 x64 | `nexterm-desktop_windows_amd64_*.exe` (NSIS installer, double-click to install) |
| Windows 10/11 ARM64 | `nexterm-desktop_windows_arm64_*.exe` (NSIS installer, double-click to install) |
| macOS (Apple Silicon) | `nexterm-desktop_macos_arm64_*.dmg` (drag into Applications) |
| macOS (Intel) | `nexterm-desktop_macos_amd64_*.dmg` (drag into Applications) |
| Linux amd64 | `nexterm-desktop_linux_amd64_*.deb` (`apt install ./nexterm-desktop_linux_amd64_*.deb`; GTK4 / WebKitGTK 6.0 dependencies are installed automatically) |
| Linux ARM64 | `nexterm-desktop_linux_arm64_*.deb` (`apt install ./nexterm-desktop_linux_arm64_*.deb`; GTK4 / WebKitGTK 6.0 dependencies are installed automatically) |

The Windows installers are not Authenticode-signed, so the first run may show an unknown publisher; in-app updates are still verified with Minisign.

**Mobile**

| Platform | How to get it |
|---|---|
| Android | `nexterm-desktop_android_arm64_*.apk` (install directly on arm64 devices with Android 8.0 or later) |
| iOS / iPadOS | Install from the [App Store](https://apps.apple.com/app/id6824263774), or join [TestFlight](https://testflight.apple.com/join/ds62pzPz) to get new versions early; this release ships no IPA asset. |

**Server (browser access)**

| Use | File |
|---|---|
| Linux server (self-hosted machine or intranet VPS, full browser UI) | `nexterm-server_linux_amd64_*.tar.gz` / `nexterm-server_linux_arm64_*.tar.gz` |

Each architecture ships a single full server package containing the Go server binary (dynamically linked against glibc with no minimum version; musl/Alpine is not supported), the frontend, a systemd unit, an example env file and `install.sh`. To install or upgrade: `curl -fsSL https://nexterm.work/install.sh | sudo bash`. See [Deploy the server in the README](https://github.com/Hello-CTF/NexTerm/blob/master/README_EN.md#deploy-the-server).

**Device agent (nexterm-agent)**

| Platform | File |
|---|---|
| Linux amd64 / ARM64 | `nexterm-agent_linux_amd64_*.tar.gz` / `nexterm-agent_linux_arm64_*.tar.gz` |
| macOS (Apple Silicon / Intel) | `nexterm-agent_macos_arm64_*.tar.gz` / `nexterm-agent_macos_amd64_*.tar.gz` |
| Windows 10/11 x64 | `nexterm-agent_windows_amd64_*.zip` |
| Windows 10/11 ARM64 | `nexterm-agent_windows_arm64_*.zip` |

Each tar.gz holds only the `nexterm-agent` executable and each zip only `nexterm-agent.exe`. To enroll a host, use `install-device.sh` (Linux/macOS) or `install-device.ps1` (Windows PowerShell); the script downloads the matching asset and enrolls the device. An enrolled agent can upgrade itself from the official release by running `nexterm-agent update` on the device (alias `upgrade`; `--check` only checks, `--yes` skips confirmation, `--force` allows a reinstall or downgrade).

The server requires login by default and listens on loopback only; `--auth off` disables accounts and access control and must not be used on the public internet. For public deployment, backups and database options, see [Deploy the server in the README](https://github.com/Hello-CTF/NexTerm/blob/master/README_EN.md#deploy-the-server).

If macOS blocks the first launch, see [Install tips in the README](https://github.com/Hello-CTF/NexTerm/blob/master/README_EN.md#install).
