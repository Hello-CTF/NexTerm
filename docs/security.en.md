# Security

**English** | [中文](security.md) · [Back to README](../README_EN.md)

## Key points

- Synced data is encrypted on the client, but by default sync is **not end-to-end encrypted**: sign in only to servers you trust, over HTTPS.
- With version 2.1, an account can turn on [end-to-end encryption](#end-to-end-encrypted-accounts-preview), a preview that is off by default.
- The protection password only unlocks this device; if you forget it, saved credentials cannot be recovered.
- On the server, `/etc/nexterm/master.key` protects the credentials saved in browser mode. Back it up separately.
- `--auth off` lets anyone who can reach the listen address operate the server. Never use it on a public network.

## What sync encryption covers

Sync objects are encrypted on the client with the account's data key before upload, and the data key is stored on the server wrapped by a key derived from the account password. The server stores only ciphertext and never persists plaintext, so a leaked database or backup does not expose plaintext directly, though a weak password can still be guessed offline.

This is not end-to-end encryption: the password is sent to the server at sign-in, so the server operator, or anyone who can intercept a sign-in request, can use it to decrypt the synced data. This applies to every account that has not turned on end-to-end encryption.

## End-to-end encrypted accounts (Preview)

Needs version 2.1, at present available as a release candidate, but not yet for iPhone and iPad. Off by default, turned on per account in the desktop and mobile apps. It has not been reviewed by outside cryptography experts; try it with a test account first. [End-to-end encrypted accounts](e2ee.en.md) explains how to use it.

- **Protected**: synced data that approved devices write after the switch. The server operator, a stolen database or an intercepted sign-in cannot open it, because the keys exist only on approved devices and in the account key you keep.
- **Still visible to the server**: account name, sign-in times and addresses, devices, the number, size and change times of items, and the audit log. Data of managed devices, streams the server relays from them, and terminals shared with registered users are readable by the server.
- **Not prevented**: the server can refuse service, hold back changes or delete data. If it hides the switch, a device that has not yet seen the account encrypted keeps sending data the server can read, so approve your other devices soon. Whoever has the sign-in password can still sign in and manage the account.
- **No recovery by the operator**: without the account key and without an approved device the data is gone. An administrator can end the sessions and clear the two-factor binding, but not open the data.
- **Older copies**: backups and logs from before the switch, and what AI providers received, are not protected by it. Change important passwords and keys after the switch.
- **Browser workspace**: what was created in browser mode stays on the server in readable form until the user moves or deletes it. Some of it, such as the audit log and which hosts were connected to (ids and checksums), stays readable even then.
- **Browser**: it holds no keys and can only manage an encrypted account. Never type an account key on a website.
- **Keys on the device**: unless saved credentials are protected with a password, whoever can read the app's files can also read the keys.
- **Turning it off**: the server can read the synced data again.

## Stored credentials

- **Desktop and mobile**: a protection password or OS-level protection (DPAPI / Keychain), with biometric unlock on mobile and idle auto-lock.
- **Biometric unlock**: the protection password is stored so that only a successful system prompt releases it: in the iOS Keychain, or encrypted with an Android Keystore key (in StrongBox where the device has it). Changing the enrolled faces or fingerprints invalidates it, and you unlock with the password. On an Android 11 or later device without a strong fingerprint or face sensor, the screen lock releases the key instead. An Android enrollment from an earlier version is converted at the next unlock; a device that cannot create such a key keeps the earlier protection.
- **Browser mode**: credentials are encrypted by the server-side vault protected by its master key, and the server can decrypt them to connect.

## Update signatures

- **Desktop**: before installing an update, the app verifies the Minisign signature of `SHA256SUMS` and checks the installer against it. Development builds without an embedded signing key still report new versions but refuse to install them.
- **Device agent**: self-upgrade verifies the Minisign signature too; development builds without an embedded signing key refuse to self-upgrade.
- **Key kind**: the updater and the agent read Ed25519 keys only. For builds you sign yourself, create the pair with `minisign -G -E -W`: without `-E`, minisign 2 creates SLH-DSA keys, which release builds refuse. Installed apps and agents trust only the key they were built with, so after a change of the key they need one manual installation.
- **Windows**: installers carry no Authenticode signature.

## Server and remote desktops

- A multi-user server does not run commands on the server machine or read its files on an account's behalf. See the [server guide](../deploy/systemd/README.md#reverse-proxy-and-https) for reverse proxy and `X-Forwarded-For` trust rules and the scope of login rate limits.
- RDP and VNC TLS certificates are pinned after you confirm the fingerprint once. A VNC connection is unencrypted when the server offers no X.509 TLS, so route it through an SSH host.
- RDP accepts only TLS 1.2 and newer by default. TLS 1.0/1.1 is accepted only when the asset turns on "Allow legacy TLS (1.0/1.1)", meant for old hosts that cannot be upgraded, and such connections are marked legacyTLS in the audit log.

## Server outbound connections

On a server with accounts (the default), the server itself connects to the hosts an account chooses: SSH hosts and their proxies, Telnet, WinRM, databases, RDP/VNC, the Kubernetes API, AI and speech services, reachability probes and Wake-on-LAN. Every connection, reconnects included, resolves the name on the server, checks every address and dials only an address that passed, so DNS rebinding is caught.

Not checked: hosts reached through a jump host or managed device (they connect from there), hosts behind an account's own proxy (the proxy itself is checked), open-access servers such as `--auth off`, and the desktop and mobile apps.

| Rule | Default | Covers |
| --- | --- | --- |
| Always refused | — | Link-local and cloud metadata addresses (such as 169.254.169.254), unspecified and IANA special-purpose addresses, numeric host forms such as `127.1`, and "Addresses the server may never connect to" |
| "Allow connections to the server host" | Off | While off, loopback and the server's own addresses are refused |
| "Allow connections to private networks" | On | RFC 1918, ULA and CGNAT addresses |
| "Allow remote forwards to private network targets" | Off | Remote forwards connect to their target from the server, on every server: public addresses only by default, and the server host is always refused; each accepted connection is checked, and open forwards are checked again when the settings change |

> [!WARNING]
> **Multi-user servers upgraded from earlier releases are affected**: reaching Ollama or another AI or speech service on `localhost`, SSH into the server itself, or databases, Telnet or RDP services on the server are refused until a super administrator turns on "Allow connections to the server host".

- **WinRM with Kerberos**: the asset must list its KDC addresses, because the server does not look them up in DNS; each KDC is checked again for every ticket. KDC connections do not use the proxy, so they need direct access to the KDC port (88 unless the address names another).
- **The server's environment proxy** (`HTTPS_PROXY` and similar) belongs to the operator. AI, speech and Kubernetes requests through it are checked by name first, then the proxy resolves the name itself. "Send HTTPS requests through the server's proxy to the checked address" (off by default) pins HTTPS through an `http://` proxy to the checked IP, which a proxy that allows traffic by domain name refuses. Names the server cannot resolve are refused unless "Let the server's proxy resolve names this server cannot" is on.
- **Error messages**: a refused name gets one generic message and the detail goes to the server log; only a super administrator is told that an address belongs to the server.

See the [server guide](../deploy/systemd/README.md#outbound-connections) for the setting keys.

## MCP server

The MCP server is off by default on the desktop and on the server. Every request needs a bearer token, including requests from `127.0.0.1`. A token secret is shown once, and only its SHA-256 is stored. A token's scope limits its client to read-only calls, or makes every operation that needs confirmation wait for you, or follows your AI permission settings; results pass through AI data masking like the assistant's.

- **Desktop**: the setting and tokens stay on this computer and never sync; an `Origin` header is accepted only from the machine itself. Listening on all network interfaces uses plain HTTP, so use it only on a trusted network.
- **Browser mode**: tokens belong to one account and are separate from login sessions, so signing out does not end them. They are revoked when the account's credentials change, when it turns on end-to-end encryption, or when an administrator disables or resets it, and refused while the account is disabled, awaiting a password reset, or without two-factor authentication when the administrator requires it. Wrong secrets are rate limited per client address, answered with 429 once an address keeps guessing, and recorded in the audit log.

## AI data masking

Off by default. In Settings → AI data masking, download the latest released `QuantumNous/astrlink-guard` model (FP32 weights, about 147 MB, downloaded from Hugging Face and not bundled), then enable it.

- **Precedence**: the shield button in the AI assistant's input bar applies to the current conversation only, from its next message, and wins; next comes the model profile's Advanced parameters → AI data masking (follow the global setting, always on, or always off); last the global switch. Always on also needs a chosen local model, otherwise that model's requests are blocked; a model set to always off receives requests in plaintext. A run restored after a restart keeps the choice it started with.
- **No fallback to plaintext**: when enabled, an unavailable model or runtime blocks requests.
- **Limits**: images and other non-text content are not masked and go to the AI provider unchanged; detection can miss sensitive information.
- **Restoring**: placeholders stay stable within a conversation, and responses and tool arguments are restored automatically.
- **Where it runs**: on the device running AI, or on the server in browser mode. Inference runs in a pure-Go engine built into the app, with no native runtime library, on every supported platform.

The implementation reuses [AstrLink](https://github.com/Calcium-Ion/AstrLink); see the [source and license notice](../internal/ai/privacy/third_party/ASTRLINK_NOTICE.md).
