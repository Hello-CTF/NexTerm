# Security

**English** | [中文](security.md) · [Back to README](../README_EN.md)

## What sync encryption covers

Sync objects are encrypted on the client with the account's data key before upload, and the data key is stored on the server wrapped by a key derived from the account password. The server stores only ciphertext and never persists plaintext, so a leaked database or backup does not expose plaintext directly, though a weak password can still be guessed offline.

This is not end-to-end encryption: the password is sent to the server at sign-in, so the server operator, or anyone who can intercept a sign-in request, can use it to decrypt the synced data. Sign in only to servers you trust, over HTTPS.

## Stored credentials

- Desktop and mobile use a protection password or OS-level protection (DPAPI / Keychain), with biometric unlock on mobile and idle auto-lock. The protection password only unlocks this device; if you forget it, saved credentials cannot be recovered.
- In browser mode, credentials are encrypted by the server-side vault protected by its master key, and the server can decrypt them to connect. Back up `/etc/nexterm/master.key`.

## Update signatures

Before installing an update, the desktop app verifies the Minisign signature of `SHA256SUMS` and checks the installer against it; development builds without an embedded signing key still report new versions but refuse to install them. The device agent's self-upgrade verifies the Minisign signature too, and development builds without an embedded signing key refuse to self-upgrade. Windows installers carry no Authenticode signature.

## Server

- `--auth off` disables accounts, administration and device routes; anyone who can reach the listen address can operate the server, so never use it on a public network.
- A multi-user server does not run commands on the server machine or read its files on an account's behalf. See the [server guide](../deploy/systemd/README.md) for reverse proxy and `X-Forwarded-For` trust rules and the scope of login rate limits.
- A VNC connection is unencrypted when the server offers no X.509 TLS, so route it through an SSH host; RDP and VNC TLS certificates are pinned after you confirm the fingerprint once.
- RDP accepts only TLS 1.2 and newer by default; TLS 1.0/1.1 is accepted only when the asset turns on "Allow legacy TLS (1.0/1.1)", meant for old hosts that cannot be upgraded, and such connections are marked legacyTLS in the audit log.

## Server outbound connections

On a server with accounts (the default; open access such as `--auth off` has no policy), the server itself connects to the hosts an account chooses: SSH hosts and their proxies, Telnet, WinRM, databases, RDP/VNC, the Kubernetes API, AI and speech services, reachability probes and Wake-on-LAN. Each of these connections resolves the name on the server, checks every address and dials only an address that passed, again on every reconnect, so DNS rebinding is caught. A host reached through a jump host or managed device is connected from there and is not checked; neither is the host behind an account's own proxy, though the proxy itself is. The desktop and mobile apps have no such policy.

- **Always refused**: link-local and cloud metadata addresses (such as 169.254.169.254), unspecified and IANA special-purpose addresses, numeric host forms such as `127.1`, and "Addresses the server may never connect to" (服务器永远不能连接的地址).
- **Server host refused by default**: loopback and the server's own addresses stay refused until a super administrator turns on "Allow connections to the server host" (允许连接服务器主机). **This breaks multi-user servers upgraded from earlier releases** that reach Ollama or another AI or speech service on `localhost`, SSH into the server itself, or use databases, Telnet or RDP services on the server.
- **Private networks allowed by default**: RFC 1918, ULA and CGNAT addresses are reachable until "Allow connections to private networks" (允许连接私有网络) is turned off.
- **Remote forwards** connect to their target from the server, so they have stricter rules on every server: only public addresses unless "Allow remote forwards to private network targets" (允许远程转发连接私有网络目标) is on, and the server host is always refused. They are checked on every accepted connection, and open forwards are checked again when the settings change.
- **WinRM with Kerberos**: the asset must list its KDC addresses, because the server does not look them up in DNS; each KDC is checked again for every ticket, and KDC connections do not use the proxy, so they need direct access to the KDC port (88 unless the address names another).
- **The server's environment proxy** (`HTTPS_PROXY` and similar) belongs to the operator. AI, speech and Kubernetes requests through it are checked by name first, but the proxy then resolves the name itself. "Send HTTPS requests through the server's proxy to the checked address" (将经由服务器代理的 HTTPS 请求发往检查过的地址, off by default) pins HTTPS through an `http://` proxy to the checked IP; a proxy that allows traffic by domain name refuses that. Names the server cannot resolve are refused unless "Let the server's proxy resolve names this server cannot" (允许服务器的代理解析本服务器无法解析的名称) is on.

A refused name gets one generic message and the detail goes to the server log; only a super administrator is told that an address belongs to the server. See the [server guide](../deploy/systemd/README.md#outbound-connections) for the setting keys.

## MCP server

The MCP server is off by default on the desktop and on the server, and every request needs a bearer token, including requests from `127.0.0.1`. Only the SHA-256 of a token secret is stored, and the secret is shown once. A token's scope limits its client to read-only calls, or makes every operation that needs confirmation wait for you, or follows your AI permission settings; results pass through AI data masking like the assistant's.

- **Desktop**: the setting and tokens stay on this computer and never sync. An `Origin` header is accepted only from the machine itself. Listening on all network interfaces uses plain HTTP, so use it only on a trusted network.
- **Browser mode**: tokens belong to one account and are separate from login sessions, so signing out does not end them. They are revoked when the account's credentials change or an administrator disables or resets it, and refused while the account is disabled, awaiting a password reset, or without two-factor authentication when the administrator requires it. A super administrator turns the endpoint on and can revoke any token. Wrong secrets are rate limited per client address, answered with 429 once an address keeps guessing, and recorded in the audit log.

## AI privacy redaction

Off by default. In Settings → AI privacy redaction (AI 信息脱敏), download the latest released `QuantumNous/astrlink-guard` model (FP32 weights, about 147 MB, downloaded from Hugging Face and not bundled), then enable it.

Each model profile can override this switch under Advanced parameters → AI data masking (AI 信息脱敏): follow the global setting, always on, or always off. Always on also needs a chosen local model, otherwise that model's requests are blocked; a model set to always off receives requests in plaintext. The shield button in the AI assistant's input bar turns redaction on or off for the current conversation only, from its next message, ahead of the model profile and the global switch; a run restored after a restart keeps the choice it started with.

- When enabled, an unavailable model or runtime blocks requests instead of sending plaintext; images and other non-text content are not redacted and go to the AI provider unchanged; detection can miss sensitive information.
- Placeholders stay stable within a conversation, and responses and tool arguments are restored automatically.
- Inference runs in a pure-Go engine built into the app, with no native runtime library, on every platform the app supports.
- Detection runs on the device running AI, or on the server in browser mode.

The implementation reuses [AstrLink](https://github.com/Calcium-Ion/AstrLink); see the [source and license notice](../internal/ai/privacy/third_party/ASTRLINK_NOTICE.md).
