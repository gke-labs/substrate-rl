---
docsite: false
---

# How to contribute

We'd love to accept your patches and contributions to this project.

## Before you begin

### Sign our Contributor License Agreement

Contributions to this project must be accompanied by a
[Contributor License Agreement](https://cla.developers.google.com/about) (CLA).
You (or your employer) retain the copyright to your contribution; this simply
gives us permission to use and redistribute your contributions as part of the
project.

If you or your current employer have already signed the Google CLA (even if it
was for a different project), you probably don't need to do it again.

Visit <https://cla.developers.google.com/> to see your current agreements or to
sign a new one.

The `cla/google` check also fails on upstream sync PRs, because upstream
authors sign the Developer Certificate of Origin and not the Google CLA. That
failure is expected; see the
[Upstream Sync Policy](fork-policy.md#4-upstream-sync-policy).

### Review our community guidelines

This project follows
[Google's Open Source Community Guidelines](https://opensource.google.com/conduct/).

## Fork Contribution Rules

`gke-labs/substrate-rl` is a soft fork of [`agent-substrate/substrate`](https://github.com/agent-substrate/substrate). To keep upstream syncing and feature streaming fast and low-friction, all contributors must follow the [Fork Operating Policy](fork-policy.md):

1. **Choose the right destination first:**
   - Pure bug fixes or general enhancements unrelated to RL should be opened directly against [`agent-substrate/substrate`](https://github.com/agent-substrate/substrate) (or developed as `upstream-first` branches rooted on `upstream-main`).
   - RL-specific features and RL-motivated performance work target `main` in `gke-labs/substrate-rl`.
2. **Classify every PR:** Fill out the PR template classification (`upstream-first`, `upstream-candidate`, `fork-only`, or `upstream-sync`).
3. **Keep commits and directories isolated:**
   - Place RL-only code in dedicated paths (`rl/`, `benchmarks/rl/`, `docs/rl/`).
   - Never mix `fork-only` changes and `upstream-candidate` core changes in the same commit or PR.
   - Annotate unavoidable fork-only edits to core upstream files with `// FORK-ONLY(substrate-rl): <reason>` (or `# FORK-ONLY(substrate-rl): <reason>`).
4. **Update the divergence ledger:** If your PR modifies core upstream files, update [`docs/fork-divergence.md`](fork-divergence.md) in the same PR.

For exact git commands to sync with upstream or cherry-pick PRs upstream, see the [Upstreaming & Sync Runbook](upstreaming.md).

## Contribution process

### Code reviews

All submissions, including submissions by project members, require review. We
use GitHub pull requests for this purpose. Consult
[GitHub Help](https://help.github.com/articles/about-pull-requests/) for more
information on using pull requests.
