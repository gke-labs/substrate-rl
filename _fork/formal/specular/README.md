# Specular Model Checking

This directory holds modeling guidance files for running
[Specular](https://github.com/specular-org/Specular) against
`gke-labs/substrate-rl`. Specular generates TLA+ specifications, validates them
against traces, runs TLC, and attempts to confirm counterexamples against the
source code.

Generated `.tla` files, `.cfg` files, harnesses, and persistent CI state stay
outside this repository. Keep only the guidance files here.

## Targets

| Target | Guidance file | Subsystem |
| --- | --- | --- |
| `leases` | [leases-guidance.md](leases-guidance.md) | `atelet` and image provider plugin lease lifecycle, reconciliation, and drain |
| `authz` | [authz-guidance.md](authz-guidance.md) | `ateapi` OpenFGA authorization cache, singleflight, and policy invalidation |
| `controlapi` | [controlapi-guidance.md](controlapi-guidance.md) | `ActorTemplateReconciler`, `DeleteActorTemplate`, and actor lifecycle leases |

Each target and each independently evolving branch needs its own persistent CI
directory. Specular accepts one target per `--ci-init` run.

## Prerequisites

Install Specular and its dependencies (Python 3.10+, `uv`, JDK 21+, Maven, Git,
Bash, `gh`, Go, and a supported agent CLI such as `codex` or `claude-code`):

```bash
git clone https://github.com/specular-org/Specular.git
cd Specular
uv tool install -e .
specular setup
```

Use a standalone Git clone of `gke-labs/substrate-rl` for `--artifact`.
Specular's `--keep-original` snapshot copy rejects linked Git worktrees,
submodules, nested repositories, external symlinks, and shared Git objects.

## One-shot run with `--keep-original`

By default, `specular run` edits the `--artifact` checkout directly during
harness generation and bug reproduction. Pass `--keep-original` so every phase
runs on a private copy and writes a reviewable `changes.patch` under
`runs/<run-id>/<name>/`:

```bash
REPO=/work/substrate-rl
specular run \
  --keep-original \
  --agent=codex \
  --model=MODEL_NAME \
  --effort=high \
  --artifact="${REPO}" \
  --guidance="${REPO}/_fork/formal/specular/leases-guidance.md" \
  "leases|gke-labs/substrate-rl|Go|Image provider lease lifecycle"
```

## Persistent CI on `dev`

Store persistent CI state outside the checkout under
`<ci-root>/<branch-key>/<target>`, where `<branch-key>` replaces `/` with `--`.
The workflow script `.github/scripts/fork/run-specular.sh` expects this layout.

### Initialize a baseline

Check out `dev` in a standalone clone and initialize each target once with
`--ci-init`:

```bash
REPO=/work/substrate-rl
CI_ROOT=/work/specular-ci
git -C "${REPO}" checkout dev

specular run --ci-init \
  --keep-original \
  --ci-dir="${CI_ROOT}/dev/leases" \
  --agent=codex \
  --model=MODEL_NAME \
  --effort=high \
  --artifact="${REPO}" \
  --guidance="${REPO}/_fork/formal/specular/leases-guidance.md" \
  "leases|gke-labs/substrate-rl|Go|Image provider lease lifecycle"
```

Repeat with `authz` and `controlapi` and their matching guidance files.

### Check new commits incrementally

After pulling new fast-forward commits onto `dev`, run `--incremental` against
the same CI directory. Specular reuses the stored repository path, guidance,
model, and harness, and runs on a private snapshot copy:

```bash
specular run --incremental \
  --ci-dir="${CI_ROOT}/dev/leases" \
  --agent=codex \
  --model=MODEL_NAME \
  --effort=high
```

Completed runs update `current/model/` and record reports under
`runs/<run-id>/`. Inspect `ci-report.md`, `ci-verdict.json`, and
`ci-result.json`. Run checks that share a CI directory one at a time.

Resume an interrupted run without repeating `--ci-init` or `--byom`:

```bash
specular run --ci-dir="${CI_ROOT}/dev/leases" --run-id=<run-id>
```

## Checkpoint rebases and `sync/preview-*`

Both `specular run --incremental` and `specular ci` require the previous
baseline commit to be a Git ancestor of the target commit
(`git merge-base --is-ancestor`). A fork checkpoint rebases `dev` onto a new
upstream release and rewrites history, so incremental checks fail against the
old CI directory.

Check a `sync/preview-*` branch in a separate directory, and re-initialize `dev`
after each checkpoint rebase. Pass `--byom` to seed the new baseline from the
previous `current/model/` directory, or omit `--byom` to start fresh:

```bash
REPO=/work/substrate-rl
CI_ROOT=/work/specular-ci
git -C "${REPO}" checkout sync/preview-1.2

specular run --ci-init \
  --keep-original \
  --ci-dir="${CI_ROOT}/sync--preview-1.2/leases" \
  --byom="${CI_ROOT}/dev/leases/current/model" \
  --agent=codex \
  --model=MODEL_NAME \
  --effort=high \
  --artifact="${REPO}" \
  --guidance="${REPO}/_fork/formal/specular/leases-guidance.md" \
  "leases|gke-labs/substrate-rl|Go|Image provider lease lifecycle"
```

Keep the `--byom` source directory unchanged until initialization and any resume
finish. `--byom` cannot be combined with `--incremental` or `--skip-*` flags.
Once the checkpoint moves `dev`, archive the old `${CI_ROOT}/dev/<target>`
directory and run `--ci-init` into a fresh `${CI_ROOT}/dev/<target>` directory
(or promote the `sync--preview-*` directory if `dev` fast-forwards from the
exact preview commit).

## Exit codes and sticky exit code 2

| Exit code | Meaning |
| --- | --- |
| `0` | Check completed with no active `REPRODUCED` or `ENV_LIMITED` findings. `MASKED` findings emit a warning and still exit `0`. |
| `2` | Current confirmation results contain at least one `REPRODUCED` or `ENV_LIMITED` finding. |
| Other nonzero | Check did not finish, or failed due to configuration, provider, or tool error. Check `ci-result.json` for `failure` and `resume`. |

Exit code `2` is sticky across incremental runs. Specular carries unresolved
`REPRODUCED` and `ENV_LIMITED` findings forward and returns `2` even when the
new commit did not introduce them. A remaining `PENDING REPAIR` also fails CI.
`NEEDS MORE INFO` and `DEFERRED` do not block new findings. Read
`ci-verdict.json` and `ci-report.md` to tell a newly introduced bug apart from
a carried-over finding.

## GitHub Actions workflow

[`.github/workflows/fork-specular.yml`](../../../.github/workflows/fork-specular.yml)
triggers only on `workflow_dispatch`. It has no `push` trigger and no pull
request trigger, and its `schedule` block stays commented out until a dedicated
runner labeled `[self-hosted, Linux, specular]` is provisioned. This prevents
stuck queued jobs and keeps pull request code away from LLM credentials.

Configure these repository variables before dispatching the workflow:

- `SPECULAR_CI_DIR` (required): root directory holding `<branch-key>/<target>`
  directories, initialized under the runner's user account.
- `SPECULAR_MODEL` (required): explicit model name for the chosen agent.
- `SPECULAR_AGENT` (optional, default `codex`): agent adapter name.
- `SPECULAR_EFFORT` (optional, default `high`): reasoning effort level.
- `SPECULAR_CI_BRANCH` (optional, default `dev`): default branch for manual and
  scheduled runs.
- `SPECULAR_CI_ENVIRONMENT` (optional, default `1`): bump when the runner
  toolchain or configuration changes so stale results are not reused.

The `upload_reports` input defaults to `false` because this repository is
public and workflow artifacts can contain bug reproductions. Full reports stay
under `SPECULAR_CI_DIR` on the runner. Keep `upload_reports` set to `false` for
`authz` and other security-sensitive runs, and review reports privately before
sharing them.
