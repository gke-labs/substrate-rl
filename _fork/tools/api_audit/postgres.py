# Copyright 2026 The Agent Substrate Authors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""Surface 1: Postgres migrations, bootstrap DDL, and OpenFGA authz model."""

import os
import re

from .audit import Finding, compare_blob_upstream, cp

PG_MIGRATION_SQL_RE = re.compile(
    r"^cmd/ateapi/internal/store/atepg/migrations/[^/]+\.sql$"
)
GOOSE_VERSION_RE = re.compile(r"^(\d+)_(.+)\.sql$")
PG_SETUP_SQL = "pkg/postgressetup/setup.sql"
AUTHZ_MODEL_FGA = "cmd/ateapi/internal/authz/model.fga"


def scan(base, target, upstream_main, diff_map):
    findings, up_migs = [], {}
    if upstream_main:
        for p in cp.git(
            "ls-tree", "-r", "--full-name", "--name-only", upstream_main, "--",
            ":(top)cmd/ateapi/internal/store/atepg/migrations",
        ).splitlines():
            m = GOOSE_VERSION_RE.match(os.path.basename(p))
            if m:
                up_migs[int(m.group(1))] = (p, cp.blob(upstream_main, p))

    for path, status in sorted(diff_map.items()):
        if PG_MIGRATION_SQL_RE.match(path):
            bname = os.path.basename(path)
            action = {"A": "Added", "M": "Modified", "D": "Deleted"}.get(status, status)
            m = GOOSE_VERSION_RE.match(bname)
            if not m:
                up_st, up_dt = compare_blob_upstream(target, upstream_main, path)
                ctype = "addition" if (status == "A" and up_st == "matches upstream/main") else "breaking"
                findings.append(Finding(
                    f"pg:{bname}", "postgres", ctype,
                    f"{action} non-Goose SQL migration `{bname}`", path,
                    "Migration filename does not follow Goose NNNNNN_name.sql format.", up_st, up_dt,
                ))
                continue
            ver, ver_s = int(m.group(1)), m.group(1)
            t_blob = cp.blob(target, path)
            if upstream_main is None:
                up_st, up_dt = "not checked", "no upstream/main ref provided"
            elif ver in up_migs:
                up_p, up_b = up_migs[ver]
                if status == "A" and up_p == path and up_b == t_blob:
                    up_st, up_dt = "matches upstream/main", f"identical to upstream/main `{up_p}` (cherry-pick pending release)"
                elif status != "A":
                    up_st, up_dt = "COLLISION", f"{action.lower()} migration {ver_s} shipped on upstream/main as `{up_p}`"
                else:
                    up_st, up_dt = "COLLISION", f"upstream/main uses version {ver_s} for `{up_p}` with different content"
            else:
                up_st, up_dt = "unclaimed on upstream/main", f"Goose version {ver_s} is fork-only; future upstream {ver_s} will collide"
            # Substrate forbids Goose Down migrations and AllowOutofOrder, so any fork-only
            # migration poisons schema_migrations unless it matches upstream/main verbatim.
            ctype = "addition" if up_st == "matches upstream/main" else "breaking"
            findings.append(Finding(
                f"pg:{bname}", "postgres", ctype,
                f"{action} Postgres migration `{bname}`", path,
                f"Goose version {ver_s} ({action.lower()} vs base).", up_st, up_dt,
            ))
        elif path == PG_SETUP_SQL:
            up_st, up_dt = compare_blob_upstream(target, upstream_main, path)
            findings.append(Finding(
                "pg:setup.sql", "postgres", "breaking" if status == "D" else "addition",
                "Deleted Postgres bootstrap DDL `pkg/postgressetup/setup.sql`"
                if status == "D" else "Modified Postgres bootstrap DDL `pkg/postgressetup/setup.sql`",
                path, "DDL outside versioned migrations changed vs base.", up_st, up_dt,
            ))
        elif path == AUTHZ_MODEL_FGA:
            up_st, up_dt = compare_blob_upstream(target, upstream_main, path)
            findings.append(Finding(
                "authz:model.fga", "postgres", "breaking" if status == "D" else "addition",
                "Deleted OpenFGA authorization schema `model.fga`"
                if status == "D" else "Changed OpenFGA authorization schema `model.fga`",
                path, "Persisted OpenFGA schema differs from base.", up_st, up_dt,
            ))
    return findings
