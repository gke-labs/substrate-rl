---
name: fork-api-audit
description: >-
  Audits state, schema, and API divergences on gke-labs/substrate-rl by pairing _fork/tools/api_audit with an independent review of the git diff across Postgres migrations, OpenFGA authz schemas, protobuf wire/JSON definitions, Kubernetes CRDs and admission CEL, snapshot formats, preview gates, and user-facing contract or behavioral APIs. Checks for active collisions against upstream main on branch audits, drafts PR changelog declarations, and vets the `## API Changes` table in checkpoint reports. Use on PRs, during a checkpoint, before cutting a fork release, or whenever asked to audit schema/API lock-in.
---

# Fork API and schema audit

Fork-only Postgres migrations, protobuf field numbers, CRD rules, or snapshot formats can block upgrades to mainline Substrate. Existing CI checks (`buf breaking` and Goose sequential checks) do not catch additive fork-only tags or collisions against upstream `main`.

This skill audits all five divergence surfaces plus semantic/behavioral changes from the actual diff. On PRs it produces the PR change type and changelog declaration; on branch checkpoints it vets `## API Changes` inside `_fork/checkpoints/YYYY-MM-DD-<branch>.md` (the single audit record and release-notes source for that branch, with no separate report file or GitHub issue).

[`_fork/policy.md`](../../../_fork/policy.md) and [`_fork/README.md`](../../../_fork/README.md) define the fork model and change types.

## Limits

- Never post, comment, or react on GitHub (neither agent-substrate/substrate nor gke-labs/substrate-rl).
- Never create standalone historical audit files; PR audit output is ephemeral (conversation / CI job summary) and branch audit output lives strictly inside the checkpoint report's `## API Changes` table.
- Never claim a maintainer confirmed a `Final verdict` in a checkpoint report until they actually have.
- Never push branches or modify non-report repository files during an audit run.
- Keep checkpoint table rows and release-note text strictly public-safe: no internal links, internal benchmark IDs, or non-public codenames.

## The helper

[`_fork/tools/api_audit`](../../../_fork/tools/api_audit) implements the deterministic proto, migration, gate, and compatibility scanners and upstream `main` collision checks (`scan --format markdown|table|json`). `.github/workflows/fork-policy-check.yml` runs `api_audit scan --base HEAD^1 --target HEAD` offline on PR diffs (without fetching upstream `main`) and writes the Markdown report into the job summary (never as a PR comment), while `_fork/tools/checkpoint.py report` checks upstream `main` by default and embeds `## API Changes` directly into the checkpoint report.

Treat `api_audit` as a fast starting floor, **not** the source of truth. Its static path and syntax matchers cannot prove behavioral compatibility, catch subtle breakages inside `trivial` or `addition` diffs, or see API/config changes outside its five path patterns. Always read the actual diff yourself in step 2.

Run `_fork/tools/run-python.sh _fork/tools/api_audit scan --help` for flags (provisions `_fork/tools/venv` from `_fork/tools/requirements.txt` on first run; once provisioned, bare `python3` also picks it up).

The helper is read-only against git and never talks to GitHub. Keep this file, `_fork/tools/api_audit`, `_fork/tools/checkpoint.py`, and `.github/workflows/fork-policy-check.yml` in sync: editing subcommands, flags, change types, or output contracts in one always means checking and updating the others.

## Before you start

Determine the scope first:

- **PR audit** (opening or reviewing a single PR): lock the scan to the PR's commit range against its target merging branch (`dev`, or `substrate-X.Y` for a backport) using `--pr [target-branch]` (or explicit `--base <merge-base> --target <pr-head>`). Upstream `main` collision checks are off by default; leave `--upstream-main` unset unless explicitly asked to check upstream collisions early. Report the PR's highest change type (`breaking` > `addition` > `trivial` > `none`) and draft the PR body's `fork-pg-migration` / `api-schema-divergence` summary when `breaking` or `addition`.
- **Checkpoint / branch audit** (during a checkpoint or before cutting a fork release): confirm which version branch to audit (`substrate-1.1` via `dev` or `substrate-1.1`, or `substrate-1.0`). Omit `--base` so `api_audit` uses the pinned upstream base in `_fork/divergence.md`, fetch upstream `main`, and pass `--upstream-main [ref]` so collision checks compare against current upstream state.

