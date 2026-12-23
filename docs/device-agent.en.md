# Device enrollment

**English** | [中文](device-agent.md) · [Back to README](../README_EN.md)

The device agent lets the self-hosted server manage a device: the device connects outward to the server, reports CPU, memory and disk metrics, and provides terminal and file access. The device needs no inbound port.

Releases ship the device agent for Linux, macOS and Windows, each on amd64 and arm64.

## Enrollment

1. A super administrator sets the enrollment address in Devices and issues a one-time enrollment code.
2. Run the one-line command shown there on the device: as a regular user on Linux / macOS (no root needed), in PowerShell on Windows. The script installs the download only after checking it against the same release's `SHA256SUMS`.
3. The agent starts automatically at user login: a systemd user service on Linux, launchd on macOS, a logon scheduled task on Windows.

## Commands

| Command | Does |
| --- | --- |
| `nexterm-agent status` | Shows the device, service and persistent terminal component state; `--verbose` adds the shell in use and the resolved environment |
| `nexterm-agent update` | Upgrades to the latest official release; `--check` only checks the version, `--force` allows reinstalling the same version or downgrading |
| `nexterm-agent update --version <version>` | Upgrades to a given version, also to retry sooner during a backoff |

## Shell and environment

The agent resolves the account's login shell and its environment at runtime (through an interactive login shell, falling back to a login shell) and does not record the installing process's `SHELL` or `PATH` in the service definition. Pass `--shell <absolute path>` at install time to choose the shell terminals use, or `--shell auto` to clear it and use the account's login shell.

## Self-upgrade

- **Trigger**: when the server reports an incompatible protocol version, the agent upgrades to the server's version by itself; you can also run `nexterm-agent update` on the device. Downloads come only from the official release and the Minisign signature is verified first; development builds without an embedded signing key refuse to self-upgrade.
- **Self-check before the swap**: the agent runs the downloaded program (`nexterm-agent version`) and replaces only if it reports the target version, keeping the previous program as `nexterm-agent.nexterm-old`.
- **Rollback on failure**: the new version must connect to the server within 120 seconds, otherwise the previous program is restored and Devices shows a background service error. When the server asks for that version again, the agent waits 1 hour after the first failure before retrying by itself, doubling with each further failure up to 24 hours.
- **No rollback**: with no installed service, a failed restart, or a reboot during the wait, the new program is kept.
- **Log**: the replace and restart outcomes are recorded in `upgrade.log` in the data directory.

## macOS permissions

macOS records folder access for a program's path and code signature. When a terminal opens Desktop, Documents, Downloads or another protected folder and the device agent has no permission, macOS asks on the Mac's own screen; the prompt is not visible remotely and the terminal waits.

- **Granting it**: add `nexterm-agent` (the enrollment script installs it in `~/.local/bin` by default) in System Settings → Privacy & Security → Full Disk Access and turn it on. Access given to NexTerm.app does not apply to the device agent. If a prompt names `nexterm-helper`, add that too. Devices shows a notice with the path to add while the device agent lacks this permission.
- **Earlier grants stop matching**: earlier releases of the device agent and the persistent terminal component had no certificate signature, so every update invalidated the grant. After moving to a release signed with the certificate, remove the old entry from the list and add it once more.
