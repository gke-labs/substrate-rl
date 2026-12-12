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

<!-- FORK-ONLY(substrate-rl): Fork classification and hygiene checklist -->
## Fork Classification (Required)

- **Target branch:** <!-- `dev`, or an older `substrate-X.Y` for a backport -->
- **Kind:** <!-- `fork ops`, `soft`, `hard`, `override`, or `follow-up` -->
- **Upstream issue or PR:** <!-- URL, or N/A -->

Check **exactly one** classification (see the [fork policy](https://github.com/gke-labs/substrate-rl/blob/dev/_fork/policy.md#classification)):

- [ ] `upstream-first`: a general fix, performance win, or hook that goes to agent-substrate/substrate first, or at the same time.
- [ ] `upstream-candidate`: a change developed in this fork that is generally useful and planned for upstream.
- [ ] `fork-only`: an RL-specific feature, benchmark, experiment, or fork ops change that is not meant for upstream right now.
- [ ] `upstream-sync`: code upstream has already merged (a cherry-pick of an upstream commit), or cleanup of fork code upstream has absorbed.

Also confirm:

- [ ] Row added or updated in the Checkpoint Queue in [`_fork/divergence.md`](https://github.com/gke-labs/substrate-rl/blob/dev/_fork/divergence.md). The Divergences table is untouched.
- [ ] The PR has one purpose and does not mix `fork-only` code with changes meant for upstream.
- [ ] Fork-only edits to upstream's files are marked `FORK-ONLY(substrate-rl):`, and fork-only additions inside core packages are in same-package `rl_*.*` / `*_rl.*` files.
