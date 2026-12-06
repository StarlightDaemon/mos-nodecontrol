# AGENTS.md

## Repository purpose

`StarlightDaemon/mos-nodecontrol` is **MOS NodeControl**, an unofficial open-source community plugin for MOS (a Devuan-based NAS operating system). It turns independent MOS servers into nodes under one control: one dashboard for every node and, later, stopping a workload (an LXC container first, then Docker, then VMs) on one node and starting it on another. It is a federation of independent nodes, not a high-availability cluster: no automatic failover and no consensus in the early versions.

Plugin id: `nodecontrol` (MOS's folder name for the plugin). Repository, Go module and Debian package: `mos-nodecontrol`. Licence: MIT. Supported platform: MOS 0.6.3-stable and 0.6.4-stable (the list is `nodecontrol_supported_mos` in `functions` and `supportedVersions` in `agent/internal/mos`). Current stage: early beta, 0.9.x. Every feature planned for 1.0 is built; what remains is proof on real MOS servers and the hardening listed in `docs/ROADMAP.md`. `docs/DEVELOPMENT.md` has the resume checkpoint.

This file is the authoritative instruction set for every agent working here (Claude Code, Codex, Gemini CLI). `CLAUDE.md` only points to it.

## Authoritative project documents

- `README.md`: what it is and is not, status, building.
- `DECISIONS.md`: durable design decisions, including every deviation from the original layout proposal.
- `CHANGELOG.md`: version record.
- `docs/README.md`: documentation index.
- `docs/DESIGN.md`: architecture and where later milestones plug in.
- `docs/mos-platform-notes.md`: verified MOS facts with upstream file, line and commit. Read before touching packaging, hooks or state handling.
- `docs/TESTING.md`: local tests and the lab acceptance checklist.
- `docs/PAIRING.md`: discovery and pairing protocol as built. Read before touching `agent/internal/federation`.
- `docs/OPEN-LOOPS.md`: follow-up register.
- `docs/DEVELOPMENT.md`: ordered development record and resume checkpoint. Update it after each bounded piece of work.
- `VERSION`: the single source of truth for the version.

## Layout

| Path | What it is |
|---|---|
| `agent/` | Go module. `cmd/nodecontrold` (the agent), `cmd/nodecontrol-ctl` (the command the page runs), `internal/` packages. |
| `page/` | The MOS plugin page (Vue, Module Federation). `plugin.config.js` is read by MOS with regular expressions. |
| `functions`, `settings.json` | Plugin hooks and default settings. MOS reads both from the repository root. |
| `packaging/` | `.deb` maintainer script, `build-release.sh`, `build-installer.py` (one-command installer) and the private Windows kit. |
| `maintainer.json`, `plugins/` | This repository is also its own MOS Hub repository: MOS reads these two from `main`. |
| `tests/` | Shell tests (Go tests sit beside the code). |
| `.github/workflows/` | `ci.yml` and `release.yml`. |

## Commands

```text
make test         vet, gofmt, shellcheck, metadata and hygiene checks, Go tests, shell tests
make package      build and write dist/ (the .deb, its .md5, the side-load tarball, SHA256SUMS)
make installer    write dist/install.sh (one-command installer; after make package)
make test-package check what package produced
make build-agent ARCH=arm64   cross-compile check
make test-race, make test-page, make test-artifact   race detector, page tests, archive metadata test
```

`make test` stops at once when the test folder (`NC_TEST_TMP`, default `.tmp` in the working tree) has a path longer than 72 bytes; set it to a shorter folder (see `docs/TESTING.md`).

Everything the build writes stays inside the working tree (`.cache`, `.tmp`, `agent/bin`, `page/dist`, `dist`; all ignored by Git).

## Rules

1. **Plugin id.** `nodecontrol` in `page/plugin.config.js` must equal the repository name without its `mos-` prefix, or MOS cannot tell an existing install from a new one (DECISIONS D-001). `tests/pluginconfig_test.sh` checks it.
2. **Version.** Plain `X.Y.Z` only, in `VERSION`, `page/plugin.config.js`, tags and releases. No `v` prefix, no suffix. MOS silently ignores any other version folder at boot (DECISIONS D-003).
3. **No MOS source code.** MOS's API and frontend are AGPL-3.0. Read them to learn interfaces; cite file, line and commit in the docs; never paste code.
4. **Never write to `/boot/config`.** It belongs to MOS. The agent refuses a state directory inside it.
5. **`functions` is sourced, not executed.** Function definitions only: no variables, no output, no commands at top level. `tests/functions_test.sh` checks this.
6. **`mos_start` returns at once.** The agent starts fully detached with all three standard streams on `/dev/null`, or the MOS boot script never finishes.
7. **Start-up must not need the network or a mounted pool.** Retry with backoff. Never write bulk data into RAM-backed paths.
8. **Uninstall keeps the node identity and state.**
9. **Public repository.** No private IP addresses, host names, lab details, topology or credentials anywhere: code, docs, tests, commit messages. `make hygiene` scans for the common cases. Never commit handoffs or research notes; they live outside this repository.
10. **Host boundary.** Never connect to any host other than the development machine. Tests must not bind a network port; Unix sockets inside a test directory are fine. Any test that starts an agent sets `NODECONTROL_LAN=off` or injects the network through `agent.Options`; `make test` exports the variable.
11. **Tests use short temporary directories** inside the working tree (`NC_TEST_TMP`, default `.tmp`), clean up every process they start, and never touch the system temp directory.
12. **No sudo, no system changes.** Do not stop, start or reconfigure services, start Docker, or create users. If a build tool is missing, stop and report it.
13. **Commits carry the maintainer's identity only.** No `Co-Authored-By` or other agent trailers.

## Efficiency

The agent runs on a NAS. Keep idle behaviour cheap: no polling loops faster than needed, no wake-ups when nothing changed, minimal writes to the boot disk. Back efficiency claims with measurements.

## Mutation discipline

Before changing repository state:

1. Verify the exact repository: `git rev-parse --show-toplevel`.
2. Verify the target branch and starting commit.
3. Read the current instructions and the documents relevant to the change.
4. Preserve unrelated tracked files unless deletion is explicitly authorised.
5. Match how you test to what the change needs: local checks do not prove behaviour on a MOS node.

Treat these as separate authority boundaries unless explicitly granted together (see Standing delegation v1 below): file changes, commits, remote branch updates, pull requests, merges, tags and releases, deployment and publication. A tool's capability does not grant authority.

## Verification discipline

Report what actually ran and where. Local tests, GitHub-side checks and tests on a real MOS node are different evidence; do not claim one from another. Behaviour that needs a real node stays listed in `docs/TESTING.md` and `docs/OPEN-LOOPS.md` until a node test passes.

## Standing delegation v1 (operator: StarlightDaemon)
Applies to every agent working in this repo: Claude Code, Codex, Gemini CLI.

Do without asking, then report once at the end of the task:
- Read, build, test, lint. Wait for CI yourself; don't hand back "pending".
- Create agent branches (claude/*, codex/*, gemini/*); commit, rebase,
  fast-forward and merge them. Create agent worktrees.
- Push agent branches (never force). Open and update PRs; enable auto-fix.
- Merge a PR into the default branch when all checks pass, no review
  requests changes, and the merge doesn't publish (see Publication surface).
- Delete agent branches, local and remote, once their commits are in the
  default branch or another pushed branch.
- Keep records current: HANDOFF, OPEN-LOOPS, CHANGELOG and any doc that
  describes branch or PR state.

Ask once, in one message listing everything pending:
- Tags, releases, leaving a -dev version, or any merge that publishes.
- Force push, or rewriting history that's already pushed.
- Any other deletion: worktrees, backup refs, files or branches an agent
  didn't create, commits that exist nowhere else.
- Committing, moving or discarding StarlightDaemon's uncommitted work.
- CI workflows, branch protection, repo settings, secrets, agent permission
  settings, and this section.
- Anything against live hosts, services or devices.

Stop and report: failing checks you can't fix within the task, conflicts in
files StarlightDaemon is editing, or anything this section doesn't cover.

### Publication surface

- MOS installs only from a GitHub release: it downloads the release's `.deb` and the source archive of the release tag. Merging to `main` publishes no plugin code.
- This repository is its own MOS Hub repository: MOS clones `main` and reads `maintainer.json` and `plugins/mos-nodecontrol.json`. Changing those two files on `main` changes what every MOS Hub that lists this repository shows, so treat it as publication.
- A release goes out only by a plain `X.Y.Z` tag plus a GitHub release (`release.yml` builds the assets; it is never run without approval).
- Adding the plugin to any other MOS Hub repository (for example the MOS known-repositories list) is a separate publication step.
- Both need the maintainer's approval, per Standing delegation v1.

The maintainer approved public GitHub publication on 2026-12-05: `StarlightDaemon/mos-nodecontrol`, pushed with a repository-only deploy key, first public release 0.9.6. Creating the GitHub repository and its settings stay the maintainer's step.