## Procedure

### 1. Run the deterministic scan

For a **PR audit** (scoped strictly to the PR commits):

```bash
python3 _fork/tools/api_audit scan --pr [dev]
```

For a **checkpoint / branch audit** (whole divergence stack against the upstream base in `_fork/divergence.md` and fetched upstream `main`):

```bash
python3 _fork/tools/api_audit scan \
  --target <branch-or-commit> [--base <upstream-base>] --upstream-main [ref]
```

By default (without `--pr` or `--base`), `--base` comes from `_fork/divergence.md` at `--target`, and upstream `main` checks stay off unless `--upstream-main [ref]` is passed (when `ref` is omitted, it auto-detects `upstream/main` or `origin/upstream-main` and errors if missing). Pass `--format table [--prev-report <path>]` to preview the exact `## API Changes` table rows that `checkpoint.py report` generates, or `--fail-on-collision` with `--upstream-main` when scripting a release gate (it exits 2 on collisions and 1 without an upstream `main` ref).

Example runs:

```bash
# PR audit: given a PR branch `feat/my-change` off `origin/dev` (36b94392)
# with commits a1b2c3d4 and e5f6a7b8, audit only those two commits:
python3 _fork/tools/api_audit scan --pr origin/dev --target feat/my-change

# Same PR audit with explicit commits (for example, auditing a fetched PR ref
# or a backport PR targeting `substrate-1.0` without checking it out):
python3 _fork/tools/api_audit scan --base 36b94392 --target e5f6a7b8

# Branch audit: full `substrate-1.1` stack on `dev` (base from _fork/divergence.md)
# checked against fetched `upstream/main` for tag/migration collisions:
python3 _fork/tools/api_audit scan --target dev --upstream-main upstream/main
```

Inspect every surface by eye:

1. **Postgres migrations, `setup.sql`, and OpenFGA `model.fga`:** Keep `cmd/ateapi/internal/store/atepg/migrations/` upstream-only by default. Substrate forbids `-- +goose Down` migrations and does not enable out-of-order replay, so any fork-only migration (even an additive `A` file, or a high offset like `90000+`) poisons sequential `schema_migrations` and is classified `breaking` (switching back to upstream requires manual DDL + `schema_migrations` cleanup or a DB reset). Only an unmodified cherry-pick matching upstream `main` verbatim (`matches upstream/main`) is `addition`. If a fork-only Postgres schema change is truly required, point the author to `_fork/policy.md` (separate `fork_schema_migrations` Goose provider + `rl_migrations/` + `rl_`-prefixed additive objects). Note that whole-file comparisons (`model.fga`, CRDs) report `differs from upstream/main` whenever upstream `main` advances past the release base on the same file, even for an upstream cherry-pick.
2. **Protobufs:** Separate `breaking` edits (upstream collisions, changed/removed fields, enum values, or RPCs) from `addition` items (new fields/enums/RPCs, new persisted or external-plugin proto files) and `trivial` items (comment/validation-only edits, vendored `third_party/` protos, internal ephemeral new protos). Highlight every `COLLISION` and every `unclaimed on upstream/main` tag on persisted messages.
3. **Kubernetes CRDs and admission CEL:** Read the diff on `api/infra/k8s/ate/v1/`, generated CRD manifests, and `manifests/ate-install/*validation*.yaml`. State which cluster objects a fork cluster accepts that mainline Substrate rejects on upgrade.
4. **Snapshot formats and compatibility attributes:** Check diffs on snapshot, checkpoint, restore, and compatibility files. State whether snapshots created by the fork can be restored on mainline Substrate.
5. **Preview gates and user-facing contract APIs:** Verify added/removed preview gates in `internal/preview/preview.go`, HTTP headers, CLI flags, and API validation rules. Note that router, dataplane, and API validation edits only become `addition` (or `breaking` on flag removal) when `x-ate-*` headers or CLI flags change; otherwise they are `trivial`.

