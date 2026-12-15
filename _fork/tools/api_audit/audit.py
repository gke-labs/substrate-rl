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

"""Shared Finding model, git/ledger helpers, and Markdown/checkpoint-table rendering."""

from dataclasses import dataclass, field
import hashlib
import json
import os
import re
import subprocess
import sys

_TOOLS_DIR = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
if _TOOLS_DIR not in sys.path:
    sys.path.insert(0, _TOOLS_DIR)
import checkpoint as cp  # noqa: E402


LEDGER = "_fork/divergence.md"
UPSTREAM_COMMIT_URL = "https://github.com/agent-substrate/substrate/commit/"
NON_PROD_PATH_RE = re.compile(r"(?:^|/)(?:benchmarking|benchmarks|functionaltest)/")
DIGEST_COMMENT_RE = re.compile(r"<!--\s*api-audit-digests:\s*(\{[^\n]*\})\s*-->")

SURFACE_TITLES = [
    ("postgres", "Postgres Schema, Migrations, and Authz Model"),
    ("proto", "Protobuf Wire and JSON Schemas"),
    ("crd", "Kubernetes CRDs and Admission Validation"),
    ("snapshot", "Snapshot Formats and Compatibility Attributes"),
    ("contract", "Preview Gates and User-Facing Contract APIs"),
]
SURFACE_RANK = {k: i for i, (k, _) in enumerate(SURFACE_TITLES)}
CHANGE_TYPES = ("none", "trivial", "addition", "breaking")
CHANGE_TYPE_RANK = {k: i for i, k in enumerate(CHANGE_TYPES)}
CHANGE_TYPES_SECTION = [
    "## Change Types",
    "",
    "A PR or branch takes the highest change type across its findings (`breaking` > `addition` > `trivial` > `none`).",
    "",
    "- **`[breaking]`**: Active collision with upstream `main` (same Goose version, protobuf tag/enum/RPC, or reserved tag with different content), any fork-only Postgres migration under `migrations/` (Substrate forbids Goose Down migrations and out-of-order replay, so any non-upstream migration locks `schema_migrations`), or a destructive schema/wire change (changing or removing an existing protobuf field/enum/RPC, removing a preview gate or CLI flag, or deleting a CRD/snapshot format file).",
    "- **`[addition]`**: Additive state, schema, or API divergence (unmodified upstream Postgres migration cherry-pick matching upstream `main`, `setup.sql` edit, OpenFGA `model.fga` edit, new protobuf field/enum/RPC or persisted/external-plugin proto file, CRD/CEL edit, snapshot format edit, new preview gate, CLI flag, or dataplane/router/validation edit adding or changing headers or flags).",
    "- **`[trivial]`**: Low-noise edits with no schema or contract lock-in (proto comment/validation-only edits, vendored `third_party/` protos, new internal-only ephemeral proto files, or internal dataplane/router/validation edits that change no headers or flags). Silent in PR CI; auto-marked `Trivial.` in checkpoint reports.",
    "- **Upstream Status**: `COLLISION` (active conflict), `unclaimed on upstream/main` or `differs from upstream/main` (fork-only), `matches upstream/main` (merged upstream, waiting for a tagged release), or `not checked`.",
]


@dataclass
class Finding:
    id: str
    surface: str
    change_type: str  # breaking, addition, trivial
    title: str
    path: str
    detail: str
    upstream_status: str
    upstream_detail: str = ""
    paths: list = field(default_factory=list)
    commits: list = field(default_factory=list)
    commit_subjects: dict = field(default_factory=dict)
    prs: list = field(default_factory=list)
    upstream_prs: list = field(default_factory=list)
    maintainers: list = field(default_factory=list)
    digest: str = ""

    def __post_init__(self):
        if not self.paths:
            self.paths = [self.path]
        if self.upstream_status == "COLLISION":
            self.change_type = "breaking"


def overall_change_type(findings):
    return max((f.change_type for f in findings), key=lambda c: CHANGE_TYPE_RANK.get(c, 0), default="none")


# ---------------------------------------------------------------------------
# Git & ledger helpers (built on _fork/tools/checkpoint.py)
# ---------------------------------------------------------------------------


def added_lines(base, target, *paths):
    diff = cp.git("diff", "-U0", base, target, "--", *(f":(top){p}" for p in paths))
    return [l[1:] for l in diff.splitlines() if l.startswith("+") and not l.startswith("+++")]


def read_blob(commit, path):
    res = subprocess.run(["git", "show", f"{commit}:{path}"], capture_output=True, text=True, errors="replace")
    return res.stdout if res.returncode == 0 else None


