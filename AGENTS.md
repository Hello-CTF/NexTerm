# NexTerm Agent Guide

Reply in the user's language. Keep this file limited to rules that prevent regressions; code and executable tasks are the source of truth.

## Project Map

- `cmd/nexterm-desktop`: Wails v3 desktop app; mobile projects live under `build/`.
- `cmd/nexterm-server`: browser-mode server with multi-user accounts and server-side workspaces.
- `cmd/nexterm-agent`: agent installed on managed hosts.
- `internal/session`, `internal/terminal`, `internal/pty`, `internal/supervisor`, `internal/transport`: terminal sessions and transports, including daemonized, re-attachable SSH sessions.
- `internal/server`, `internal/account`, `internal/sync`: HTTP server, accounts, and encrypted asset sync.
- `internal/ai`: AI assistant, tools, providers, memory, and scheduled jobs.
- `internal/fleet`, `internal/deviceproto`: device management and device bridge protocol.
- `internal/store`, `internal/db`, `internal/vault`, `internal/keys`, `internal/biometric`: persistence and credential protection.
- `internal/sharing`, `internal/update`, `internal/forward`, `internal/mount`, `internal/docker`, `internal/fs`: sharing, updates, forwarding, mounts, containers, and file services.
- `src`: React frontend; `src/ipc/bindings` contains generated Wails bindings.
- `scripts`, `.github/scripts`, `.github/workflows`, `Taskfile.yml`: builds, tests, CI, and releases.
- `website`: GitHub Pages site. `build`: native build configuration and mobile projects. `deploy/systemd`: server units.

