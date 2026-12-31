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
import { execFileSync } from "node:child_process";
import path from "node:path";
import test from "node:test";
import { ROOT } from "./util.js";

const SCRIPT = path.join(ROOT, ".github/scripts/fork/e2e-scope.sh");

function runScope(env) {
  const out = execFileSync("bash", [SCRIPT], {
    cwd: ROOT,
    env: { PATH: process.env.PATH, ...env },
    encoding: "utf8",
  });
  return Object.fromEntries(
    out
      .trim()
      .split("\n")
      .map((line) => {
        const idx = line.indexOf("=");
        return [line.slice(0, idx), line.slice(idx + 1)];
      }),
  );
}

test("e2e-scope.sh", async (t) => {
  const cases = [
    {
      name: "skips e2e for formal-only PR",
      env: {
        EVENT: "pull_request",
        BASE_REF: "dev",
        CHANGED_FILES: "_fork/formal/lean/AxiomAudit.lean\n_fork/formal/README.md",
      },
      want: { run: "false", previews: '["off"]' },
    },
    {
      name: "enables preview lane for preview-gated production path",
      env: {
        EVENT: "pull_request",
        BASE_REF: "dev",
        CHANGED_FILES: "cmd/atelet/oci.go",
      },
      want: {
        run: "true",
        dataplanes: '["envoy"]',
        previews: '["off", "on"]',
        ip_families: '["ipv4"]',
      },
    },
    {
      name: "enables preview lane for extern plugin production path",
      env: {
        EVENT: "pull_request",
        BASE_REF: "dev",
        CHANGED_FILES: "_fork/extern/image-provider-plugin/plugin/driver.go",
      },
      want: { run: "true", previews: '["off", "on"]' },
    },
    {
      name: "keeps preview off for test-only changes in preview paths",
      env: {
        EVENT: "pull_request",
        BASE_REF: "dev",
        CHANGED_FILES:
          "cmd/atelet/rl_imageprovider_property_test.go\n_fork/extern/image-provider-plugin/plugin/foo_test.go\n_fork/extern/image-provider-plugin/go.mod",
      },
      want: { run: "true", previews: '["off"]' },
    },
    {
      name: "runs default lane for e2e-scope script change",
      env: {
        EVENT: "pull_request",
        BASE_REF: "dev",
        CHANGED_FILES: ".github/scripts/fork/e2e-scope.sh",
      },
      want: { run: "true", previews: '["off"]' },
    },
    {
      name: "runs full matrix on sync/preview push",
      env: {
        EVENT: "push",
        REF_NAME: "sync/preview-2026-12-30",
      },
      want: {
        run: "true",
        dataplanes: '["envoy", "agentgateway"]',
        previews: '["off", "on"]',
        ip_families: '["ipv4", "ipv6"]',
      },
    },
  ];

  for (const c of cases) {
    await t.test(c.name, () => {
      const got = runScope(c.env);
      for (const [k, v] of Object.entries(c.want)) {
        assert.equal(got[k], v, `${k} mismatch`);
      }
    });
  }
});