def strip_go_comments(src, keep_directives=False, normalize_ws=True):
    """Strips Go comments while preserving string/raw-string/rune literals verbatim."""
    out, raws, i, n = [], [], 0, len(src)
    while i < n:
        c = src[i]
        if c == "/" and i + 1 < n and src[i + 1] == "/":
            end = src.find("\n", i)
            if end == -1:
                end = n
            comment = src[i:end]
            if keep_directives and re.match(r"^//(?:[ \t]*\+[A-Za-z]|go:)", comment):
                out.append(comment.rstrip())
            i = end
        elif c == "/" and i + 1 < n and src[i + 1] == "*":
            end = src.find("*/", i + 2)
            if end == -1:
                break
            out.append("\n" if "\n" in src[i:end] else " ")
            i = end + 2
        elif c == "`":
            end = src.find("`", i + 1)
            if end == -1:
                raw = src[i:]
                i = n
            else:
                raw = src[i : end + 1]
                i = end + 1
            if normalize_ws:
                out.append(f"\x00RAW{len(raws)}\x00")
                raws.append(raw)
            else:
                out.append(raw)
        elif c in ('"', "'"):
            j = i + 1
            while j < n:
                if src[j] == "\\":
                    j += 2
                    continue
                if src[j] == c:
                    j += 1
                    break
                j += 1
            out.append(src[i:j])
            i = j
        else:
            out.append(c)
            i += 1
    joined = "".join(out)
    if not normalize_ws:
        return joined
    norm = "\n".join(line.strip() for line in joined.splitlines() if line.strip())
    if raws:
        norm = re.sub(r"\x00RAW(\d+)\x00", lambda m: raws[int(m.group(1))], norm)
    return norm


def go_code_equivalent(base_txt, target_txt, keep_directives=False):
    """Reports whether two Go sources differ only in non-directive comments or whitespace."""
    return strip_go_comments(base_txt, keep_directives) == strip_go_comments(target_txt, keep_directives)


def _is_item_scoped(f):
    if f.id.startswith("gate:") and f.id != "gate:preview-metadata":
        return True
    if f.id.endswith(":flags"):
        return True
    if f.surface == "proto" and not f.id.endswith((":new-file", ":third-party", ":annotations")):
        return True
    return False


def map_path_diffs(base, target, findings):
    """Maps file/dir-scoped finding paths to normalized +/- diff lines (stable across rebases)."""
    paths = sorted({p for f in findings if not _is_item_scoped(f) for p in f.paths})
    if not paths:
        return {}
    raw = cp.git("diff", "-U0", "--no-renames", "--no-ext-diff", base, target, "--", *(f":(top){p}" for p in paths))
    by_path, cur = {}, None
    for line in raw.splitlines():
        if line.startswith("diff --git "):
            m = re.match(r'^diff --git "?a/(.+?)"? "?b/(.+?)"?$', line)
            cur = m.group(2) if m else None
            if cur is not None:
                by_path.setdefault(cur, [])
        elif cur is not None and line.startswith(("+", "-")) and not line.startswith(("+++", "---")):
            by_path[cur].append(line)
    return {p: "\n".join(lines) for p, lines in by_path.items()}


def compute_finding_digest(f, path_diffs):
    """Stable content digest used to gate checkpoint verdict carry-forward."""
    payload = [f.change_type, f.title, f.detail, sorted(f.paths)]
    if not _is_item_scoped(f):
        payload.append([(p, path_diffs.get(p, "")) for p in sorted(f.paths)])
    return hashlib.sha256(json.dumps(payload, separators=(",", ":")).encode("utf-8")).hexdigest()[:12]


def truncate(text, limit=120):
    if len(text) <= limit:
        return text
    cut = text[: limit - 3].rsplit(" ", 1)[0]
    if len(cut) < limit // 2:
        cut = text[: limit - 3]
    if cut.count("`") % 2:
        cut = cut[: limit - 4].rstrip()
        if cut.count("`") % 2:
            cut = cut[:-1].rstrip() if cut.endswith("`") else cut + "`"
    return cut + "..."


def compare_blob_upstream(target, upstream_main, path):
    if upstream_main is None:
        return "not checked", "no upstream/main ref provided"
    t_blob, u_blob = cp.blob(target, path), cp.blob(upstream_main, path)
    if t_blob == u_blob:
        return "matches upstream/main", "identical on upstream/main (waiting for release)"
    if u_blob is None:
        return "unclaimed on upstream/main", "file does not exist on upstream/main"
    return "differs from upstream/main", "content differs from upstream/main"


