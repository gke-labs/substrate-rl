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

"""Surface 4: Snapshot on-disk formats and compatibility attributes."""

import os
import re

from .audit import Finding, NON_PROD_PATH_RE, compare_blob_upstream, cp

SNAPSHOT_PATH_RE = re.compile(
    r"^(?:cmd/atelet/(?:snapshot[^/]*|internal/snapshottracker/.+)"
    + r"|internal/(?:snapshotcache/.+|resources/snapshot[^/]*|ateworker/checkpoint\.go|imagecache/spec\.go)"
    + r"|cmd/ateworker-[^/]+/(?:(?:snapshot[^/]*|checkpoint|restore|fscheckpoint|disks|ext4)\.go|internal/.*/restore[^/]*\.go))$"
)
SNAPSHOT_COMPAT_ERE = (
    r"(^|[^A-Za-z0-9_])(VersionedSandboxCompat|SnapshotCapabilities|SchemaVersion)([^A-Za-z0-9_]|$)"
)


def _is_candidate(path):
    return (
        not path.startswith(("vendor/", "_fork/", ".agents/", ".github/"))
        and not NON_PROD_PATH_RE.search(path)
        and not path.endswith(("_test.go", ".pb.go"))
        and not os.path.basename(path).startswith("zz_generated.")
    )


def scan(base, target, upstream_main, diff_map):
    # One git diff -G call replaces per-file Go diffs and catches added/removed compat symbols.
    compat_hits = set(cp.git(
        "diff", "-U0", "-G", SNAPSHOT_COMPAT_ERE,
        "--name-only", "--no-renames", base, target, "--", ":(top)*.go",
    ).splitlines())
    matched = [
        p for p in sorted(diff_map)
        if _is_candidate(p) and (SNAPSHOT_PATH_RE.match(p) or p in compat_hits)
    ]

    findings, worker_groups = [], {}
    for path in matched:
        status = diff_map[path]
        if status == "A" and path.startswith("cmd/ateworker-"):
            worker_groups.setdefault(path.split("/", 2)[1], []).append(path)
            continue
        up_st, up_dt = compare_blob_upstream(target, upstream_main, path)
        act = {"A": "Added", "M": "Modified", "D": "Deleted"}.get(status, status)
        findings.append(Finding(
            f"snap:{path}", "snapshot", "breaking" if status == "D" else "addition",
            f"{act} snapshot/compat path `{path}`", path,
            "Check whether snapshots written by the fork remain restorable on mainline Substrate.",
            up_st, up_dt,
        ))
    for grp, paths in sorted(worker_groups.items()):
        if upstream_main is None:
            up_st, up_dt = "not checked", "no upstream/main ref provided"
        elif all(cp.blob(target, p) == cp.blob(upstream_main, p) for p in paths):
            up_st, up_dt = "matches upstream/main", "all files match upstream/main"
        elif all(cp.blob(upstream_main, p) is None for p in paths):
            up_st, up_dt = "unclaimed on upstream/main", "files do not exist on upstream/main"
        else:
            up_st, up_dt = "differs from upstream/main", "content differs from upstream/main"
        findings.append(Finding(
            f"snap:{grp}", "snapshot", "addition",
            f"Added snapshot format files in `{grp}` ({len(paths)} files)", paths[0],
            "Files: " + ", ".join(f"`{os.path.basename(p)}`" for p in paths) + ".",
            up_st, up_dt, paths=paths,
        ))
    return findings
