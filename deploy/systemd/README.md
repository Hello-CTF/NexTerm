# NexTerm server guide

How to install, run and maintain `nexterm-server` on Linux with systemd. The release archive ships this file with `install.sh`, the two units and their example env files. `nexterm-server --help` lists every option.

The archive holds two units that share the listen address and data directory; enable only one:

- `nexterm-server`: the full server (browser mode, accounts, devices, sync).
- `nexterm-onlyserver`: a sync-only peer (adds only `--sync-only`, reads `onlyserver.env`).

> [!WARNING]
> `--auth off` (`NEXTERM_AUTH=off`) disables accounts, administration and device routes: anyone who can reach the listen address can operate the server. Never use it on a public network.

## Requirements

- A Linux distribution with systemd as init. `install.sh` checks for a `Linux` kernel and systemd (`/run/systemd/system`, or `/sbin/init` linked to systemd) and stops before changing anything otherwise. macOS, Windows, SysV init, OpenRC and runit are not supported.
- glibc. The server is a `CGO_ENABLED=0` binary, static or linked against glibc only, with no minimum glibc version. musl distributions such as Alpine are not supported. Before changing anything, `install.sh` runs the payload's `nexterm-server --version` and stops if it cannot run on this host.
- amd64 or arm64 for the one-line installer.
- Recognized distributions (`ID` or `ID_LIKE` in `/etc/os-release`): `debian`, `ubuntu`, `raspbian`, `rhel`, `fedora`, `centos`, `rocky`, `almalinux`, `ol`, `amzn`, `arch`, `manjaro`, `sles`, `opensuse-leap`, `opensuse-tumbleweed`. Others print a warning and continue, because the installed layout is the same on every systemd distribution.

## Install

One line, as root:

```sh
curl -fsSL https://nexterm.work/install.sh | sudo bash
```

It downloads the latest server archive from GitHub Releases, verifies it against `SHA256SUMS`, and runs the archive's `install.sh`. Options after `-s --` are passed through:

```sh
curl -fsSL https://nexterm.work/install.sh | sudo bash -s -- --version x.y.z   # pin a version
curl -fsSL https://nexterm.work/install.sh | sudo bash -s -- --rollback        # undo the last upgrade
```

From an extracted archive, run `sudo ./install.sh` in its directory.

A first install:

1. creates the `nexterm` system user, `/opt/nexterm`, `/etc/nexterm` and `/var/lib/nexterm`;
2. installs the binaries, web assets, units and env files (loopback listener, accounts on);
3. generates `/etc/nexterm/master.key`;
4. creates the super administrator, then runs `systemctl enable --now nexterm-server` and checks that the unit is active. A unit that does not start produces a warning with a `journalctl` hint, not a failed install.

An interrupted first install resumes when you run the script again.