def detect_upstream_main():
    candidates = ["upstream/main", "origin/upstream-main", "upstream-main"]
    if "agent-substrate/substrate" in cp.git("remote", "get-url", "origin", check=False):
        candidates.insert(0, "origin/main")
    return next((r for r in candidates if cp.git_ok("rev-parse", "--verify", f"{r}^{{commit}}")), None)


def parse_ledger_rows(text):
    """Builds (by_short_sha, by_pr) lookup maps using checkpoint.ledger_tables."""
    tables = cp.ledger_tables(text.replace("\r\n", "\n"))
    by_sha, by_pr = {}, {}
    for sec, col in (("Divergences", "Commit(s)"), ("Checkpoint Queue", "PR")):
        if sec not in tables:
            continue
        headers, rows = tables[sec]
        for cells, _ in rows:
            if len(cells) != len(headers):
                continue
            row = dict(zip(headers, cells))
            if col == "Commit(s)":
                for h in cp.cell_hashes(row.get(col, "")) or []:
                    by_sha[h[: cp.SHORT_LEN]] = row
            else:
                for pr in re.findall(r"#(\d+)", row.get(col, "")):
                    by_pr[pr] = row
    return by_sha, by_pr


def map_path_commits(base, target):
    """Maps every touched path in base..target to [(sha, subject)] without rename folding."""
    out = cp.git(
        "log", "--reverse", "--no-merges", "--no-renames",
        "--name-only", "--format=COMMIT:%H\t%s", f"{base}..{target}",
    )
    by_path, cur = {}, None
    for line in out.splitlines():
        if line.startswith("COMMIT:"):
            sha, _, subj = line[7:].partition("\t")
            cur = (sha, subj)
        elif line.strip() and cur:
            by_path.setdefault(line.strip(), []).append(cur)
    return by_path


def enrich_finding(finding, path_commits, by_sha, by_pr):
    """Aggregates commits, fork PRs, upstream PRs, and maintainers across all finding paths."""
    seen_c, seen_u, seen_m, up_nums, fork_pr_candidates = set(), set(), set(), set(), []
    for p in finding.paths:
        for sha, subj in path_commits.get(p, []):
            if sha not in seen_c:
                seen_c.add(sha)
                finding.commits.append(sha)
                if subj:
                    finding.commit_subjects[sha] = subj
            prs = cp.PR_IN_TITLE.findall(subj)
            last_pr = prs[-1] if prs else None
            if last_pr:
                fork_pr_candidates.append(last_pr)
            row = by_sha.get(sha[: cp.SHORT_LEN]) or (by_pr.get(last_pr) if last_pr else None)
            if not row:
                continue
            for m in cp.UPSTREAM_LINK.finditer(row.get("Upstream", "")):
                up_nums.add(m.group(2))
                if m.group(0) not in seen_u:
                    seen_u.add(m.group(0))
                    finding.upstream_prs.append(m.group(0))
            for h in re.findall(r"@[\w-]+", row.get("Maintainer", "")):
                if h not in seen_m:
                    seen_m.add(h)
                    finding.maintainers.append(h)
    seen_pr = set()
    for pr in fork_pr_candidates:
        if pr not in up_nums and pr not in seen_pr:
            seen_pr.add(pr)
            finding.prs.append(f"#{pr}")


# ---------------------------------------------------------------------------
# Markdown and checkpoint-table rendering
# ---------------------------------------------------------------------------


def _format_commit(sha, subj):
    link = cp.commit_link(sha)
    return f"{link}: {truncate(subj, 72)}" if subj else link


def _origin_line(f):
    commit_strs = [_format_commit(c, f.commit_subjects.get(c, "")) for c in f.commits[:2]]
    commits_joined = "; ".join(commit_strs)
    extra_prs = [pr for pr in f.prs[:3] if f"({pr})" not in commits_joined]
    parts = [
        commits_joined,
        ", ".join(extra_prs),
        ", ".join(f.upstream_prs[:3]),
        ", ".join(f.maintainers[:2]),
    ]
    return " · ".join(p for p in parts if p) or "N/A"


def _table_origin(f, commit_url=cp.COMMIT_URL):
    links = [cp.commit_link(c, commit_url) for c in f.commits[:2]]
    parts = [
        ", ".join(links),
        ", ".join(f.prs[:3]),
        ", ".join(f.upstream_prs[:3]),
        ", ".join(f.maintainers[:2]),
    ]
    return " · ".join(p for p in parts if p) or "N/A"


