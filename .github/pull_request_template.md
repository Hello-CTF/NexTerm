## Problem and resulting behavior

## Platforms

<!-- "works", "works differently: ..." or "cannot: <OS rule>". Write "no platform-visible change" instead of the table when nothing a user sees changes. -->

| macOS | Windows | Linux | Android phone | Android tablet/foldable | iPhone | iPad | Browser mode |
|---|---|---|---|---|---|---|---|
|  |  |  |  |  |  |  |  |

- Touch path for every new action:
- Synced through the account, or local because:

## Verification

<!-- CI skips the Go, database, frontend and quality suites for maintainers' branches (AGENTS.md, Validation). Paste the summary that `task verify:pr` prints, with its commit. Forks: CI runs these suites, name the focused tests you ran. -->

```text
task verify:pr:
```

- Other checks, and checks that could not run:

## Pre-release checks (release PRs and anything touching signing, packaging, the updater, privacy runtime or UI layout)

CI cannot do these; tick each on a real device before tagging, or state why not.

- [ ] macOS Apple Silicon: install the signed dmg, launch the app, enable the local privacy model and confirm redaction works under the hardened runtime
- [ ] Windows: run the NSIS installer, launch, upgrade over the previous version, uninstall cleanly
- [ ] Linux: `apt install` the deb, then in-app update from the previous release
- [ ] UI at narrow window width (mobile-like) and in the light theme: rail, AI panel, asset tree and status bar are usable, no clipped or duplicated buttons
- [ ] Release notes preview shows BREAKING CHANGE footers in full
