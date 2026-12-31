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

const SOFT_HASH = "11111111";
const FIXTURE_LEDGER = `# Fork Divergence Ledger

## Divergences

| Commit(s) | Description | Kind | Added Date | Upstream | Depends on | Maintainer | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| [\`00000001\`](https://github.com/gke-labs/substrate-rl/commit/0000000100000000000000000000000000000001) | Fork release pipeline | fork ops | 2026-11-23 | N/A | N/A | @alice | Fixture fork ops row |
| [\`${SOFT_HASH}\`](https://github.com/gke-labs/substrate-rl/commit/${SOFT_HASH}00000000000000000000000000000001) | Fixture soft change | soft | 2026-12-09 | N/A | N/A | @alice | Fixture soft row |

## Checkpoint Queue

Pending PRs are tracked via GitHub PR labels and descriptions.

## Base

- **Branch:** \`substrate-1.1\`
- **Upstream base:** v1.1.0 ([\`abcdef01\`](https://github.com/gke-labs/substrate-rl/commit/abcdef0100000000000000000000000000000001))

## Checkpoints

| Date | Base | Absorbed | Dropped | Report |
| :--- | :--- | :--- | :--- | :--- |
| 2026-12-16 | v1.1.0-rc.1 to v1.1.0 | N/A | N/A | [report](checkpoints/2026-12-16-substrate-1.1.md) |

## Glossary

- **Report** links the checkpoint's report.
`;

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
  fs.cpSync(
    path.join(ROOT, "_fork/tools/api_audit"),
    path.join(dir, "_fork/tools/api_audit"),
    { recursive: true },
  );
  fs.writeFileSync(path.join(dir, "_fork/divergence.md"), FIXTURE_LEDGER);
  git("add", "-A");
  git("commit", "-q", "-m", "base");
  const baseSha = git("rev-parse", "HEAD").trim();
  const baseLedger = FIXTURE_LEDGER;
  const softHash = SOFT_HASH;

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
      name: "treats *_rl_test.go as RL-isolated alongside *_rl.go",
      body:
        HDR +
        "- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** RL-only change\n",
      files: [
        "cmd/ateapi/internal/scheduling/gpu_rl.go",
        "cmd/ateapi/internal/scheduling/gpu_rl_test.go",
      ],
    },
    {
      name: "warns when soft PR mixes core file and *_rl_test.go",
      body:
        HDR +
        "- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** Mixed test\n",
      files: ["cmd/ateapi/foo.go", "cmd/ateapi/foo_rl_test.go"],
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
    {
      name: "blocks undeclared Postgres migration",
      body:
        HDR + "- **Kind:** hard\n- **Upstream:** N/A\n- **Notes:** PG test\n",
      commitFiles: {
        "cmd/ateapi/internal/store/atepg/migrations/999999_fork.sql":
          "-- +goose Up\nSELECT 1;\n",
      },
      fail: /`fork-pg-migration`/,
    },
    {
      name: "allows declared Postgres migration",
      body:
        HDR +
        "- **Kind:** hard\n- **Upstream:** N/A\n- **Notes:** PG test\n\n" +
        "- [x] `fork-pg-migration`: Unmodified upstream cherry-pick\n",
      commitFiles: {
        "cmd/ateapi/internal/store/atepg/migrations/999999_fork.sql":
          "-- +goose Up\nSELECT 1;\n",
      },
    },
    {
      name: "blocks undeclared preview gate addition",
      body: HDR + "- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** Gate\n",
      commitFiles: {
        "internal/preview/preview.go":
          'package preview\ntype Gate string\nconst (\n\tGateAlpha Gate = "Alpha"\n)\n',
      },
      fail: /`api-schema-divergence`/,
    },
    {
      name: "allows declared preview gate addition",
      body:
        HDR +
        "- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** Gate\n\n" +
        "- [x] `api-schema-divergence`: Adds Alpha preview gate\n",
      commitFiles: {
        "internal/preview/preview.go":
          'package preview\ntype Gate string\nconst (\n\tGateAlpha Gate = "Alpha"\n)\n',
      },
    },
    {
      name: "warns on spurious api-schema-divergence declaration",
      body:
        HDR +
        "- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** No API\n\n" +
        "- [x] `api-schema-divergence`: Nothing changed\n",
      warn: /`api-schema-divergence` is checked/,
    },
    {
      name: "truncates gate error list to five findings",
      body: HDR + "- **Kind:** soft\n- **Upstream:** N/A\n- **Notes:** Many gates\n",
      commitFiles: {
        "internal/preview/preview.go":
          "package preview\ntype Gate string\nconst (\n" +
          '\tGateA Gate = "A"\n\tGateB Gate = "B"\n\tGateC Gate = "C"\n' +
          '\tGateD Gate = "D"\n\tGateE Gate = "E"\n\tGateF Gate = "F"\n' +
          '\tGateG Gate = "G"\n)\n',
      },
      fail: [/\(\+2 more\)/, /Added preview gate `E`/],
    },
    {
      name: "reports api_audit crash alongside metadata errors",
      body: HDR + "- **Kind:** bogus\n- **Upstream:** N/A\n- **Notes:** Bad\n",
      commitFiles: {
        "api/ateapi/v1/broken.proto": 'syntax = "proto3";\nmessage Bad { string = ; }\n',
      },
      fail: [/API\/schema audit failed:/, /Invalid `- \*\*Kind:\*\*`/],
    },
  ];

  for (const [i, c] of cases.entries()) {
    await t.test(c.name, async () => {
      git("checkout", "-q", "-B", "case", baseSha);
      if (c.ledgerEdit) {
        fs.writeFileSync(path.join(dir, "_fork/divergence.md"), c.ledgerEdit);
      } else if (c.commitFiles) {
        for (const [rel, content] of Object.entries(c.commitFiles)) {
          const full = path.join(dir, rel);
          fs.mkdirSync(path.dirname(full), { recursive: true });
          fs.writeFileSync(full, content);
        }
      } else {
        fs.writeFileSync(path.join(dir, "dummy.txt"), `${i}\n`);
      }
      git("add", "-A");
      git("commit", "-q", "-m", c.name);
      const changedFiles =
        c.files ||
        (c.commitFiles ? Object.keys(c.commitFiles) : ["cmd/ateapi/foo.go"]);
      const github = {
        paginate: async () => changedFiles.map((filename) => ({ filename })),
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
