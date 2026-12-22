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

"""Surface 3: Kubernetes CRDs and admission CEL validation manifests."""

import os
import re

from .audit import Finding, added_lines, compare_blob_upstream, go_code_equivalent, read_blob, truncate

CRD_RE = re.compile(
    r"^(?:api/infra/k8s/ate/v1/(?!.*_test\.go$)(?!zz_generated\.deepcopy\.go$).+\.go"
    + r"|manifests/ate-install/generated/ate\.dev_.+\.yaml"
    + r"|manifests/ate-install/.*validation.*\.ya?ml)$"
)
_YAML_DESC_RE = re.compile(r"^([ \t]*(?:-[ \t]+)?)description:[ \t]+\S")


def _strip_crd_yaml_descriptions(text):
    """Strips OpenAPI description scalar values and comments from generated CRD YAML."""
    out, skip_indent = [], None
    for line in text.splitlines():
        stripped = line.strip()
        if skip_indent is not None:
            if not stripped:
                continue
            indent = len(line) - len(line.lstrip(" \t"))
            if indent > skip_indent:
                continue
            skip_indent = None
        if not stripped or stripped.startswith("#"):
            continue
        m = _YAML_DESC_RE.match(line)
        if m:
            skip_indent = len(m.group(1))
            continue
        out.append(line.rstrip())
    return "\n".join(out)


def scan(base, target, upstream_main, diff_map):
    findings = []
    for path in sorted(p for p in diff_map if CRD_RE.match(p)):
        status = diff_map[path]
        up_st, up_dt = compare_blob_upstream(target, upstream_main, path)
        is_cel = "validation" in os.path.basename(path) and path.endswith((".yaml", ".yml"))
        is_yaml = path.endswith((".yaml", ".yml"))
        if not is_yaml and status == "M" and go_code_equivalent(
            read_blob(base, path) or "", read_blob(target, path) or "", keep_directives=True
        ):
            findings.append(Finding(
                f"crd:{path}", "crd", "trivial",
                f"Comment-only edit in CRD Go type `{path}`", path,
                "Only non-directive comments or formatting changed.", up_st, up_dt,
            ))
            continue
        if is_yaml and not is_cel and status == "M" and (
            _strip_crd_yaml_descriptions(read_blob(base, path) or "")
            == _strip_crd_yaml_descriptions(read_blob(target, path) or "")
        ):
            findings.append(Finding(
                f"crd:{path}", "crd", "trivial",
                f"Description-only edit in CRD manifest `{path}`", path,
                "Only OpenAPI `description` text or comments changed.", up_st, up_dt,
            ))
            continue
        added = "" if status == "D" else "\n".join(added_lines(base, target, path))
        hints = []
        if not is_yaml:
            tags = sorted(set(re.findall(r'json:"([^",]+)', added)))
            if tags:
                hints.append("JSON fields: " + ", ".join(f"`{t}`" for t in tags[:8]))
        elif is_cel:
            msgs = re.findall(r'^\s*message:\s*"([^"]+)"', added, re.MULTILINE)
            if msgs:
                hints.append("CEL message updated: " + truncate(msgs[0], 120))
        label = "Admission CEL" if is_cel else ("CRD manifest" if is_yaml else "CRD Go type")
        findings.append(Finding(
            f"crd:{path}", "crd", "breaking" if status == "D" else "addition",
            f"Deleted {label} `{path}`" if status == "D" else f"{label} `{path}`", path,
            "; ".join(hints) if hints else (f"{label} deleted." if status == "D" else f"{label} differs from base."),
            up_st, up_dt,
        ))
    return findings