Toolchain: Go 1.27, Node 24+, pnpm; the Linux server is a `CGO_ENABLED=0` binary (static, or glibc-portable if dynamic; agent and helpers stay fully static). The AI privacy engine is pure Go (onnx-gomlx on gomlx's Go backend) built into the desktop, server and mobile binaries with no native runtime, and every Go build and test uses `GOEXPERIMENT=simd` for its vector kernels (Taskfile, CI workflows, `scripts/build.mjs` and the mobile Go builds set it). Linux CI and release jobs run on hosted Ubuntu runners (GTK/WebKitGTK packages in `.github/actions/linux-gui-deps`); the Linux desktop needs GTK >= 4.14 to compile and run. Exact versions and commands live in `go.mod`, `package.json`, and the workflows.

## Platform Parity

NexTerm is one product on macOS, Windows, Linux, Android, iOS, iPadOS and in the browser. A feature or fix is done when every platform has it, not when the desktop has it.

- Before writing code, decide for each target: macOS, Windows, Linux, Android phone, Android tablet or foldable, iPhone, iPad, browser mode. The outcome is "works", "works differently" (say how) or "cannot" (name the OS rule). "Desktop first, mobile later" is not an outcome; if the user agrees to defer a platform, list it in the PR as open work.
- Fixing a bug on one platform includes checking whether the others have the same defect: Android and iOS often share it through a different code path.
- Every action has a visible touch path: a button, a menu item or a long press. Right-click, hover, drag and drop, double-click, middle-click, modifier keys and shortcuts are only additions. Check a phone in portrait and landscape, a narrow window, and the light theme. A disabled control tells touch users why; `title` alone does not.
- A platform gate states its reason in the code, covers only the platforms the reason applies to, and shows the user the reason. Do not copy an Android limit to iOS or the reverse. Before adding or keeping a gate, check the pinned Wails version and the native bridge; an old "not supported" comment is not evidence.
- `//go:build darwin` and `_darwin.go` also match iOS. Mobile apps cannot start other programs (`open`, `security`, `scutil`, a shell), and iOS suspends the app in the background: such code needs `darwin && !ios` and an iOS implementation.
- Everything a desktop package ships next to the executable (helpers, models, notices) must also reach the APK and the IPA, or the feature that needs it is missing there.
- New user data or a new setting syncs through the account by default. Keep it local only for security, privacy or hardware reasons, label it "this device" in the UI, and declare synced keys on the backend as well. A write to a synced kind wakes a sync round. A safety setting must not be weaker on another device without telling the user.
- A synced value that one platform cannot use (a key file path, an exec plugin, a local terminal) is kept on edit there and gives a clear message on use.
- New storage, key material and temporary files belong to "Erase local data" on every platform.
- Platform code that cannot run here still needs its logic in untagged, tested files, and a compile on its target in CI. State in the PR what only a device can confirm.

## Working Rules

- Read relevant code before editing. Keep changes focused and prefer the smallest implementation that satisfies the current requirement.
- English is the source language. Frontend `t()` keys and the first argument of `msg.Errorf`, `msg.New`, `msg.Sprintf` and `msg.T` (`internal/msg`, one string literal) are the catalog keys of `src/i18n/locales/<locale>/{ui,server}.json`; Simplified Chinese is the `zh-CN` catalog, and `en` holds only plural forms. Backend text that never reaches the interface (logs, CLI output, text compared with other text) stays an unmarked literal. Run `node scripts/i18n.mjs check --strict` after changing text, and follow `src/i18n/glossary.md`.
- Product terms are persistent terminal, temporary terminal and persistent terminal component; `zh-CN` keeps them as exactly 持久终端, 临时终端 and 持久终端组件. A rename sweeps the UI, Go messages, every catalog, README, website and the tests that assert the wording.
- A backend check that mirrors a frontend asset setting reads the stored asset options, not the snapshot a connected session carries, so an edit applies without reconnecting.
- Frontend session counts derive from the open workspaces: `state.sessions` keeps disconnected entries until the next resync, so its length is not the number of live sessions.
- Before starting, list unmerged work with `git branch --no-merged master` and `git worktree list`. Build on the branch that already holds related work instead of starting a parallel line, and never drop it silently.
- Keep user-facing claims in `README.md`, `README_EN.md`, and `website` consistent with the shipped behavior. Do not claim a platform, database, or feature is supported unless a build or test path verifies it.
- Use English comments only where they explain necessary intent. Preserve build tags, embed directives, shebangs, packaging directives, and test environment pragmas. Never treat string literals or heredocs as comments to clean up.
- Use file-level Go build constraints for platform-specific code. Test affected build tags; the `production` tag requires built desktop assets.
- Do not hand-edit `src/ipc/bindings/**`, `src/ipc/generated/**` or `internal/store/query/*.gen.go`. Regenerate bindings with `task bindings`, the incremental IPC contract with `task ipc:contract`, and GORM queries with `go run ./scripts/gen-gorm`; include generated changes with the source change.
- IPC contract generation is static and does not require desktop production assets. Keep `any`, `json.RawMessage`, and unresolved stream payloads as `unknown`; deferred memory/AI-owner scopes must not acquire invented command or DTO metadata.
- Application persistence uses GORM and GORM Gen with SQLite, MySQL/MariaDB, and PostgreSQL backends. Keep model and query behavior consistent across supported backends. Models live in `internal/store/model`, schema changes use startup AutoMigrate, and business queries use `query.Use(db)`. Check missing records with `errors.Is(err, gorm.ErrRecordNotFound)`. Do not introduce SQL migration files or legacy-database compatibility paths.
- Keep commands and paths safe to copy. Use half-width hyphens and straight quotes in output. "Mobile" includes Android, iOS, and iPadOS unless a distinction affects behavior.
- Keep scratch work in gitignored `.tmp/`. Never commit credentials, personal information, or agent attribution.

## Validation

- During implementation, run focused tests for affected behavior. Assert observable results and contracts; avoid source-text checks and assertions tied to incidental ordering, counts, or platform error wording.
- An existing test is evidence of what the code did, not proof of what it should do. When a change makes an old test fail, decide whether the test encodes intended behavior; if it encodes the superseded design, update or delete it and say so in the PR, instead of bending the new code to keep it. A green suite does not vouch for changed behavior: add or adjust tests for it and check the result yourself.
- Tests must be deterministic. Fix flaky behavior rather than relying on repeated runs to obtain a pass. Race detection and integration tests should cover concurrency, protocol, persistence, and security changes where relevant: run the affected packages with `task test:race RACE_PACKAGES=<packages>`, and add `full-ci` only when the change needs the whole race suite, saying why in the PR description. The whole race suite takes about 20 minutes; do not add the label by default to integration or release PRs.
- A test must not read a variable that a callback or goroutine it started writes after sending its event; hand results over a channel, an atomic or a lock. A new or changed concurrency test must pass `go test -race -count=20 -run <test>` locally; repeat longer only to reproduce a flake you are chasing, and leave wider repetition to the nightly run.
- `task check` is the regular quality entry point: lockfile integrity, formatting, vet, Go tests, frontend checks/tests, generated IPC contract, Wails bindings and GORM queries, reproducible frontend assets, and build/release script checks. Use `task gorm:gen` for intentional query regeneration and `task gorm:check` for drift and orphan detection.
- `task verify` runs the `check` gates with the Go suite split as under `full-ci` (race for everything but `scripts/*`, which runs plain, plus the race-skipped terminal workloads), the frontend lane concurrently with the Go lane, then production-tagged Go tests, the helper matrix and a reproducible host desktop production build; keep `verify:go` aligned with the CI race step and `go-shards.mjs`. Run it once on the final integrated tree before committing, do not edit files while it runs, and iterate with focused tests; running `check` immediately beforehand duplicates work. For a small follow-up fix run the focused tests of what it touches: a maintainer's PR does not repeat the Go, database or frontend suites.
- `task verify:pr` is the gate before a maintainer pushes a PR: the suites its CI leaves out and the change against `origin/master` can affect, by the rules of `ci-plan.mjs`, one at a time and cheapest first. Vitest runs with CI's Node (`NEXTERM_CI_NODE`) and the coverage gate; Go tests run without the race detector except for changed packages and their light importers; the three real databases run for changed persistence packages and their importers. `-- --list` shows the plan, `-- --all` selects every suite (the whole race suite stays with `task verify`, `full-ci` and the nightly run). Paste its summary into the PR; `INCOMPLETE` names a suite this machine cannot run: run it elsewhere or add `full-ci`.
- Read a background `task verify` from its log (exit code and `FAIL` lines): a missing `task`, or any failing command, still lets the background job report completed.
- Vitest fails a run on an unhandled error even when every test passes. Tests locate controls with specific selectors and never click every collapsed toggle, which also opens controls the test did not mock.
- Reproduce a failure seen only on CI before fixing it: run the compiled test binary in a matching container (`docker run ubuntu:26.04`, non-root user, the same packages) instead of guessing.
- The Go test job is sharded by `.github/go-test-weights.json` (seconds per package as `[plain, race]`). Refresh it from a CI log when a package's test time changes a lot; `task check:scripts` fails when it names a package that no longer exists.
- A local pass skips the tests whose tool is absent (zsh, fish, docker); list them in the verification report. Tests that start a system shell must not depend on the host's startup files (for zsh set `skip_global_compinit=1`).
- Local environment: `/tmp` can be a small tmpfs, so point `TMPDIR` and `GOTMPDIR` at a directory under `.tmp/`; `task` may live in `~/go/bin`; give Node `NODE_OPTIONS=--max-old-space-size=6144` for eslint. A larger host may raise `VITEST_MAX_WORKERS` (default 2) and `RACE_PACKAGE_PARALLELISM` (default 4); unix-socket tests fail with `bind: invalid argument` when a deep worktree path makes `TMPDIR` too long.
- A Git worktree may link `node_modules` to the main checkout. Run tools there as `node_modules/.bin/<tool>`: `pnpm exec` and `pnpm run` can start an install that rewrites the shared folder with links through that worktree.
- The development machine is shared with interactive use. Run at most one heavy job at a time (`task verify`, `task check`, a race run, a repeated test run or a production build), start it with `nice -n 15`, and keep focused Go tests at `-p 1` or `-p 2`. Do not raise the worker or parallelism defaults on a shared host.
- Database integration tests must run against real supported servers; a skipped integration test is not verification. `task test:database` discovers tests by dbtest fixture use; use `task test:database:sqlite` for the no-service leg and the PostgreSQL/MySQL/MariaDB variants with `deploy/dev/compose.yml` for real backends.
- A backend-specific fixture test declares `//dbtest:backend <backends>` (comma-separated backend names, e.g. `postgres,mysql`) above the test and keeps a runtime guard that skips it on other backends for direct `go test` runs. Discovery lists declared tests under `go run ./scripts/test-database --check`, legs for other backends exclude exactly the declared tests and report the exclusions, and undeclared tests still run on every backend. A selected test that skips fails the leg on any backend, so the directive classifies backend-specific tests and must not mask an ordinary quality skip.
- Linux, macOS and WSL are supported development hosts; use WSL rather than native Windows for the full quality gates. `task doctor` checks required tool versions, and `deploy/dev/README.md` documents the local database environment.
- `.github/scripts/ci-plan.mjs` (tested in `ci-plan.test.mjs`) decides what CI runs; change the rules there, not in `ci.yml`. `ci-ok` requires success from every job of the plan.
  - PRs by an owner, member or collaborator (a person, not a bot) from a branch of this repository, judged only by GitHub's event data: just the systems a Linux host cannot check and the change can affect. That is Windows with the real Windows tests, macOS with a build of every test binary, the Android compile and, for iOS, Darwin, module or unknown files, the iOS compile; one architecture each, others only for files named after them. `go.mod`/`go.sum` add linux/amd64; installer changes add `scripts/installer`. Frontend, workflow and most script-only PRs build nothing; build and mobile scripts build their systems. Before the merge nothing covers Go tests on amd64 (on an arm64 host), the iOS compile for ordinary Go files, and windows/arm64 and darwin/amd64: the nightly run catches those, or `full-ci`.
  - PRs of forks and bots, changes to the CI setup (`ci.yml`, `.github/actions`, the plan and matrix files) and missing event data: the full change-based set with quality, Go, database and frontend suites. The `full-ci` label selects every gate, the race suite and every native target; it counts from the next push or reopen.
  - `nightly.yml`: the complete suite with the race detector and every native target on master, once a night when master changed since the last green run, or by `gh workflow run nightly.yml`. Treat a red night like a red PR.
  - Release tags run the same suites (Go without the race detector) beside the builds, and the desktop, server and agent packages and the draft release wait until all of them succeed; only the mobile packages are built before.
  - cache-warm is the only writer of the Go caches. The repository quota is 10 GB: a profile that grows evicts the others, and then the macOS and iOS jobs compile from nothing.
- Keep each test in one CI job. Windows installers are distributed without Authenticode; Minisign updater verification remains required. Preserve release artifact validation, per-kind artifact names and matching-host helper evidence. Pages uses the commands of `website:check` and writes `releases.json`, the updater's fallback when the GitHub API fails.
- Reviewers independently inspect the change and run relevant checks. Reuse observed results for unchanged work; do not rerun the entire suite for every small fix. A review round ends the loop when it finds no high or medium issue; record the remaining low findings in the PR instead of starting another round.

## Branches and Releases

- Branch from the latest `master` and merge back through a reviewed PR with passing gates. No force pushes or unreviewed pushes to `master`.
- Prereleases use only `v<x.y.z>-rc.N` tags (N >= 0); they are GitHub prereleases and never Latest. Stable is the default update channel everywhere, RC is an opt-in per-machine setting that never syncs.
- Release `v*` tags come from `master`. Keep `wails.json`, `package.json`, and `build/config.yml` at `0.0.0`; release builds derive the version from the tag through `NEXTERM_RELEASE_VERSION`.
- Reused CI evidence must match the intended commit and ref. Versioned frontend, native, and mobile release artifacts must be built for that release; do not publish placeholder-version artifacts from master builds.
- Release notes are generated from Conventional Commits plus `.github/release-template.md`. Do not add per-release notes commits or standing gap lists. Record verification limits in the change's PR or review report.
- The Release workflow runs `.github/scripts/release-evidence.mjs` on the complete artifact set before it signs and uploads the draft. Publish the draft once the workflow succeeds; do not download and re-check the assets.

## Review and Collaboration

- Preserve supported inputs, defaults, fallbacks, and existing data behavior unless the PR explicitly changes them. Identify consumers and replacement behavior when removing a path or changing a contract, including AI prompts and tool descriptions.
- Reviewers check the platform table of the PR against the code, and treat a missing platform, touch path or sync decision as a finding of at least medium severity.
- Report findings with evidence, location, impact, and a concrete fix. If the cause is unknown, say "cause not identified". Skipped operations and ignored inputs must remain visible to users.
- When the environment blocks an action (opening a PR, pushing a tag, deleting a remote branch), give the user the exact command to run with `!` and the prepared body file; do not retry or work around it.
- Use Conventional Commits for commits and PR titles. PR descriptions explain the problem, resulting behavior, and verification, including intentional compatibility changes and checks that could not run.
- When work is delegated, use non-overlapping file ownership and keep implementation and review separate. Do not launch child AI processes through shell commands, and do not verify while delegated work is still editing the tree. Delegated work runs focused tests only; the coordinating session runs `task verify` once on the integrated tree, one branch at a time.
- Integrate against the latest `master`, resolve changes as one coherent batch, and validate the final tree before merging. Inspect `git status` and `git diff --staged --stat` before committing.