def _upstream_line(data):
    if data["upstream_sha"]:
        return f"`{data['upstream_ref']}` ({cp.commit_link(data['upstream_sha'], UPSTREAM_COMMIT_URL)})"
    return "not checked"


def render_inventory_markdown(data):
    by_surf = {k: [] for k, _ in SURFACE_TITLES}
    for f in data["findings"]:
        by_surf.setdefault(f.surface, []).append(f)
    lines = []
    collisions = [f for f in data["findings"] if f.upstream_status == "COLLISION"]
    if collisions:
        lines.extend([
            "> [!CAUTION]",
            f"> **{len(collisions)} active collision(s) with upstream `main`** detected. Resolve before checkpointing or releasing:",
            *[f"> - `{c.id}`: {c.title} ({c.upstream_detail})" for c in collisions],
            "",
        ])
    for key, heading in SURFACE_TITLES:
        lines.extend([f"### {heading}", ""])
        items = by_surf.get(key, [])
        if not items:
            lines.extend(["None.", ""])
            continue
        for f in items:
            up_st = "**COLLISION**" if f.upstream_status == "COLLISION" else f.upstream_status
            notes = (
                f"{f.detail} ({f.upstream_detail})"
                if f.upstream_detail and f.upstream_status in ("COLLISION", "matches upstream/main")
                else f.detail
            )
            lines.extend([
                f"- **[{f.change_type}]** {f.title}",
                f"  - **Upstream Status:** {up_st}",
                f"  - **Origin:** {_origin_line(f)}",
                f"  - **Notes:** {notes}",
            ])
        lines.append("")
    return "\n".join(lines).rstrip()


def render_scan_markdown(data):
    brk = sum(1 for f in data["findings"] if f.change_type == "breaking")
    add = sum(1 for f in data["findings"] if f.change_type == "addition")
    trv = sum(1 for f in data["findings"] if f.change_type == "trivial")
    header = [
        f"# API and Schema Audit: `{data['branch']}`", "",
        f"- **Change type:** `{data['change_type']}`",
        f"- **Target:** `{data['target_ref']}` ({cp.commit_link(data['target_sha'])})",
        f"- **Base:** {data['base_name']} ({cp.commit_link(data['base_sha'])})",
        f"- **Upstream comparison:** {_upstream_line(data)}",
        f"- **Findings:** {len(data['findings'])} total ({brk} breaking, {add} addition, {trv} trivial)",
        "",
        *CHANGE_TYPES_SECTION,
        "",
    ]
    return "\n".join(header) + "\n" + render_inventory_markdown(data) + "\n"


def parse_checkpoint_api_changes(report_text):
    """Extracts prior (verdicts_by_target, manual_rows, notes_by_mark) from a checkpoint report."""
    if not report_text:
        return {}, [], {}
    norm = report_text.replace("\r\n", "\n")
    api_sec = cp.section_body(norm, "API Changes")
    digests = {}
    m_dig = DIGEST_COMMENT_RE.search(api_sec if api_sec is not None else norm)
    if m_dig:
        try:
            parsed_d = json.loads(m_dig.group(1))
            if isinstance(parsed_d, dict):
                digests = {str(k): str(v) for k, v in parsed_d.items()}
        except ValueError:
            pass
    tables = cp.ledger_tables(norm)
    if "API Changes" not in tables:
        return {}, [], {}
    _, rows = tables["API Changes"]
    verdicts, manual = {}, []
    for cells, _ in rows:
        if len(cells) != 5:
            continue
        ctype, summary, target_cell, origin, verdict = [c.strip() for c in cells]
        target = target_cell.strip("`")
        if target not in verdicts:
            verdicts[target] = (ctype, verdict, digests.get(target))
        if target.startswith("manual:"):
            manual.append((ctype, summary, target, origin, verdict))
    notes = dict(re.findall(r"(?m)^- \[(\d+)\]: (.*)$", cp.section_body(norm, "Additional Notes") or ""))
    return verdicts, manual, notes


def render_digest_comment(findings):
    """Formats the hidden HTML digest comment stored above the ## API Changes table."""
    digests = {f.id: f.digest for f in sorted(findings, key=lambda x: x.id) if f.digest}
    if not digests:
        return ""
    return f"<!-- api-audit-digests: {json.dumps(digests, sort_keys=True, separators=(',', ':'))} -->"


