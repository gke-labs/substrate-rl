# Checkpoint reports

One file per checkpoint, named by date and branch: `YYYY-MM-DD-substrate-X.Y.md`.

Reports are terse audit records rendered from [`TEMPLATE.md`](TEMPLATE.md) by `_fork/tools/checkpoint.py report`. Detailed discussion happens in conversation with the maintainer; skip per-file context-only merges and `vendor/` churn, and record only logic changes, behavioral differences, follow-up risks, and adjusted or blocked checks. Never claim the maintainer confirmed an item until they have.

The header's `Status:` line is one of `draft` (initial output of `report`, and dry runs), `in progress` (sealed preview awaiting verdict confirmations, CI, and sign-off), or `finalized` (set only after all verdicts are confirmed and the maintainer gives sign-off, right before `git commit --amend -s`).

Keep prose table cells (`Changes in upstream`, `Final verdict`, `Reason`, `Action needed`, `Validation`, `Summary`) to one short phrase or sentence (target 120 visible characters, measuring link text rather than raw URLs) and do not repeat repo-wide build or test details already listed under `## Validation`. Move overflow detail for `## Absorbed by upstream`, `## Dropped by decision`, `## Carried Over`, and `## API Changes` into sequential `[1]`, `[2]`, … references matched to flat, single-level `- [n]: ...` lines (1–2 sentences, target 240 visible characters) under `## Additional Notes`. Do not use `###` subheadings, nested bullets, or anchor links (`<a id=...>` / `[details](#...)`) in `## Additional Notes`; unnumbered `- ...` bullets are only for report-wide items tied to no single row. Leave any footnote from `## Active stack` directly under that table so it stays a verbatim ledger snapshot.

Write commit hashes as 8-character backticked links pointing at the full commit URL (for example ``[`2dc9ec5b`](https://github.com/gke-labs/substrate-rl/commit/<full-sha>)``), and link every `substrate#N` reference as `[substrate#N](https://github.com/agent-substrate/substrate/pull/N)`, matching `_fork/divergence.md`. Leave a table empty (header only) when it has no rows, and use `- None.` when `## Additional Notes` is empty.

Sections:

- **Absorbed by upstream**: `Change`, `Previous fork commit`, `Changes in upstream` (brief; cite a `[n]` note if longer), `Final verdict` (free text; wait for maintainer confirmation before marking dropped).
- **Dropped by decision**: `Change`, `Previous fork commit`, `Reason`.
- **Carried Over** (every commit in `Active stack`, in stack order): `Change`, `Previous fork commit`, `Commit`, `Maintainer`, `Action needed`, `Validation`.
- **API Changes** (state, schema, and API divergences sorted `breaking` -> `addition` -> `trivial`): `Type`, `Summary`, `Target`, `Origin`, `Final verdict`. Populated by `api_audit` against upstream `main` by default (recorded under `## Validation`; opt out with `--no-upstream-main`), carrying forward `addition` verdicts only when a hidden content digest matches the previous checkpoint report and marking new, modified, or `breaking` items `**FILL IN**`; reviewers also add `manual:<slug>` rows for behavioral changes static scanning misses.
- **Active stack**: exact snapshot of the ledger's `## Divergences` table (same columns, no extra columns, table notes right underneath).
- **Additional Notes**: flat `- [n]: ...` footnotes referenced from the four tables above, plus unnumbered bullets strictly for report-wide notes and helper flags.

The checkpoint helper writes the draft, the agent fills in `**FILL IN**` markers, and `seal` commits the report alongside the ledger. The ledger's [Checkpoints](../divergence.md#checkpoints) section lists every checkpoint and links its report. The [fork guide](../README.md) explains what a checkpoint is.