### 2. Independently review the full diff

Do not rely on `api_audit` alone. Inspect the commits and changed files across the exact audited range (`<base>..<target>`):

```bash
git log --oneline <base>..<target>
git diff --stat <base>..<target>
```

Read the actual diffs of touched API, runtime, validation, config, manifest, and handler files (not just the files `api_audit` listed), and look specifically for divergences static scanning misses:

- **Semantic and behavioral contract changes:** tighter or relaxed request validation, changed default timeouts/limits/retries, changed HTTP status or gRPC error codes, altered scheduling/authz/routing behavior, or changed semantics of an existing proto field or HTTP header even when its wire tag did not change (for example, buffered request body replay in ingress cache versus upstream's opt-in header).
- **Config, manifest, env var, and non-`pflag` CLI changes:** Helm or install manifest defaults, environment variables, custom or non-`pflag` flag parsers, CLI flags defined outside `cmd/`, JSON/YAML config structs, or node/runtime prerequisites.
- **Misclassified `api_audit` findings:** if `api_audit` reported an edit as `trivial` or `addition` (such as a `router` or `apivalidation` change with no new header/flag, or a snapshot/CRD edit) that actually breaks existing callers or mainline switchback, promote it to `breaking` (or `addition`) in your audit and explain why.
- **Branch-audit ledger cross-check:** in a branch audit, also review every row in `_fork/divergence.md` (especially `hard` rows) and pending `checkpoint/pending` PRs against the diff so no behavioral divergence is omitted.

Document every finding you uncover independently:

- In a **PR audit**, include it in your summary, raise the PR's overall change type if warranted, and fold it into the suggested `api-schema-divergence` / `fork-pg-migration` changelog declaration even if `api_audit` returned `trivial` or `none`. Skip step 3 and stop here.
- In a **checkpoint / branch audit**, continue to step 3.

### 3. Vet `## API Changes` in the checkpoint report

<!-- prettier-ignore -->
> [!NOTE]
> If this is just a PR audit, halt here. Continue to step 3 only for checkpoint or release branch audits.

During a checkpoint, `python3 _fork/tools/checkpoint.py report [--upstream-main <ref> | --no-upstream-main]` checks upstream `main` by default (recording the checked ref under `## Validation` and failing closed if missing unless `--no-upstream-main` is passed) and populates `## API Changes` (`Type`, `Summary`, `Target`, `Origin`, `Final verdict`, sorted `breaking` -> `addition` -> `trivial`) directly in `_fork/checkpoints/YYYY-MM-DD-<branch>.md`. Prior `addition` verdicts carry forward only when the finding's content digest is unchanged; new, modified, and all `breaking` items start as `**FILL IN**`.

Review and update `## API Changes` before sealing or releasing:

- Add any independent behavioral breakage or contract divergence found in step 2 as a row with a stable `manual:<slug>` `Target` (for example `` `manual:ingress-cache-body-replay` ``) and `**FILL IN**` in `Final verdict`, keeping the table sorted `breaking` -> `addition` -> `trivial`.
- Promote any misclassified `trivial` or `addition` row to `breaking` (or `addition`) if step 2 showed real breakage, and set its `Final verdict` to `**FILL IN**`.
- Keep `Summary` and `Final verdict` terse (<= 120 visible chars); move longer upgrade or collision detail to a `[n]` footnote under `## Additional Notes`.
- Surface every `**FILL IN**` row (and every `breaking` / collision finding) to the maintainer in conversation. Do not replace `**FILL IN**` with a confirmed verdict until the maintainer approves it; `checkpoint.py sign-off` blocks finalizing while any `**FILL IN**` remains.
- When cutting a fork release, draw the public-safe API and upgrade release notes directly from the `breaking` and `addition` rows of the latest checkpoint report's `## API Changes` table.