def _remap_footnotes(text, prev_notes, mark_map, carried_notes):
    """Remaps [n] marks outside code spans into carried_notes; strips them if any def is missing."""
    refs = cp.FOOTNOTE.findall(re.sub(r"`[^`]*`", "", text))
    if not refs:
        return text, True
    parts = re.split(r"(`[^`]*`)", text)
    if not all(r in prev_notes for r in refs):
        cleaned = "".join(p if p.startswith("`") else cp.FOOTNOTE.sub("", p) for p in parts)
        return re.sub(r" {2,}", " ", cleaned).strip(), False

    def repl(m):
        old = m.group(1)
        if old not in mark_map:
            new = str(len(carried_notes) + 1)
            mark_map[old] = new
            carried_notes.append(f"- [{new}]: {prev_notes[old]}")
        return f"[{mark_map[old]}]"

    return "".join(p if p.startswith("`") else cp.FOOTNOTE.sub(repl, p) for p in parts), True


def _table_cell(text):
    return text.replace("|", "/")


def render_checkpoint_api_rows(
    data, prev_verdicts=None, prev_manual=None, prev_notes=None, commit_url=cp.COMMIT_URL
):
    """Renders (rows, carried_notes) for ## API Changes sorted breaking -> addition -> trivial.

    Carries forward Final verdict (and any [n] footnotes) for unchanged `addition`
    targets from the prior checkpoint report while leaving `**FILL IN**` on new
    items, any `breaking` item, or any target whose change type changed.
    """
    prev_verdicts = prev_verdicts or {}
    prev_manual = prev_manual or []
    prev_notes = prev_notes or {}
    seen = {f.id for f in data["findings"]}
    entries = [
        ((-CHANGE_TYPE_RANK.get(f.change_type, 0), 0, SURFACE_RANK.get(f.surface, 99), f.id), "scanned", f)
        for f in data["findings"]
    ]
    for row in prev_manual:
        ctype, _, target, _, _ = row
        if target not in seen:
            entries.append(((-CHANGE_TYPE_RANK.get(ctype, 0), 1, 99, target), "manual", row))
    entries.sort(key=lambda item: item[0])

    rows, mark_map, carried_notes = [], {}, []
    for _, kind, item in entries:
        if kind == "scanned":
            f = item
            summary = f"COLLISION: {f.title}" if f.upstream_status == "COLLISION" else f.title
            summary = truncate(summary, 115)
            origin = _table_origin(f, commit_url)
            if f.change_type == "trivial":
                verdict = "Trivial."
            elif f.change_type != "breaking" and f.upstream_status == "matches upstream/main":
                verdict = "Matches upstream/main."
            else:
                prev = prev_verdicts.get(f.id)
                prev_ctype = prev[0] if prev else None
                prev_verdict = prev[1] if prev else None
                prev_digest = prev[2] if prev and len(prev) >= 3 else None
                if (
                    f.change_type == "addition"
                    and prev_ctype == "addition"
                    and prev_verdict
                    and cp.FILL_IN not in prev_verdict
                    and f.digest
                    and prev_digest == f.digest
                ):
                    remapped, ok = _remap_footnotes(prev_verdict, prev_notes, mark_map, carried_notes)
                    verdict = remapped if ok else cp.FILL_IN
                else:
                    verdict = cp.FILL_IN
            ctype, target = f.change_type, f.id
        else:
            ctype, summary, target, origin, prev_v = item
            summary, _ = _remap_footnotes(summary, prev_notes, mark_map, carried_notes)
            origin, _ = _remap_footnotes(origin, prev_notes, mark_map, carried_notes)
            if ctype in ("addition", "trivial") and prev_v and cp.FILL_IN not in prev_v:
                remapped, ok = _remap_footnotes(prev_v, prev_notes, mark_map, carried_notes)
                verdict = remapped if ok else ("Trivial." if ctype == "trivial" else cp.FILL_IN)
            else:
                verdict = "Trivial." if ctype == "trivial" else cp.FILL_IN
        rows.append(
            f"| {_table_cell(ctype)} | {_table_cell(summary)} "
            + f"| `{_table_cell(target)}` | {_table_cell(origin)} | {_table_cell(verdict)} |"
        )
    return rows, carried_notes


def render_checkpoint_table(
    data, prev_verdicts=None, prev_manual=None, prev_notes=None, commit_url=cp.COMMIT_URL
):
    header = [
        "| Type | Summary | Target | Origin | Final verdict |",
        "| :--- | :--- | :--- | :--- | :--- |",
    ]
    rows, carried_notes = render_checkpoint_api_rows(
        data, prev_verdicts, prev_manual, prev_notes, commit_url
    )
    digest_line = render_digest_comment(data["findings"])
    prefix = [digest_line] if digest_line else []
    out = "\n".join(prefix + header + rows) + "\n"
    if carried_notes:
        out += "\n" + "\n".join(carried_notes) + "\n"
    return out
