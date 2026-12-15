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
import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

const cjsRequire = createRequire(import.meta.url);

export const ROOT = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "../../..",
);
export const HDR = "## Fork Ledger Metadata (Required)\n";

export function loadWorkflow(relPath) {
  const text = fs.readFileSync(path.join(ROOT, relPath), "utf8");
  const scriptMatch = text.match(/script:\s*\|\n([\s\S]*)$/);
  assert.ok(scriptMatch, `script block missing in ${relPath}`);
  const lines = scriptMatch[1].split("\n");
  const indent = Math.min(
    ...lines.filter((l) => l.trim()).map((l) => l.match(/^ */)[0].length),
  );
  const envMatch = text.match(
    /^([ \t]*)METADATA_EXEMPT_BOTS:[ \t]*(?:'(\[[^\n]*\])'|[|>][-+]?\s*\n((?:\1[ \t]+[^\n]*\n?)+))/m,
  );
  return {
    script: lines.map((l) => l.slice(indent)).join("\n"),
    exemptBots: envMatch ? (envMatch[2] ?? envMatch[3]) : null,
  };
}

export async function runScript(script, { github, context, cwd, env }) {
  const log = { failed: [], warnings: [], infos: [] };
  const summary = {
    addHeading: () => summary,
    addTable: () => summary,
    addRaw: () => summary,
    write: async () => summary,
  };
  const core = {
    setFailed: (m) => log.failed.push(m),
    warning: (m) => log.warnings.push(m),
    info: (m) => log.infos.push(m),
    summary,
  };
  const prevCwd = process.cwd();
  const prevEnv = {};
  for (const [k, v] of Object.entries(env || {})) {
    prevEnv[k] = process.env[k];
    process.env[k] = v;
  }
  if (cwd) process.chdir(cwd);
  try {
    const fn = new Function(
      "require",
      "github",
      "context",
      "core",
      `return (async () => {\n${script}\n})();`,
    );
    await fn(cjsRequire, github, context, core);
  } finally {
    if (cwd) process.chdir(prevCwd);
    for (const [k, v] of Object.entries(prevEnv)) {
      if (v === undefined) delete process.env[k];
      else process.env[k] = v;
    }
  }
  return log;
}

export function assertLog(log, { fail, warn } = {}) {
  if (fail) {
    assert.equal(log.failed.length, 1);
    for (const pat of [].concat(fail)) assert.match(log.failed[0], pat);
  } else {
    assert.deepEqual(log.failed, []);
  }
  if (warn) {
    assert.equal(log.warnings.length, 1);
    assert.match(log.warnings[0], warn);
  } else {
    assert.deepEqual(log.warnings, []);
  }
}
