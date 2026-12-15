// Copyright 2026 The Agent Substrate Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

import assert from "node:assert/strict";
import test from "node:test";
import { assertLog, loadWorkflow, runScript } from "./util.js";

const { script } = loadWorkflow(".github/workflows/fork-checkpoint-labels.yml");
const LEDGER =
  "# Fork Divergence Ledger\r\n\r\n## Checkpoints\r\n\r\n" +
  "| Date | Base | Absorbed | Dropped | Report |\r\n| :--- | :--- | :--- | :--- | :--- |\r\n" +
  "| 2026-12-18 | v1.1.0-rc.1 to v1.1.0 | N/A | N/A | [report](checkpoints/2026-12-18-substrate-1.1.md) |\r\n\r\n## Glossary\r\n";

test("fork-checkpoint-labels.yml", async (t) => {
  const cases = [
    {
      name: "tag push swaps wave labels, dedups PRs, and ignores 404 removeLabel",
      eventName: "push",
      ref: "refs/tags/substrate-rl-1.1-2026-12-18",
      report:
        "# Checkpoint\r\n\r\n- Status: finalized\r\n- Included PRs: #30, #38, #39, #38\r\n\r\n## Validation\r\n",
      remove404: true,
      created: ["checkpoint/substrate-rl-1.1-2026-12-18"],
      added: [
        [30, "checkpoint/substrate-rl-1.1-2026-12-18"],
        [38, "checkpoint/substrate-rl-1.1-2026-12-18"],
        [39, "checkpoint/substrate-rl-1.1-2026-12-18"],
      ],
      removed: [
        [30, "checkpoint/pending"],
        [38, "checkpoint/pending"],
        [39, "checkpoint/pending"],
      ],
    },
    {
      name: "workflow_dispatch with Included PRs: None is a clean no-op",
      eventName: "workflow_dispatch",
      inputs: { tag: "substrate-rl-1.1-2026-12-18" },
      report:
        "# Checkpoint\n\n- Status: finalized\n- Included PRs: None\n\n## Validation\n",
      created: [],
      added: [],
      removed: [],
    },
    {
      name: "legacy report without Included PRs warns and skips",
      eventName: "push",
      ref: "refs/tags/substrate-rl-1.1-2026-12-11",
      report: "# Checkpoint\n\n- Status: finalized\n\n## Validation\n",
      created: [],
      added: [],
      removed: [],
      warn: /Missing "Included PRs" item in header list/,
    },
  ];

  for (const c of cases) {
    await t.test(c.name, async () => {
      const created = [];
      const added = [];
      const removed = [];
      const files = {
        "_fork/divergence.md": LEDGER,
        "_fork/checkpoints/2026-12-18-substrate-1.1.md": c.report,
      };
      const github = {
        rest: {
          repos: { getContent: async ({ path: p }) => ({ data: files[p] }) },
          issues: {
            createLabel: async ({ name }) => created.push(name),
            addLabels: async ({ issue_number, labels }) =>
              added.push([issue_number, ...labels]),
            removeLabel: async ({ issue_number, name }) => {
              removed.push([issue_number, name]);
              if (c.remove404)
                throw Object.assign(new Error("not found"), { status: 404 });
            },
          },
        },
      };
      const context = {
        eventName: c.eventName,
        ref: c.ref || "",
        repo: { owner: "gke-labs", repo: "substrate-rl" },
        payload: { inputs: c.inputs || {} },
      };
      assertLog(await runScript(script, { github, context }), c);
      assert.deepEqual(created, c.created);
      assert.deepEqual(added, c.added);
      assert.deepEqual(removed, c.removed);
    });
  }
});
