# Fork Divergence Ledger

This ledger lists what gke-labs/substrate-rl carries on top of [agent-substrate/substrate](https://github.com/agent-substrate/substrate). The [fork guide](README.md) explains how rows are added and retired, and [policy.md](policy.md#the-ledger) has the rules.

It has two tables:

- **Divergences** is what the fork carries as of the last checkpoint: one row per commit on the version branch, in the same order as `git log`. Only a checkpoint writes it, in the checkpoint commit at the tip of the version branch. A PR never edits it.
- **Checkpoint Queue** has one row per PR merged into `dev` after that. A PR adds its own row there, or updates the row it belongs to. The next checkpoint moves the rows into Divergences and empties the queue.

Keep every cell short, so the tables stay readable on a narrow screen. Only Notes may hold a short sentence, and longer text can use a numbered footnote right under the table.

Dependabot PRs do not add a row to the Checkpoint Queue. The checkpoint folds each one into the commit that owns the dependency, or into the dependency overrides commit, so it ends up under a row in Divergences.

**Checkpoints**, near the end, is the log of checkpoints, newest first: when each one was, which base it moved from and to, what upstream absorbed, what was dropped, and a link to its report. The reports are files under [`checkpoints/`](checkpoints/).

Only a checkpoint edits Divergences, Base, and Checkpoints. On a version branch, the checkpoint commit is the one commit that writes this file's tables: a PR's row change is taken out of its commit when the checkpoint sorts it into the stack. The [glossary](#glossary) at the end explains each column.

## Divergences

| Commit(s) | Description | Kind | Added Date | Upstream | Depends on | Maintainer | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |

## Checkpoint Queue

| PR | Description | Kind | Added Date | Upstream | Depends on | Maintainer | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |

## Checkpoints

| Date | Base | Absorbed | Dropped | Report |
| :--- | :--- | :--- | :--- | :--- |

## Glossary

- **Commit(s)** is the 8-character hash of the row's commit, in backticks and linked to its full commit URL: ``[`2dc9ec5b`](commit URL)``. A rebase changes every hash, so each checkpoint refreshes this column. A commit cannot hold its own hash, which is why a PR never writes it.
- **PR** is the fork PR's number, `#N`, or N/A when there is none. Only the Checkpoint Queue has this column.
- **Description** names the change in a few words.
- **Kind** is `fork ops`, `soft`, `hard`, or `override`, and in the Checkpoint Queue it can also be `follow-up`. It says how long the change is expected to stay and which layer of the stack it sits in. [policy.md](policy.md#kinds-of-divergence) defines each kind.
- **Added Date** is the day the change entered the fork, as YYYY-MM-DD. A PR writes the day it was opened. The date stays the same through every checkpoint, which a commit's own date does not. A soft row older than a month is flagged at the next checkpoint.
- **Upstream** holds links to upstream PRs, separated by commas, or N/A: `[substrate#4024](PR URL)`. Nothing else goes here, not even a status. Reasoning goes in Notes.
- **Depends on** names the rows this one needs, or N/A. It is never blank. In Divergences it holds 8-character hashes in backticks, such as `` `2dc9ec5b` ``, written exactly as in the other row's Commit(s) cell. Each checkpoint refreshes them. In the Checkpoint Queue it holds such a hash, or the `#N` of another row in the queue. A fork ops row never depends on a row of another kind.
- **Maintainer** is who owns the change and drives its upstream PRs.
- **Notes** is a few words or a short sentence, and most rows need nothing more. Longer text can use a numbered footnote: `[1]` in the cell, and a list item `- [1]: text` right under the same table. These are table footnotes, written as plain text, so they stay under their table on every viewer. In the Checkpoint Queue, use the PR's number as the footnote's number, so that two PRs never pick the same one. The checkpoint renumbers them when it moves rows into Divergences. When a commit's title does not already carry its fork PRs as `(#N)`, Notes starts with them: `PRs: #8, #9`.
- **Date**, in Checkpoints, is the day of the checkpoint, as YYYY-MM-DD.
- **Base**, in Checkpoints, is the upstream base the checkpoint moved from and to, such as `v1.1.0-rc.1 to v1.1.0`. A checkpoint that kept its base names it once.
- **Absorbed** lists the changes that left the fork at this checkpoint because the new base has them. A change is named by its upstream PR links, or by its fork PR numbers when it has no upstream PR. After six names the cell ends with `and N more`. N/A when there are none.
- **Dropped** lists the changes that were left out although upstream did not merge them, named the same way. Each one has the maintainer's reason in the report.
- **Report** links the checkpoint's report: `[report](checkpoints/<date>-<branch>.md)`. The file is committed in the same checkpoint commit.