| `install.sh` option | Effect |
| --- | --- |
| `--no-enable` | Install without enabling and starting the service |
| `--rollback` | Restore the previous upgrade (see [Rollback](#rollback)) |
| `--keep-database` | With `--rollback`, keep the current database |
| `-y`, `--yes` | Skip the confirmations for a 1.x upgrade and a database rollback |
| `--source DIR` | Payload directory (default: the script's own) |
| `--root DIR` | Staged install prefix, for testing |

| Installer environment | Effect |
| --- | --- |
| `NEXTERM_ADMIN_PASSWORD` | Use this exact initial password, without forced rotation (for automated installs) |
| `NEXTERM_ADMIN_USERNAME` | Super administrator name (default `admin`) |
| `NEXTERM_RELEASE_BASE` | Release URL prefix for mirrors (one-line installer only) |

The archive also holds the `nexterm-helper-*` binaries that the server deploys to SSH hosts as the persistent terminal component: Linux amd64/arm64/armv7/riscv64/loong64, macOS amd64/arm64 and Windows amd64/arm64. Keep all nine beside `nexterm-server`.

<details>
<summary>How the super administrator is created</summary>

- The bootstrap runs before the first service start, through the server's own account initialization, as the `nexterm` user, in the unit's `WorkingDirectory`. Its environment is reduced to the unit's `HOME` and the keys of the env file, so ambient variables such as `PGDATABASE` or `PGPASSWORD` cannot point it at another database.
- The password is printed to the installing console once, only after the account was created. It is never written to env files, disk or logs, and nothing account-related is printed on upgrades or re-runs. `NEXTERM_ADMIN_PASSWORD` travels through the environment only, never argv.
- A data directory the service cannot write fails the install. Pre-existing files in a custom data directory are never touched; the installer makes no recursive ownership changes.
- A failed bootstrap aborts the first install before the service starts; fix the cause and run the script again.
- If an initialization code was already issued and cannot be proven usable, the first install keeps failing with recovery guidance instead of starting an uninitialized service.
- The bootstrap is skipped for staged `--root` installs and for `auth=off` or `auth=platform`. Then finish setup with the one-time code from the server log (see [First sign-in](#first-sign-in)).

</details>

## First sign-in

The service listens on `127.0.0.1:8080` and requires sign-in. Reach it through an SSH tunnel and sign in as `admin` with the printed password:

```sh
ssh -L 8080:127.0.0.1:8080 user@server
# then open http://localhost:8080
```

A random initial password must be changed at the first sign-in. For access from other machines, put a TLS reverse proxy in front (see [Reverse proxy and HTTPS](#reverse-proxy-and-https)).

When no super administrator exists at the first start (the bootstrap was skipped), the log holds a one-time initialization code: read it with `journalctl -u nexterm-server`, open the UI and finish setup with it.

## Upgrade

Run the one-line installer again, or `sudo ./install.sh` from a newer archive. An existing `/opt/nexterm/nexterm-server`, `/etc/nexterm/*.env` or unit marks an upgrade, which:

- replaces binaries, web assets and units, and removes lower-priority unit copies in `/usr/lib/systemd/system/` and `/lib/systemd/system/`;
- keeps `/etc/nexterm/nexterm.env` and `onlyserver.env` unchanged, only adding a missing `NEXTERM_LISTEN`, `NEXTERM_AUTH` or `NEXTERM_WEB_ROOT` with the safe default, so an old install never falls back to the built-in `0.0.0.0:8080`. `NEXTERM_DATA_DIR` is pinned to the previous location when it holds data;
- keeps the effective master key: an explicit `NEXTERM_MASTER_KEY_FILE`, else `<data-dir>/master.key`, else `/etc/nexterm/master.key`. A key is generated only when none exists;
- saves the previous payload to `/opt/nexterm/.rollback` and restarts only the units that were active;
- with SQLite, stops the active units and copies `data.db` with its `-wal`/`-shm` files to `/opt/nexterm/.rollback/db`, because the new version migrates the database on start. This needs free space for one more copy of the database. **PostgreSQL, MySQL and MariaDB are not snapshotted: dump them before upgrading.**

An interrupted upgrade can be retried: it keeps the original rollback point and the list of units that were active.

> [!IMPORTANT]
> **Upgrading from 1.x to 2.0.0**
>
> - 2.0 drops backward compatibility: data and settings from 1.x may need manual migration. Back up the data directory, `/etc/nexterm` and any remote database first. The installer asks for confirmation on a terminal; `--yes` skips it.
> - Options passed as `ExecStart` flags in a 1.x unit are not carried over. Set them in the env files.
> - A multi-user server now refuses connections to its own host. Accounts that use Ollama or another AI or speech service on `localhost`, SSH into the server itself, or reach databases, Telnet or RDP on it fail until a super administrator turns on "Allow connections to the server host" (see [Outbound connections](#outbound-connections)).
> - WinRM assets that use Kerberos must list their KDC addresses.

<details>
<summary>How env files and paths are read during an upgrade</summary>

- Env values are read with systemd `EnvironmentFile` semantics: CRLF line endings are accepted, surrounding whitespace is trimmed, the last duplicate assignment wins, and matching quotes are stripped. Unsupported quoting aborts the run before any key is generated.
- A missing or empty `NEXTERM_DATA_DIR` resolves as the server resolves it, to `<unit WorkingDirectory>/data`. Relative paths resolve against the effective unit's working directory, and paths are lexically cleaned before any check, so a root-escaping path never leaves the target root.
- An interrupted upgrade or first install records whether each env file predated it, so a retry never adopts an example env written by the interrupted run as explicit configuration.

</details>

## Rollback

```sh
sudo ./install.sh --rollback
```

This restores the binaries, web assets and units saved by the previous upgrade, reloads systemd and restarts the previously active unit. Env files and the master key are not touched. The replaced payload is kept in `/opt/nexterm/.rollback.failed`. The backup is consumed, so a second consecutive rollback fails.

When the upgrade saved a SQLite snapshot, the rollback also puts it back, because the older version may not run on the migrated schema. **Everything written since the upgrade is lost**; the replaced `data.db` files are kept in `/opt/nexterm/.rollback.failed/db`. The installer asks first and, without a terminal, refuses unless `--yes` is given. `--keep-database` restores only the program files. A remote database is never rolled back; restore it from your own dump.

## Configuration

The units read `/etc/nexterm/nexterm.env` (full server) or `/etc/nexterm/onlyserver.env` (sync-only peer); their `ExecStart` has no flags that override these files. Restart the unit after editing: `sudo systemctl restart nexterm-server`. An invalid value generally stops startup with an error that names the variable.

| Variable | Default in the shipped env | Purpose |
| --- | --- | --- |
| `NEXTERM_LISTEN` | `127.0.0.1:8080` | HTTP listen address |
| `NEXTERM_AUTH` | `on` | `on`: accounts. `loopback`: no sign-in on a loopback listener. `platform`: a fronting gateway authenticates and injects the `NEXTERM_GATEWAY_AUTH` header; the first such request becomes the owner account. `off`: no accounts (see the warning above) |
| `NEXTERM_DATA_DIR` | `/var/lib/nexterm` | Local state: SQLite database, TOTP key, logs, staged files |
| `NEXTERM_WEB_ROOT` | `/opt/nexterm/web` | Web assets |
| `NEXTERM_MASTER_KEY_FILE` | `/etc/nexterm/master.key` | Vault master key |
| `NEXTERM_REQUIRE_VAULT` | `1` | Refuse to start when the vault does not unlock with the master key. Set `0` only while recovering a lost or mismatched key. Upgrades keep their env file, so older installs may not have it |
| `NEXTERM_DB` | `sqlite` | `sqlite`, `postgres`, `mysql` or `mariadb` (see [External database](#external-database)) |

Other variables, all optional and commented out in the example env files:

| Topic | Variables |
| --- | --- |
| Reverse proxy | `NEXTERM_TRUSTED_PROXY_CIDRS`, `NEXTERM_TRUST_FORWARDED_FOR`, `NEXTERM_ALLOWED_ORIGINS` |
| External database | `NEXTERM_DB_DSN`, `NEXTERM_DB_PASSWORD_FILE`, `NEXTERM_DB_MAX_OPEN_CONNS` |
| Logging | `NEXTERM_LOG_FILE`, `NEXTERM_LOG_LEVEL`, `NEXTERM_LOG_FORMAT`, `NEXTERM_ACCESS_LOG` |
| Metrics | `NEXTERM_METRICS_ADDR`, `NEXTERM_METRICS_ALLOW_REMOTE` |
| Direct device connections | `NEXTERM_P2P`, `NEXTERM_STUN_LISTEN`, `NEXTERM_STUN_ADVERTISE`, `NEXTERM_STUN_EXTERNAL` |
| Relay sessions | `NEXTERM_RELAY_QUIC`, `NEXTERM_RELAY_QUIC_LISTEN`, `NEXTERM_RELAY_QUIC_ADVERTISE`, `NEXTERM_RELAY_QUIC_CERT`, `NEXTERM_RELAY_QUIC_KEY` |
| File staging | `NEXTERM_BLOB_MAX_BYTES`, `NEXTERM_BLOB_STAGE_MAX_BYTES`, `NEXTERM_BLOB_DOWNLOAD_MAX_BYTES`, `NEXTERM_BLOB_PERSIST_MAX_BYTES`, `NEXTERM_BLOB_DISK_MAX_PERCENT` |
| Tuning and diagnostics | `NEXTERM_WS_KEEPALIVE`, `NEXTERM_WS_PING_TIMEOUT`, `NEXTERM_WS_WRITE_TIMEOUT`, `NEXTERM_WS_COMPRESSION`, `NEXTERM_EVENT_QUEUE_SIZE`, `NEXTERM_EVENT_BUFFER_SIZE`, `NEXTERM_PPROF_ADDR`, `NEXTERM_PPROF_CONTENTION` |

The outbound connection policy and the MCP switch are not env variables: a super administrator sets them in the UI, and they are stored in the database.

## Reverse proxy and HTTPS

For access beyond an SSH tunnel, keep the listener on loopback and put a TLS reverse proxy in front.

1. **Forward the public host name and WebSockets.** The server rejects browser requests and WebSockets whose `Origin` does not match the request `Host`. For nginx:

   ```nginx
   proxy_set_header Host $host;
   proxy_http_version 1.1;
   proxy_set_header Upgrade $http_upgrade;
   proxy_set_header Connection "upgrade";
   proxy_set_header X-Forwarded-Proto $scheme;
   proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
   ```

2. **Trust the proxy for `X-Forwarded-Proto`.** Make the proxy overwrite `X-Forwarded-Proto` and set `NEXTERM_TRUSTED_PROXY_CIDRS` to the proxy's own addresses only, so HTTPS session cookies are marked `Secure`. Connections through an `ssh -L` tunnel also arrive from `127.0.0.1`, so listing `127.0.0.1` trusts anyone with such a tunnel like the proxy.
3. **Optionally trust `X-Forwarded-For`.** To rate limit logins and record session origins by the real client address, also set `NEXTERM_TRUST_FORWARDED_FOR=1` (`1`/`0` or `true`/`false`; anything else stops startup). The proxy must overwrite or append to `X-Forwarded-For` (nginx `$remote_addr` or `$proxy_add_x_forwarded_for`) and never pass the client's value through unchanged. With chained proxies, list every hop in `NEXTERM_TRUSTED_PROXY_CIDRS`; the server takes the rightmost address not in that list. Without this setting only the direct peer address is used.
4. **If the proxy must rewrite `Host`**, list the public origins in `NEXTERM_ALLOWED_ORIGINS`, comma separated. `host[:port]` patterns such as `nexterm.example.com` match any scheme, patterns with `://` such as `https://nexterm.example.com` also match the scheme, and `*` wildcards are allowed. Setting it replaces the built-in `localhost:*` and `127.0.0.1:*` entries. Listed origins receive credentialed CORS responses, so list only origins you control.

> [!WARNING]
> A reverse proxy on the same host must send `X-Forwarded-For` (or `Forwarded` / `X-Real-IP`) on every request. Otherwise a proxied remote caller looks like a direct loopback caller and receives the detailed `/healthz` payload (see [Health checks](#health-checks)).

Login rate limits and second-factor lockouts are held in process memory: they are not shared between instances and reset on restart. Run only one server instance per database.

## External database

`NEXTERM_DB` selects `sqlite` (default), `postgres`, `mysql` or `mariadb`. For a remote database, set in the env file:

| Variable | Purpose |
| --- | --- |
| `NEXTERM_DB_DSN` | Required. PostgreSQL: `postgres://nexterm@db.example:5432/nexterm?sslmode=verify-full`. MySQL/MariaDB: `nexterm@tcp(db.example:3306)/nexterm?parseTime=true&tls=true` |
| `NEXTERM_DB_PASSWORD_FILE` | Optional 0600 file readable by the `nexterm` user. Use it instead of a password in the DSN; a password in both places is rejected |
| `NEXTERM_DB_MAX_OPEN_CONNS` | Connection pool limit, default 16 |

Run only one server instance against the same database. Back up the external database as well as the local data directory and the master key.

## Backup and restore

SQLite runs in WAL mode, so copying `data.db` (or `/var/lib/nexterm`) while the server runs can capture an inconsistent database. Use the backup command; it is safe while the service runs:

```sh
sudo install -d -m 0700 -o nexterm -g nexterm /var/backups/nexterm
sudo -u nexterm /opt/nexterm/nexterm-server backup \
  --data-dir /var/lib/nexterm --out /var/backups/nexterm/data.db
```

It writes a verified snapshot (`VACUUM INTO`, then `integrity_check`) atomically with mode 0600, plus `data.db.manifest.json` with the NexTerm version, time, size, SHA-256 and schema fingerprint. An existing file is replaced only with `--force`. `nexterm-server backup --help` lists the options and exit codes. With PostgreSQL, MySQL or MariaDB it does not connect: it prints a `pg_dump`, `mysqldump` or `mariadb-dump` command for the configured host and database (never the password) and exits 3.

**The snapshot does not contain the keys that decrypt it.** Back these up separately, away from the database copy:

| Key | Default path | Protects |
| --- | --- | --- |
| Vault master key | `NEXTERM_MASTER_KEY_FILE`, `/etc/nexterm/master.key` | Saved credentials; cannot be recreated once credentials are encrypted with it |
| TOTP key | `/var/lib/nexterm/totp.key` | Two-factor secrets |

Other files in the data directory (uploads in `files/`, `known_hosts.json` and so on) are not in the snapshot; copy them while the service is stopped if you need them.

Restore a SQLite snapshot:

```sh
sudo systemctl stop nexterm-server
sudo mkdir -m 0700 /var/lib/nexterm/replaced
sudo sh -c 'mv /var/lib/nexterm/data.db* /var/lib/nexterm/replaced/'
sudo install -m 0600 -o nexterm -g nexterm /var/backups/nexterm/data.db /var/lib/nexterm/data.db
sudo systemctl start nexterm-server
```

Restore the master key and TOTP key that were in use when the snapshot was taken, and run a NexTerm version at least as new as the one in the manifest.

## Health checks

| Endpoint | Use | Answers |
| --- | --- | --- |
| `GET /livez` | Liveness (restart on failure) | 200 while the process serves HTTP; touches neither the database nor the vault |
| `GET /healthz` | Readiness | 503 with `"ok":false` when the database ping fails, or when the vault is required and locked; otherwise 200 |

Both are public. Callers that are not on loopback and hold no super administrator session get only `ok`, `service` and `version`. The detailed payload (vault state, database pool, channel counts, web root, retention) goes to direct loopback callers, to callers that trusted proxies report as loopback, and to signed-in super administrators. A loopback request carrying `X-Forwarded-For`, `Forwarded` or `X-Real-IP` from an untrusted peer counts as remote.

`nexterm-server healthcheck [--url URL | --listen ADDRESS] [--timeout 5s]` probes `/healthz` without curl: exit 0 when ready, 1 when unreachable or unhealthy, 2 on usage errors. The target is `--url`, else `http://<listen>/healthz` from `--listen`, then `NEXTERM_LISTEN`, then `0.0.0.0:8080`, with a wildcard host replaced by loopback. It suits a container check such as `HEALTHCHECK CMD ["nexterm-server", "healthcheck"]`.

## Logging

The units send stderr to the journal: `journalctl -u nexterm-server` (or `nexterm-onlyserver`). An invalid value for these variables stops the server at startup with exit code 2.

| Variable | Values |
| --- | --- |
| `NEXTERM_LOG_FILE` | `auto` (default): skip `<data-dir>/logs/nexterm.log` when stderr is the systemd journal, write it otherwise (containers, manual runs). `on`: always write it. `off`: never. The file rotates at 10 MB with five backups |
| `NEXTERM_LOG_LEVEL` | `debug`, `info` (default), `warn`, `error` |
| `NEXTERM_LOG_FORMAT` | `text` (default), `json` |
| `NEXTERM_ACCESS_LOG` | `1`: one record per HTTP request with method, path, status, bytes, duration and client address (following the proxy trust settings). Query strings, request bodies and share-link tokens are never logged. WebSockets are logged when they close |

For a one-off diagnostic run, `--debug-capture` (or `NEXTERM_DEBUG_CAPTURE=1`) records profiles and verbose redacted logs to `<data-dir>/logs/debug-capture` for that run only.

## Prometheus metrics

Off by default. Enable with `NEXTERM_METRICS_ADDR=127.0.0.1:9464` (or `--metrics-addr`); a bare `:9464` binds `127.0.0.1`. The endpoint `/metrics` has no authentication, so any non-loopback address, wildcards included, is refused at startup unless `NEXTERM_METRICS_ALLOW_REMOTE=1` is set; then restrict access with a firewall or a private network.

Series: process (goroutines, heap, GC, uptime, build info), database pool, WebSocket connections per kind, live terminal tabs by kind and persistence, connected device agents, active port forwards, HTTP request counts and latency per route template, and login successes and failures. Labels come from small fixed sets, never user names, session IDs, device IDs or request paths.

```yaml
scrape_configs:
  - job_name: nexterm-server
    static_configs:
      - targets: ["127.0.0.1:9464"]
```

## Multi-user limits

With accounts on (the default `NEXTERM_AUTH=on`, and `platform`), the server does not run commands on the server machine or read its files on an account's behalf:

- local terminal assets and disk mounts are unavailable;
- SSH settings that run or read on the server are refused: ProxyCommand, SSH agent use (including agent forwarding), and private key or certificate file paths. Upload key contents or use the vault, and use a jump host or a SOCKS/HTTP proxy instead;
- imports from the server's `~/.ssh/config`, kubeconfig or Docker contexts, and kubeconfig credentials that run exec plugins or read local files, are unavailable.

Only open access lifts these limits: `--auth off`, or `--auth loopback` on a loopback listener with no account signed in.

## Outbound connections

With accounts on, every connection the server opens for an account (SSH and its proxies, Telnet, WinRM, databases, RDP/VNC, the Kubernetes API, AI and speech services, reachability probes, Wake-on-LAN) is resolved on the server, and only an address that passes the policy is dialed, on every connection, so reconnects, redirects and DNS rebinding are checked too. Hops through a jump host, a device or an account's own proxy are not checked (the proxy itself is); open access, the desktop and the mobile apps have no policy. The [security notes](https://github.com/Hello-CTF/NexTerm/blob/master/docs/security.en.md#server-outbound-connections) explain it for users.

A super administrator changes it under Settings → Account and sync → User management → Outbound connections. Settings are stored in the database, every change is audited, and changes apply to new connections and reconnects; open connections stay, except remote forwards, which are checked again.

Always refused, whatever the switches say: link-local addresses, including cloud metadata and wireserver endpoints (169.254.169.254, fd00:ec2::254, 100.100.100.200, 168.63.129.16), unspecified addresses, IANA special-purpose ranges, numeric host forms such as `127.1` or `2130706433`, and the deny list below.

| Setting key | UI label | Default | Effect |
| --- | --- | --- | --- |
| `server.egress_server_host` | Allow connections to the server host | Off | While off, loopback and the server's own interface addresses are refused. Link-local addresses stay refused when on |
| `server.egress_private_targets` | Allow connections to private networks | On | RFC 1918, ULA and CGNAT addresses. Turn off to allow only public addresses; private hosts stay reachable through a jump host or device |
| `server.forward_denied_targets` | Addresses the server may never connect to | — | Up to 256 IPs or CIDRs refused for every connection and remote forward. List the server's own public addresses here when it sits behind 1:1 NAT |
| `server.egress_unresolved_via_proxy` | Let the server's proxy resolve names this server cannot | Off | With an HTTP proxy in the server's environment (`HTTPS_PROXY` and similar), AI, speech and Kubernetes requests to a name the server cannot resolve are refused; when on, the proxy resolves and connects to them unchecked |
| `server.egress_pin_proxy_targets` | Send HTTPS requests through the server's proxy to the checked address | Off | When on, HTTPS through an `http://` environment proxy is sent as `CONNECT <checked-ip>:<port>`, with TLS still verified against the host name. A proxy that allows traffic by domain name refuses this. Plain HTTP, `https://` or SOCKS5 proxies and names let through by the previous setting are never pinned |
| `server.forward_private_targets` | Allow remote forwards to private network targets | Off | See below |

**Remote forwards** are dialed by the server for connections accepted on an SSH host, so they keep stricter rules on every server, open access included: only public addresses unless `server.forward_private_targets` is on. Loopback, link-local, cloud metadata and the server's own addresses stay refused. Each accepted connection is checked, and a settings change closes open connections whose target is now refused. Local forwards, SOCKS and saved rules dial through the SSH session and are not restricted.

**WinRM with Kerberos**: on a server with accounts the asset must list its KDC addresses, because realm DNS lookups are off. Each KDC is resolved and checked again for every ticket, and only the checked IP is dialed (port 88 unless the entry names another). KDC connections do not use the account's proxy, and cross-realm referrals are not followed.

A refused name gets one generic message and the detail goes to the server log at warning level; only a super administrator is told that an address belongs to the server. Name lookups are cached for 30 seconds (failures for 5 seconds), with at most 8 at once and 2 per account.

## MCP endpoint

With accounts on, the full server serves MCP clients at `/mcp` on its own address, behind the same TLS reverse proxy as the web UI. It is off until a super administrator turns on "Allow MCP clients on this server" under Settings → Account and sync; the switch is read on every request. Accounts then create their own tokens, and clients send them as `Authorization: Bearer <token>`. Open access and the sync-only peer offer no MCP endpoint. Wrong secrets are rate limited per client address, audited as failed sign-ins and answered with 429 once an address keeps guessing; a valid token from the same address still works. Token lifecycle is described in the [security notes](https://github.com/Hello-CTF/NexTerm/blob/master/docs/security.en.md#mcp-server).

## Direct device connections

The full server signs short-lived grants that let an account's own desktop or mobile app connect directly to that account's device agents, and answers STUN Binding requests so both ends learn their public UDP addresses. Without a grant, traffic stays on the relay through this server. The server never grants one for a host share or for another account's device. The sync-only peer does none of this.

| Variable | Default | Effect |
| --- | --- | --- |
| `NEXTERM_P2P` | on | `0` refuses every grant; the STUN responder does not start either |
| `NEXTERM_STUN_LISTEN` | `:3478` | Comma-separated UDP addresses of the built-in STUN responder, e.g. `:3478,:5349`. Empty disables it. An address that cannot be bound is logged and skipped |
| `NEXTERM_STUN_ADVERTISE` | the host name clients used, with each listening port | Comma-separated `host:port` STUN addresses given to apps and agents. Set it when the public name resolves to a CDN or proxy that does not forward UDP |
| `NEXTERM_STUN_EXTERNAL` | none | Extra STUN servers (`host` or `host:port`, port 3478 by default). They see the public addresses of the apps and agents that query them |

- The responder answers only Binding requests, rate limited per source IP, and relays no traffic. Open the listed UDP ports in the firewall, and publish `3478/udp` when the server runs in a container.
- Behind a reverse proxy, only the relay and signaling go through the proxy over HTTPS/WSS. The direct QUIC connection runs peer to peer on ephemeral UDP ports and never uses 443 or HTTP/3 on the proxy.
- Apps and agents that reach the server over plain HTTP, without certificate verification or through a proxy (configured or from `HTTPS_PROXY`-style variables) never connect directly; such agents do not register a device key either.
- Agents report their direct streams to the server afterwards, so the audit log can miss streams of an agent that was killed. Disable direct connections where the server must record every stream.

<details>
<summary>Several instances on one database</summary>

Each instance keeps its grants in memory and tells its own device agents to end them when a login session, device or owner account stops being valid. An event handled by another instance (a logout there) does not reach this instance's agents. Their direct sessions end within 30 seconds when this instance also relays for that login session, and otherwise when the grant can no longer be renewed: at most 5 minutes after the last renewal plus a 60-second grace.

</details>

## Relay sessions

The full server also offers a multiplexed relay: an app or device agent that supports it keeps one session to the server and carries each device operation as a stream in it, instead of one WebSocket per operation. Every stream is authorized and audited like a relayed bridge.

- **QUIC** shares the STUN UDP sockets, so the STUN port is the only UDP port needed. `NEXTERM_RELAY_QUIC=0` turns it off. With the STUN responder disabled, QUIC listens on `NEXTERM_RELAY_QUIC_LISTEN` (comma-separated UDP addresses; empty by default, meaning no QUIC).
- **WebSocket** carrier: `/relay/ws` on the HTTPS port, which works behind any reverse proxy that already forwards WebSockets for `/ws/device`. Where UDP is blocked, clients switch to it after giving QUIC a 300 ms head start, and skip QUIC for that server for 10 minutes.
- **Advertised endpoints**: the host name clients used, with each relay port, unless that name is loopback, private or single-label. `NEXTERM_RELAY_QUIC_ADVERTISE` (comma-separated `host:port`) replaces them, for example behind a CDN that does not forward UDP.
- **Certificate**: self-signed by default, with its key in `relay-quic.key` in the data directory; apps learn its pin over the signed-in HTTPS connection. `NEXTERM_RELAY_QUIC_CERT` and `NEXTERM_RELAY_QUIC_KEY` (PEM files, set together) present a publicly trusted certificate for the advertised host name instead. Clients on plain HTTP, without certificate verification or behind a proxy use only the WebSocket carrier.
- **Fallback**: clients use one WebSocket per operation on servers without the relay and while a relay session cannot be established. Agents without relay support keep working through per-operation bridges.

## File staging limits

In browser mode, uploads, downloads, terminal recordings and log exports pass through temporary files under `<data-dir>/blobs`. A temporary file is removed two hours after its last write, unless a download, recording or export is still writing it. A write in progress counts against the account's quota with its whole allowance until it ends. Sizes are in bytes; the desktop app does not use these limits.

| Variable | Default | Limits |
| --- | --- | --- |
| `NEXTERM_BLOB_MAX_BYTES` | 256 MiB | One browser upload |
| `NEXTERM_BLOB_STAGE_MAX_BYTES` | 2 GiB | All temporary files of one account together (also at most 1000 entries) |
| `NEXTERM_BLOB_DOWNLOAD_MAX_BYTES` | 2 GiB | One file the server writes for the browser (downloads, recordings, exports). A larger download is refused up front; a recording stops with an error at the limit |
| `NEXTERM_BLOB_PERSIST_MAX_BYTES` | 1 GiB | All persisted uploads together |
| `NEXTERM_BLOB_DISK_MAX_PERCENT` | 90 | Refuse new files once the data disk is this full |

## Service sandboxing

`nexterm-onlyserver.service` is fully sandboxed: `ProtectSystem=strict` with only `/var/lib/nexterm` writable, `ProtectHome=yes`, no capabilities, `NoNewPrivileges=yes`, private `/tmp` and `/dev`, IPv4/IPv6/Unix sockets only, a `@system-service` system call filter and `MemoryDenyWriteExecute=yes`. When `onlyserver.env` puts the data directory elsewhere, or the data directory, master key or database password file under `/home`, `/root` or `/run/user`, the installer writes `/etc/systemd/system/nexterm-onlyserver.service.d/50-nexterm-paths.conf` with the matching `ReadWritePaths=` and `ProtectHome=read-only`, and removes it when the defaults suffice. Do not edit that file; put your own settings in a separate drop-in. To listen on a port below 1024, add a drop-in with `AmbientCapabilities=CAP_NET_BIND_SERVICE` and `CapabilityBoundingSet=CAP_NET_BIND_SERVICE`.

`nexterm-server.service` keeps `ProtectSystem=full` and a smaller set, because programs started from local terminals under open access inherit the sandbox (setgid directories, `git init --shared=group` and realtime audio tools keep working) and sshfs mounts need `/dev/fuse` and the setuid `fusermount3`. Unix sockets such as `/var/run/docker.sock` stay reachable under either unit.

<details>
<summary>Stricter drop-in for a full server with accounts on</summary>

With accounts on, local terminals and mounts are disabled, so you can tighten the full server with `sudo systemctl edit nexterm-server.service`:

```ini
[Service]
NoNewPrivileges=yes
PrivateDevices=yes
ProtectHome=yes
ProtectClock=yes
ProtectProc=invisible
RestrictNamespaces=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
SystemCallArchitectures=native
RestrictSUIDSGID=yes
RestrictRealtime=yes
CapabilityBoundingSet=
```

`MemoryDenyWriteExecute=yes` is left out because it has not been verified with every feature of the full server.

</details>

Both units allow 60 seconds for a stop: the server sends open WebSockets a going-away close (code 1001) and drops connections still open after a short grace period (10 seconds at most).

## Tuning and diagnostics

Optional, in the env file of either unit:

| Variable | Default | Effect |
| --- | --- | --- |
| `NEXTERM_WS_KEEPALIVE` | `25s` | WebSocket ping interval (Go duration; negative disables). Lower it when an idle-timeout proxy closes connections sooner |
| `NEXTERM_WS_PING_TIMEOUT` | `10s` | Wait for the pong |
| `NEXTERM_WS_WRITE_TIMEOUT` | `10s` | Write deadline |
| `NEXTERM_WS_COMPRESSION` | built-in | `takeover`, `nocontext` (less memory per connection) or `off` |
| `NEXTERM_EVENT_QUEUE_SIZE` | 64 | Per-connection event queue length |
| `NEXTERM_EVENT_BUFFER_SIZE` | 256 | Recent events kept for reconnecting clients |
| `NEXTERM_PPROF_ADDR` | off | Go pprof endpoints; loopback only unless an explicit wildcard is given |
| `NEXTERM_PPROF_CONTENTION` | 0 (off) | With pprof on, sample about one blocking event per N ns blocked and one in N mutex contention events (`1` records everything and slows a busy server) |

## Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| `install.sh` stops before changing anything | Not Linux with systemd, or the payload cannot run here (wrong architecture or a musl system). See [Requirements](#requirements) |
| No password was printed on a first install | The bootstrap was skipped (staged `--root`, `auth=off` or `auth=platform`). Without a super administrator, the log holds a one-time initialization code: `journalctl -u nexterm-server` |
| The service does not start after editing the env file | An invalid value stops startup and names the variable (logging variables exit with code 2). Check `journalctl -u nexterm-server` |
| Startup fails because the vault does not unlock | `NEXTERM_REQUIRE_VAULT=1` and the master key does not match. Restore the right key; set `0` only while recovering |
| The page loads through the proxy but sign-in or terminals fail | `Origin` does not match `Host`, or WebSockets are not forwarded. See [Reverse proxy and HTTPS](#reverse-proxy-and-https) |
| After upgrading from 1.x, accounts cannot reach `localhost` services or the server itself | The outbound policy refuses the server host by default. Turn on "Allow connections to the server host" (see [Outbound connections](#outbound-connections)) |
| A WinRM asset with Kerberos fails with a message asking for KDCs | List the KDC addresses in the asset |
| Apps never connect directly to devices | The STUN UDP port is blocked or the advertised name does not reach it. See [Direct device connections](#direct-device-connections) |

## Uninstall

`install.sh` has no uninstall option. To remove the server by hand:

```sh
sudo systemctl disable --now nexterm-server nexterm-onlyserver
sudo rm -f /etc/systemd/system/nexterm-server.service /etc/systemd/system/nexterm-onlyserver.service
sudo rm -rf /etc/systemd/system/nexterm-server.service.d /etc/systemd/system/nexterm-onlyserver.service.d
sudo systemctl daemon-reload
sudo rm -rf /opt/nexterm
```

The commands above keep your data. Only after taking a backup, remove `/etc/nexterm` (env files and the master key), `/var/lib/nexterm` (database, TOTP key, uploads and logs) and the `nexterm` user (`sudo userdel nexterm`). **Without the master key, credentials stored in a backup can never be decrypted.**
