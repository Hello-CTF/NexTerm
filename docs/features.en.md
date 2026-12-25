# Features

**English** | [中文](features.md) · [Back to README](../README_EN.md)

What NexTerm does, where to set it up and what the limits are, by area. The images use sample data; try the live demos on the [website](https://nexterm.work/).

**Platform differences**: phones and tablets (Android, iOS, iPadOS) have no local terminals and do not serve MCP. They have no SSH agent, so they can neither sign in with one nor forward it, and iOS and iPadOS cannot run a ProxyCommand; editing such a host on a phone keeps the setting. Browser mode means using NexTerm in a browser through the self-hosted server; an [end-to-end encrypted account](e2ee.en.md) can only be managed there.

**Links**: "Copy asset link" and "Copy link" on the host detail page give `nexterm://` links that open the asset or the host in the desktop, Android, iPhone and iPad apps. While the app is locked, a link waits until you unlock.

## Terminals

- **Persistent terminals**: keep running after you close the tab, quit the app or lose the network. Take them over or end them from Background sessions, or re-attach from any signed-in device with the missed output replayed. Supported for desktop local terminals and, once enabled, SSH and managed-device sessions. The desktop, Android, iOS and iPadOS apps and the server all carry the persistent terminal component and install it on a new SSH host when they connect, with no separate download. A terminal opened while the persistent terminal component is not ready is a temporary terminal, with the reason shown; a temporary terminal ends on disconnect.
- **Many devices**: several devices can watch and type into one terminal at once. To see a computer's local terminals from a phone, turn on "Expose local terminals to server accounts" on that computer. This hands its command line, as the current user, to the server account's administrators, so enable it only for a server you trust.
- **Terminal tools**: command blocks (with one-click AI explanation of errors), searchable history and replay (export as asciicast or plain text), broadcast, multi-step snippets, nestable splits and layout templates, a jump palette (Ctrl/Cmd+Shift+P), link and file path detection, quick select, copy mode, and a session sidebar (ports, recent files, commands, an optional host monitor). Production hosts are outlined in red.
- **Session status**: badges, the header inbox and system notifications point at the sessions that need you, based on terminal bells, program notifications and rules you save, never guessed from the screen. The Terminal overview is a status wall, and OSC 9;4 progress shows as a ring. Which notification types pop a system notification syncs with the account; whether this device shows system notifications stays on it. Phones ask for the notification permission with the first notification, and send none once the system has suspended the app.
- **Keyword highlighting and appearance**: highlight output by text or regex under Settings → Terminal (off by default); pick a dark and a light color scheme, and import iTerm2, Windows Terminal and Ghostty/kitty themes. Rules and schemes sync with the account.
- **In-terminal file transfer**: [trzsz](https://trzsz.github.io/) is supported (`trz` to upload, `tsz` to download). Every transfer is confirmed on this device first and never replaces existing files; ZMODEM is not supported. Turn it off under Settings → Terminal → File transfer.
- **Local shells**: a local asset can use a detected shell, or a path with start arguments. Multi-user servers do not offer local assets.
- **Telnet**: for switches, routers and other legacy gear (default port 23); temporary terminals only, and no jump hosts yet. Telnet sends credentials and terminal content as plain text, so use it only on trusted networks.
- **Lock screen**: "Lock NexTerm" hides the interface and blocks input while terminals keep running, and notifications show no content while locked; idle auto-lock is optional. It keeps passers-by away while you are gone; it does not replace the operating system lock screen.

## Sharing and replay

- **Preview links**: a terminal can get a time-limited public "Preview link", read-only by default and revocable at any time; you can "Allow control", see the viewers and "Take back control". A terminal can also be shared with registered users.
- **Replay links**: share a synced terminal history as an expiring replay link anyone can watch in a browser without signing in. The replay is encrypted on your device, the key stays in the link's `#` fragment, the server stores only ciphertext, and keyboard input is left out. Requires the self-hosted server; open the link over HTTPS.
- **Encrypted accounts**: an [end-to-end encrypted account](e2ee.en.md) cannot create preview links or replay links; existing replay links keep working and can be revoked. Sharing a terminal with registered users works in the apps, and the server can read it.

## AI assistant

- **AI workbench**: the global "AI workbench" shows conversations across all hosts and can hold several assistants; an assistant keeps running when you switch workspaces.
- **Tools and confirmation**: 20+ tools for commands, files, Docker and terminal output. Writes show the command or diff before they run; plan mode, per-host and per-path grants, scheduled tasks and long-term memory are available.
- **Permission modes**: read-only, read-write, auto-run and full access. Full access runs everything except forbidden operations, but interception-rule hits still ask, production hosts are treated as auto-run, and scheduled tasks never use it.
- **Steps per answer**: the limit is adjustable in settings (default 999); reaching it pauses the answer with a Continue option. The limit and the run evidence switch sync with the account.
- **Models**: any OpenAI-compatible API, with DeepSeek, Kimi, GLM and Ollama presets, and Claude models through the Anthropic Messages API.
- **Commands from plain words**: in a terminal, press Ctrl+Shift+G (Cmd+I on macOS); the command is typed at the prompt and never run automatically, and production hosts ask again first.
- **Masking**: for optional local AI data masking, see [Security](security.en.md#ai-data-masking).

## Voice input

Tap the microphone in the AI input box or a terminal to speak, or hold it to talk while held. The shortcut (Ctrl+Shift+Space by default, Cmd+Shift+Space on macOS; change it under Settings → Shortcuts) works anywhere in the app window: press to start and stop, hold to talk, Esc cancels a recording. The text goes into the terminal, AI input box or other text field that had focus when you pressed it; when none did, or it has closed since, the text is copied to the clipboard and shown in a floating panel. Password, key and verification code fields are never written to. In a terminal the recognized text is only inserted and never run, unless "Press Enter after inserting" is on. Configure it under Settings → Voice input.

- **Recognition services**: built-in recognition without a key, which is the browser's own in browser mode (only where the browser provides it), Apple's in the macOS, iPhone and iPad apps where the system web view provides it, and the device's speech recognition service in the Android app (the apps for Windows and Linux usually have none); any OpenAI-compatible transcription API, such as OpenAI, Groq, SiliconFlow, Zhipu GLM-ASR or a local Whisper service (recognized after you stop); and real-time Alibaba Cloud Model Studio Qwen3-ASR, Volcano Engine Doubao speech recognition, Deepgram and AssemblyAI. The OpenAI-compatible and Alibaba Cloud services can reuse an AI model profile's endpoint, key and proxy. "Test microphone and recognition service" tries the unsaved settings.
- **Recognition profiles**: keep several profiles (service, key, language and so on), make one the default, and pick one for the AI input box and one for terminals. The single voice setting of earlier versions becomes the default profile.
- **What syncs**: with voice input sync on under Account and sync (on by default), the profiles and the shared options such as hotwords, corrections and AI cleanup sync with the account; profiles holding a key sync only while the credential vault is unlocked. The default profile, the profile picked for each scene, the recording options and the cue sounds stay on each device. In browser mode these settings are per account.
- **Hotwords and corrections**: hotwords, one per line and up to 64, go to the recognition service (except built-in recognition) and to AI cleanup. Corrections, up to 100 pairs, replace recurring misrecognitions; English matches whole words, case-insensitive.
- **Recording options**: the silence threshold, auto-stop on silence, sentence pause, maximum recording length and upload attempts are under "Advanced settings" in the card, collapsed by default.
- **Privacy**: keys are stored encrypted and recording never sends them to the browser (with sync on in browser mode, the browser encrypts the sync data, so keys pass through it then). The built-in recognition hands the audio to the browser vendor, to Apple or to the Android speech service, which may use their servers; Android 12 and later recognizes on the device when it has the language installed, and the recording shows when the audio goes to a service instead. Audio is not saved to disk or logs, and in browser mode it is relayed through your server. AI cleanup sends the recognized text, not the audio. "Use context" is off by default; when on, recent terminal output or conversation text is redacted first, then sent to Volcano Engine and the cleanup model.

## MCP server

External MCP clients such as Claude Code can use the assistant's tools for terminals, hosts, files, Docker, databases and assets over Streamable HTTP. Calls follow your AI permission settings, and operations that need confirmation wait up to 5 minutes for you to allow or deny them in NexTerm. Conversation-only tools (asking you, todo lists, plan mode, reminders and scheduled jobs) are not offered.

| | Desktop | Browser mode |
| --- | --- | --- |
| Turn on | Settings → MCP server, off by default | A super administrator turns on "Allow MCP clients on this server", off by default |
| Address | `127.0.0.1:47821` by default (port 1024-65535); all network interfaces after a warning, over unencrypted HTTP | The server's own address with `/mcp` |
| Tokens | The setting and its tokens stay on this computer and never sync | Each account creates its own under Settings → Account and sync, optionally expiring after 30 days, 90 days or 1 year; calls run as that account and confirmations appear in its open NexTerm app; a super administrator can list and revoke every token |

- **Token scopes**: "Read-only", "Operate (always ask)" (the default) or "Full (follow AI permissions)". A secret is shown only when the token is created or rotated; a rotated secret keeps working for 10 more minutes, and a revoked token stops at once.
- **No MCP endpoint**: the mobile apps, a server without accounts (`--auth off`) and the sync-only peer.
- **Kubernetes**: clusters are visible to MCP clients only where "Allow the AI assistant to read this cluster" is on.
- **Connecting a client**: send the token as `Authorization: Bearer <token>` to the endpoint shown in the card, which also offers a copyable configuration. For Claude Code:

  ```sh
  claude mcp add --transport http nexterm http://127.0.0.1:47821/mcp --header "Authorization: Bearer <token>"
  ```

See [Security](security.en.md#mcp-server) for token handling.

## Everyday operations

- **Files**: SFTP, WinRM and managed-device file browsing with in-place editing; previews of images, PDF, audio/video, Markdown and HTML.
- **File transfers**: several files run at a time per host, with the total progress, speed and remaining time, and failed ones can be retried together. A target file is replaced only once everything has arrived, and in the apps an interrupted transfer can continue where it stopped until the app is closed. A download writes straight into an existing local file that has several hard links or (on macOS and Linux) another owner, or whose folder takes no new files; if it is interrupted, that file is incomplete and the download starts over. A browser downloads a folder as an archive. Android can upload whole folders; a downloaded folder appears there in Downloads/NexTerm with its structure, or stays in the app folder on Android 8 and 9.
- **Containers and databases**: Docker containers, logs, images and Compose (the command is shown before a redeploy); MySQL/MariaDB, PostgreSQL and Redis.
- **Port forwarding**: local forwarding and SOCKS5.
- **Pasting an ssh command**: paste an `ssh` command (such as `ssh -p 2222 deploy@10.0.0.5`) into the jump palette to save it as a host or, in the apps, to connect once without saving. The port, user, key, jump host and common `-o` options are read, and options that are not used are listed.
- **Host import**: from `~/.ssh/config` and Termius (macOS only), and in the apps the SSH sessions of PuTTY, MobaXterm, Xshell and SecureCRT (on Android only PuTTY and MobaXterm files). A preview shows conflicts first; passwords and `.ppk` keys are not imported.
- **Remote desktop**: RDP and VNC open inside NexTerm, directly or through an SSH host or managed device; TLS certificates are pinned after you confirm the fingerprint once. A VNC connection is unencrypted when the server offers no X.509 TLS, so route it through an SSH host.
- **Host diagnostics**: host details show listening ports and processes, run TCP or HTTP connectivity tests, and search the host's recorded terminal output. Ending a process asks first and is audited. Port discovery is off by default.
- **Services and logs**: manage Linux systemd and Windows services (write actions use the production confirmation and are audited), and follow journalctl, files, Docker containers and Windows event logs across hosts.
- **Windows hosts**: WinRM terminals keep variables and the current directory in one PowerShell; batch runs use PowerShell or cmd.

## Kubernetes

- **Cluster tab**: a Kubernetes cluster asset connects directly, through the app's proxy, or through an SSH jump host. Its tab lists every discovered kind, CRDs included, by namespace, and shows YAML, events, pod logs and an exec shell; it can delete, scale and restart rollouts, edit YAML (server-side apply after a dry run) and create objects from YAML. Actions RBAC denies are disabled; on production clusters, changes, exec and port forwards need the typed confirmation and are audited.
- **Connection limits**: kubeconfig credentials work in the desktop and phone apps; exec plugins run only on a computer, and each computer approves them once before they run. Browser mode uses a bearer token or client certificate. Port forwarding to a pod or service is desktop-only.
- **Kubeconfig exec plugins**: a plugin such as `aws`, `gke-gcloud-auth-plugin` or `kubelogin` runs with the environment of your login shell on macOS and Linux, without NexTerm's own `NEXTERM_*` variables. While it waits for a sign-in, the cluster tab shows the device code or prompt it prints, and a failure shows its error output. A plugin that does not finish within 5 minutes is stopped. Plugins that need input in a terminal are not supported.
- **Kubernetes overview**: opened from the jump palette or a cluster's context menu, with one row per cluster: reachability and version, ready nodes, pods not running, Warning events in the last hour and the production badge. It refreshes on demand or every 30 seconds, 1 minute or 5 minutes while visible, and never opens an SSH session or runs an unapproved exec plugin. The overview is kept in layouts.
- **Search across clusters**: finds a name fragment for one kind and namespace (up to 50 hits per cluster, 200 in total); a hit opens the object.
- **Helm releases**: read from Helm's own storage Secrets and ConfigMaps without the helm CLI, so they need list and get permission on secrets. A release shows its supplied and computed values, manifest, notes and a diff between revisions; values under credential keys are hidden. Uninstall first shows a plan in Helm's order (deleted objects, objects kept by `helm.sh/resource-policy: keep`, objects owned by another release; cluster-scoped or out-of-namespace objects need an extra confirmation), deletes the release history only when every object was deleted, and records the result in the audit log. Hooks do not run and rollback is not offered; use the helm CLI for those.
- **AI tools**: `kube_list`, `kube_get`, `kube_logs`, `kube_events`, `kube_describe`, `kube_helm_releases` and `kube_helm_release` are read-only and work only on clusters with "Allow the AI assistant to read this cluster" on (off by default). Secret values, secret-like environment variables and passwords in URLs are redacted before AI data masking runs.

## Devices and self-hosting

- **Managed devices**: enroll the device agent with one command (see [Device enrollment](device-agent.en.md)) for terminals, files and metrics. Devices can alert on CPU, memory and disk thresholds and time offline; alerts appear only in the inbox and desktop notifications, with no email or webhook.
- **Self-hosted server**: multi-user accounts with TOTP two-factor authentication, a credential vault, audit logs and a timeline (exportable as CSV or JSON), on SQLite, PostgreSQL, MySQL or MariaDB. An HTTP, SOCKS4 or SOCKS5 proxy can be set when signing in to a server. In browser mode, terminals and workspaces live on the server.
- **Server outbound connections**: connections a multi-user server opens for an account (SSH, databases, AI and speech services, Kubernetes and others) cannot reach the server host itself unless a super administrator allows it; see [Server outbound connections](security.en.md#server-outbound-connections).
- **Encrypted sync**: hosts, credentials, snippets, appearance, shortcuts, connection templates, hidden hosts, port forwarding rules, custom production environment names, state rules, AI skills and voice input profiles sync by default; AI memory and scheduled jobs are separate opt-ins under Settings → Account and sync. The switches there are per device, and the page lists content your account holds that the device does not sync. Edits are sent within a few seconds, when the app goes to the background and when it returns. By default, sync is not end-to-end encrypted; see [Security](security.en.md#what-sync-encryption-covers) for the scope.
- **End-to-end encrypted accounts (Preview)**: needs version 2.1 or newer and is off by default. Turned on in the desktop, Android, iPhone or iPad app, it keeps the server from reading the synced data. The browser can then only manage the account, jobs, AI runs and MCP on the server stop for it, and a lost account key together with all devices means the data is gone. It has had no external cryptographic review; see [End-to-end encrypted accounts](e2ee.en.md).
- **Erasing this device**: Settings → Account and sync in the apps signs you out and deletes the data stored on the device; data on the server is kept. See the [README](../README_EN.md#uninstalling-and-erasing-data).
- **What stays on each device**: AI conversations, the AI data masking switch, the automatic connection permissions, GPU acceleration and the auto-start of forwarding rules. A synced path to a key or certificate file is used only where the file exists.
- **Scheduled jobs run on one device**: a synced job runs only on the device it belongs to, and only after that device has checked with the server, so it waits while the server cannot be reached or the credential vault is locked. "Run on this device instead" moves it; if its conversation is not on the new device, you choose the host it works on and a new conversation is created. A device running an older version, and a job that belongs to the self-hosted server, stop only after their next sync (for the server, when you open the browser). A device where you turned off sync for scheduled jobs or signed out keeps running its jobs and does not learn that another device took one over, so both then run it. Around a move, one occurrence can be skipped or run on both devices.

## Screenshots

| AI assistant | Remote files | Terminal replay |
| --- | --- | --- |
| ![AI assistant chat with command confirmation](../website/public/images/ai-dark.jpg) | ![SFTP file tree and remote editing](../website/public/images/files-dark.jpg) | ![Terminal history timeline replay](../website/public/images/replay-dark.jpg) |
