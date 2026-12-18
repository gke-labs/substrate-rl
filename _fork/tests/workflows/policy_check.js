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

import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { HDR, ROOT, assertLog, loadWorkflow, runScript } from "./util.js";

const { script } = loadWorkflow(".github/workflows/fork-policy-check.yml");

test("fork-policy-check.yml", async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "wf-policy-"));
  const gitEnv = {
    ...process.env,
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_CONFIG_SYSTEM: "/dev/null",
    GIT_AUTHOR_NAME: "Dev",
    GIT_AUTHOR_EMAIL: "dev@example.com",
    GIT_COMMITTER_NAME: "Dev",
    GIT_COMMITTER_EMAIL: "dev@example.com",
  };
  const git = (...args) =>
    execFileSync("git", args, { cwd: dir, env: gitEnv, encoding: "utf8" });
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));

  git("init", "-q", "-b", "dev");
  fs.mkdirSync(path.join(dir, "_fork/tools"), { recursive: true });
  fs.copyFileSync(
    path.join(ROOT, "_fork/tools/checkpoint.py"),
    path.join(dir, "_fork/tools/checkpoint.py"),
  );
  fs.copyFileSync(
    path.join(ROOT, "_fork/divergence.md"),
    path.join(dir, "_fork/divergence.md"),
  );
  git("add", "-A");
  git("commit", "-q", "-m", "base");
  const baseSha = git("rev-parse", "HEAD").trim();
  const baseLedger = fs.readFileSync(
    path.join(dir, "_fork/divergence.md"),
    "utf8",
  );
  const softHashMatch = baseLedger.match(
    /^\|\s*\[`([0-9a-f]{8})`\]\([^)]+\)\s*\|[^|]+\|\s*soft\s*\|/m,
  );
  if (!softHashMatch) {
    throw new Error("no soft divergence hash found in _fork/divergence.md");
  }
  const softHash = softHashMatch[1];

  const cases = [
    {
      name: "blocks upstream-main",
      base: "upstream-main",
      body: "",
      fail: /must not target `upstream-main`/,
    },
    {
      name: "valid soft PR with CRLF, stray prose, comment, fence, bare URL",
      body:
        "- **Kind:** hard\r\n<!-- ## Fork Ledger Metadata (Required)\r\n- **Kind:** hard -->\r\n" +
        "```md\r\n## Fork Ledger Metadata (Required)\r\n- **Kind:** override\r\n```\r\n" +
        "## Fork Ledger Metadata (Required)\r\n- **Kind:** `soft`\r\n" +
        "- **Upstream:** https://github.com/agent-substrate/substrate/pull/4500\r\n" +
        `- **Depends on:** \`${softHash}\`\r\n- **Notes:** Short reason\r\n`,
    },
    {
      name: "warns when soft PR mixes core and RL files",
      body:
        HDR +
        "- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** Mixed change\n",
      files: ["cmd/ateapi/foo.go", "rl/bar.go"],
      warn: /modifies both core upstream files and RL-isolated files/,
    },
    {
      name: "fails when metadata section is missing",
      body: "no metadata",
      fail: /Missing `## Fork Ledger Metadata \(Required\)`/,
    },
    {
      name: "fails when required fields are missing",
      body: HDR + "empty\n",
      fail: [
        /Missing `- \*\*Kind:\*\*`/,
        /Missing `- \*\*Upstream:\*\*`/,
        /Missing `- \*\*Notes:\*\*`/,
      ],
    },
    {
      name: "fails when follow-up has no Depends on",
      body:
        HDR +
        "- **Kind:** follow-up\n- **Upstream:** N/A\n- **Depends on:** N/A\n- **Notes:** Fix\n",
      fail: /exactly one target/,
    },
    {
      name: "fails when fork ops depends on soft hash",
      body:
        HDR +
        `- **Kind:** fork ops\n- **Upstream:** N/A\n- **Depends on:** \`${softHash}\`\n- **Notes:** Ops\n`,
      files: ["_fork/README.md"],
      fail: new RegExp(`cannot depend on \`${softHash}\``),
    },
    {
      name: "blocks non-fork-ops edit to divergence.md",
      body: HDR + "- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** Soft\n",
      files: ["_fork/divergence.md"],
      ledgerEdit: baseLedger + "\n",
      fail: /PRs must not edit `_fork\/divergence\.md`/,
    },
    {
      name: "allows fork ops prose edit to divergence.md",
      body:
        HDR +
        "- **Kind:** fork ops\n- **Upstream:** N/A\n- **Notes:** Update glossary\n",
      files: ["_fork/divergence.md"],
      ledgerEdit: baseLedger.replace("- **Report**", "- **Report** (updated)"),
    },
    {
      name: "blocks fork ops edit to Divergences",
      body:
        HDR +
        "- **Kind:** fork ops\n- **Upstream:** N/A\n- **Notes:** Bad edit\n",
      files: ["_fork/divergence.md"],
      ledgerEdit: baseLedger.replace("Fork release pipeline", "Edited"),
      fail: /The "Divergences" section in `_fork\/divergence\.md` changed/,
    },
    {
      name: "blocks fork ops Checkpoint Queue table",
      body:
        HDR +
        "- **Kind:** fork ops\n- **Upstream:** N/A\n- **Notes:** Bad queue\n",
      files: ["_fork/divergence.md"],
      ledgerEdit: baseLedger.replace(
        "## Base",
        "| PR | Description |\n| :--- | :--- |\n| #48 | No |\n\n## Base",
      ),
      fail: /"Checkpoint Queue" must not contain a Markdown table/,
    },
  ];

  for (const [i, c] of cases.entries()) {
    await t.test(c.name, async () => {
      git("checkout", "-q", "-B", "case", baseSha);
      if (c.ledgerEdit)
        fs.writeFileSync(path.join(dir, "_fork/divergence.md"), c.ledgerEdit);
      else fs.writeFileSync(path.join(dir, "dummy.txt"), `${i}\n`);
      git("add", "-A");
      git("commit", "-q", "-m", c.name);
      const github = {
        paginate: async () =>
          (c.files || ["cmd/ateapi/foo.go"]).map((filename) => ({ filename })),
        rest: { pulls: { listFiles: "listFiles" } },
      };
      const context = {
        repo: { owner: "gke-labs", repo: "substrate-rl" },
        payload: {
          pull_request: {
            number: 40 + i,
            title: "feat: test",
            body: c.body,
            user: { login: "alice" },
            base: { ref: c.base || "dev" },
          },
        },
      };
      assertLog(await runScript(script, { github, context, cwd: dir }), c);
    });
  }
});
