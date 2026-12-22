<!-- The PR title becomes the release note. Write it for users. -->
<!-- Every PR (including drafts and small fixes) must link an issue with the `ready-for-pr` label. See CONTRIBUTING.md. -->

Why is this needed?

<!-- Keep `Fixes #NNN` if this PR fully resolves the issue, or replace with `Part of #NNN` so merging does not close it early. -->
Fixes #

<!-- e.g. "AI-assisted, I reviewed and tested it." No AI co-author trailers. -->
AI use:

<!-- Breaking change or upgrade note (such as a worker pod template change)? Describe what users must do or expect on upgrade and ask for the `breaking-change` or `upgrade-note` label. -->

- [ ] Tests pass
- [ ] Docs updated

<!-- FORK-ONLY(substrate-rl): Fork ledger metadata and hygiene checklist -->
## Fork Ledger Metadata (Required)

CI validates this block, mirrors `Kind` to a PR label, and uses it at the next checkpoint so PRs never edit `_fork/divergence.md` (see [Kinds of divergence](https://github.com/gke-labs/substrate-rl/blob/dev/_fork/policy.md#kinds-of-divergence)):

- **Kind:** <!-- REQUIRED: `fork ops`, `soft`, `hard`, `override`, or `follow-up` -->
- **Upstream:** <!-- REQUIRED: [substrate#N](https://github.com/agent-substrate/substrate/pull/N), full PR URL, or `N/A` -->
- **Depends on:** N/A <!-- `N/A`, backticked 8-char hash from Divergences (e.g. `8592e961`), or pending `#PR` (required single target for `follow-up`) -->
- **Notes:** <!-- REQUIRED (<= 100 chars): short reason or context for the ledger row (why carried, upstream plan, or follow-up scope) -->
- **Maintainer:** <!-- optional; defaults to @author, or comma-separated @handles -->
- **Description:** <!-- optional short summary <= 60 chars for the ledger; defaults to PR title -->

Also confirm:

- [ ] The PR has one purpose and does not mix fork-only code with changes meant for upstream.
- [ ] Fork-only edits to upstream's files are marked `FORK-ONLY(substrate-rl):`, and fork-only additions inside core packages are in same-package `rl_*.*` / `*_rl.*` files.

### State, Schema, and API Impact

Leave both unchecked when this PR has no `breaking` or `addition` findings (trivial edits are silent in CI). The Fork Policy Check job summary includes the detailed `api_audit` report whenever any surface is touched.

- [ ] `fork-pg-migration`: <!-- REQUIRED (CI fails without a reason) if touching `cmd/ateapi/internal/store/atepg/migrations/*.sql` (always `breaking` unless an unmodified upstream cherry-pick, since Substrate forbids Goose Down/out-of-order migrations) or `pkg/postgressetup/setup.sql`. State why this cannot land upstream first, or confirm it is an unmodified upstream cherry-pick. -->
- [ ] `api-schema-divergence`: <!-- REQUIRED (CI fails without a changelog summary) when this PR has `breaking` or `addition` findings on `.proto` files, CRDs/CEL, `model.fga`, snapshot formats, preview gates, CLI flags, or dataplane/router/validation headers or flags. -->
