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
import { HDR, assertLog, loadWorkflow, runScript } from "./util.js";

const { script, exemptBots } = loadWorkflow(
  ".github/workflows/fork-pr-labels.yml",
);

test("fork-pr-labels.yml", async (t) => {
  assert.ok(exemptBots, "METADATA_EXEMPT_BOTS env missing");

  const cases = [
    {
      name: "opened soft PR ignores stray bullet and 422 createLabel",
      body: "- **Kind:** hard\n" + HDR + "- **Kind:** `soft`\n",
      createStatus: 422,
      add: ["kind/soft", "checkpoint/pending"],
      remove: [],
    },
    {
      name: "swaps kind/soft to kind/hard on edit",
      labels: ["kind/soft", "checkpoint/pending"],
      body: HDR + "- **Kind:** hard\n",
      add: ["kind/hard"],
      remove: ["kind/soft"],
    },
    {
      name: "invalid Kind clears stale label and warns",
      labels: ["kind/hard", "checkpoint/pending"],
      body: HDR + "<!-- - **Kind:** soft -->\n- **Kind:** invalid\n",
      add: [],
      remove: ["kind/hard"],
      warn: /Unrecognized Kind "invalid"/,
    },
    {
      name: "missing section ignores prose Kind and warns",
      labels: ["kind/soft", "checkpoint/pending"],
      body: "- **Kind:** soft\n",
      add: [],
      remove: ["kind/soft"],
      warn: /Missing "## Fork Ledger Metadata" section/,
    },
    {
      name: "closed unmerged removes checkpoint/pending",
      state: "closed",
      merged: false,
      labels: ["kind/soft", "checkpoint/pending"],
      body: HDR + "- **Kind:** soft\n",
      add: [],
      remove: ["checkpoint/pending"],
    },
    {
      name: "exempt bot skips kind/* but gets checkpoint/pending",
      user: "dependabot[bot]",
      body: "Bumps foo.",
      add: ["checkpoint/pending"],
      remove: [],
    },
    {
      name: "already-archived PR does not re-add checkpoint/pending",
      state: "closed",
      merged: true,
      labels: ["kind/soft", "checkpoint/substrate-rl-1.1-2026-12-18"],
      body: HDR + "- **Kind:** soft\n",
      add: [],
      remove: [],
    },
    {
      name: "stacked PR targeting feature branch skips checkpoint/pending",
      base: "fork/ops-release",
      body: HDR + "- **Kind:** fork ops\n",
      add: ["kind/fork-ops"],
      remove: [],
    },
    {
      name: "retargeting stacked PR to dev adds checkpoint/pending",
      labels: ["kind/fork-ops"],
      body: HDR + "- **Kind:** fork ops\n",
      add: ["checkpoint/pending"],
      remove: [],
    },
    {
      name: "backport targeting substrate-1.0 gets checkpoint/pending",
      base: "substrate-1.0",
      body: HDR + "- **Kind:** override\n",
      add: ["kind/override", "checkpoint/pending"],
      remove: [],
    },
  ];

  for (const c of cases) {
    await t.test(c.name, async () => {
      const added = [];
      const removed = [];
      const github = {
        rest: {
          issues: {
            createLabel: async () => {
              if (c.createStatus)
                throw Object.assign(new Error("exists"), {
                  status: c.createStatus,
                });
            },
            addLabels: async ({ labels }) => added.push(...labels),
            removeLabel: async ({ name }) => removed.push(name),
          },
        },
      };
      const context = {
        repo: { owner: "gke-labs", repo: "substrate-rl" },
        payload: {
          pull_request: {
            number: 10,
            state: c.state || "open",
            merged: Boolean(c.merged),
            base: { ref: c.base || "dev" },
            user: { login: c.user || "alice" },
            labels: (c.labels || []).map((name) => ({ name })),
            body: c.body,
          },
        },
      };
      assertLog(
        await runScript(script, {
          github,
          context,
          env: { METADATA_EXEMPT_BOTS: exemptBots },
        }),
        c,
      );
      assert.deepEqual(added, c.add);
      assert.deepEqual(removed, c.remove);
    });
  }
});
