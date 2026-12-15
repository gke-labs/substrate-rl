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

"""Surface 5: Preview gates and user-facing contract APIs (dataplane, validation, flags)."""

from collections import Counter
import re

from .audit import (
    Finding,
    NON_PROD_PATH_RE,
    compare_blob_upstream,
    cp,
    go_code_equivalent,
    read_blob,
    strip_go_comments,
)

PREVIEW_GO = "internal/preview/preview.go"
CONTRACT_RE = re.compile(
    r"^(?:cmd/dataplane/(?!.*_test\.(?:go|rs)$).+\.(?:go|rs)"
    + r"|cmd/atenet/internal/router/(?!.*_test\.go$).+\.go"
    + r"|cmd/ateapi/internal/apivalidation/(?!.*_test\.go$)(?!zz_generated\.).+\.go)$"
)
FLAG_FILE_RE = re.compile(
    r"^cmd/(?!.*_test\.go$)(?!.*\.pb\.go$)(?!.*zz_generated\.).+\.go$"
)


HEADER_RE = re.compile(r'"(x-ate-[a-z0-9-]+)"', re.IGNORECASE)
_FLAG_TYPE_LIST = (
    "String", "Bool", "Int", "Int8", "Int16", "Int32", "Int64",
    "Uint", "Uint8", "Uint16", "Uint32", "Uint64", "Float32", "Float64",
    "Duration", "Count", "StringSlice", "IntSlice", "Int32Slice", "Int64Slice",
    "UintSlice", "Float32Slice", "Float64Slice", "BoolSlice", "DurationSlice",
    "StringArray", "StringToString", "StringToInt", "StringToInt64",
    "BytesHex", "BytesBase64", "IP", "IPNet", "IPMask", "IPSlice",
)
_FLAG_TYPES = "|".join(_FLAG_TYPE_LIST)
_SHORTHAND_METHODS = frozenset(f"{t}P" for t in _FLAG_TYPE_LIST)
_FLAG_CALL_RE = re.compile(
    r"(\b\w+(?:\(\))?)\.("
    + rf"(?:{_FLAG_TYPES})(?:VarP?|P?)|VarP?|TextVar|Func|BoolFunc"
    + r")\("
)
_NON_FLAG_RECEIVERS = frozenset({
    "slog", "zap", "attribute", "otel", "strings", "bytes", "strconv",
    "wrapperspb", "time", "sort", "rand", "fmt", "json", "reflect",
})
_GO_STR_LIT_RE = re.compile(r'^"([^"\\]+)"$')
GATE_CONST_RE = re.compile(r'^\s*(Gate\w+)\s+Gate\s*=\s*"([^"]+)"', re.MULTILINE)


def _split_call_args(text, open_idx):
    """Splits top-level comma-separated call arguments starting right after `(`."""
    args, start, depth, i, n = [], open_idx, 0, open_idx, len(text)
    while i < n:
        c = text[i]
        if c == "/" and i + 1 < n and text[i + 1] == "/":
            nl = text.find("\n", i)
            i = n if nl == -1 else nl + 1
            continue
        if c == "/" and i + 1 < n and text[i + 1] == "*":
            end = text.find("*/", i + 2)
            if end == -1:
                return None
            i = end + 2
            continue
        if c == "`":
            end = text.find("`", i + 1)
            if end == -1:
                return None
            i = end + 1
            continue
        if c in ('"', "'"):
            i += 1
            while i < n:
                if text[i] == "\\":
                    i += 2
                    continue
                if text[i] == c:
                    i += 1
                    break
                i += 1
            continue
        if c in "([{":
            depth += 1
        elif c in ")]}":
            if depth == 0:
                if c != ")":
                    return None
                tail = text[start:i].strip()
                if tail:
                    args.append(tail)
                return args
            depth -= 1
        elif c == "," and depth == 0:
            args.append(text[start:i].strip())
            start = i + 1
        i += 1
    return None


def _extract_flags(text):
    clean = strip_go_comments(text, normalize_ws=False)
    flags = set()
    for m in _FLAG_CALL_RE.finditer(clean):
        rcv, meth = m.group(1), m.group(2)
        if rcv in _NON_FLAG_RECEIVERS:
            continue
        args = _split_call_args(clean, m.end())
        if not args:
            continue
        if meth.endswith(("Var", "VarP")):
            if meth in ("Var", "CountVar"):
                min_args = 3
            elif meth in ("VarP", "CountVarP", "TextVar") or meth.endswith("Var"):
                min_args = 4
            else:
                min_args = 5
            if len(args) < min_args:
                continue
            nm = _GO_STR_LIT_RE.match(args[1])
        elif meth in ("Func", "BoolFunc"):
            if len(args) != 3:
                continue
            nm = _GO_STR_LIT_RE.match(args[0])
        elif meth in _SHORTHAND_METHODS:
            min_args = 3 if meth == "CountP" else 4
            if len(args) < min_args or not _GO_STR_LIT_RE.match(args[1]):
                continue
            nm = _GO_STR_LIT_RE.match(args[0])
        else:
            req_args = 2 if meth == "Count" else 3
            if len(args) != req_args:
                continue
            nm = _GO_STR_LIT_RE.match(args[0])
        if nm:
            flags.add(nm.group(1))
    return flags


def _extract_headers(text):
    return {m.lower() for m in HEADER_RE.findall(text)}


def _gates_at(commit):
    return {name: const for const, name in GATE_CONST_RE.findall(read_blob(commit, PREVIEW_GO) or "")}


def _cmd_binary(path):
    parts = path.split("/")
    return "/".join(parts[:2]) if len(parts) >= 2 and parts[0] == "cmd" else path


def scan(base, target, upstream_main, diff_map):
    findings = []
    if PREVIEW_GO in diff_map:
        b_txt = read_blob(base, PREVIEW_GO) or ""
        t_txt = read_blob(target, PREVIEW_GO) or ""
        b_names = {name: const for const, name in GATE_CONST_RE.findall(b_txt)}
        t_names = {name: const for const, name in GATE_CONST_RE.findall(t_txt)}
        u_names = _gates_at(upstream_main) if upstream_main else None
        gate_delta = False
        for name in sorted(set(b_names) | set(t_names)):
            if (name in b_names) == (name in t_names):
                continue
            gate_delta = True
            added = name in t_names
            up_st = (
                "not checked" if u_names is None
                else ("matches upstream/main" if (name in u_names) == added
                      else ("unclaimed on upstream/main" if added else "differs from upstream/main"))
            )
            const = t_names[name] if added else b_names[name]
            findings.append(Finding(
                f"gate:{name}" + ("" if added else ":removed"), "contract",
                "addition" if added else "breaking",
                f"{'Added' if added else 'Removed'} preview gate `{name}`", PREVIEW_GO,
                f"Constant `{const}` {'added in' if added else 'removed from'} `{PREVIEW_GO}`.", up_st,
            ))
        if not gate_delta:
            up_st, up_dt = compare_blob_upstream(target, upstream_main, PREVIEW_GO)
            if diff_map[PREVIEW_GO] == "M" and go_code_equivalent(b_txt, t_txt):
                findings.append(Finding(
                    "gate:preview-metadata", "contract", "trivial",
                    "Comment-only edit in `internal/preview/preview.go`", PREVIEW_GO,
                    "Only comments or formatting changed.", up_st, up_dt,
                ))
            else:
                findings.append(Finding(
                    "gate:preview-metadata", "contract", "addition",
                    "Modified preview gate metadata in `internal/preview/preview.go`", PREVIEW_GO,
                    "Check `GraduatedIn`, `ClientOptIn`, or gate defaults for rollback impact.", up_st, up_dt,
                ))

    groups, flag_bins = {}, {}
    for path in sorted(diff_map):
        if CONTRACT_RE.match(path):
            parts = path.split("/")
            grp = "/".join(parts[:5]) if path.startswith("cmd/dataplane/") and len(parts) >= 5 else "/".join(parts[:-1])
            groups.setdefault(grp, []).append(path)
        elif FLAG_FILE_RE.match(path) and not NON_PROD_PATH_RE.search(path):
            flag_bins.setdefault(_cmd_binary(path), []).append(path)

    # Diff flags per file first (Go files only), then cancel a removal only against
    # an actual addition of the same flag name in another file of the same binary.
    grp_deltas, bin_added, bin_removed = {}, {}, {}
    for grp, paths in sorted(groups.items()):
        b_txt = "\n".join(read_blob(base, p) or "" for p in paths)
        t_txt = "\n".join(read_blob(target, p) or "" for p in paths)
        b_h, t_h = _extract_headers(b_txt), _extract_headers(t_txt)
        add_c, rem_c = Counter(), Counter()
        for p in paths:
            if not p.endswith(".go"):
                continue
            pf_b = _extract_flags(read_blob(base, p) or "")
            pf_t = _extract_flags(read_blob(target, p) or "")
            add_c.update(pf_t - pf_b)
            rem_c.update(pf_b - pf_t)
        grp_deltas[grp] = (paths, sorted(t_h - b_h), sorted(b_h - t_h), add_c, rem_c)
        bkey = _cmd_binary(paths[0])
        bin_added.setdefault(bkey, Counter()).update(add_c)
        bin_removed.setdefault(bkey, Counter()).update(rem_c)

    bin_deltas = {}
    for bkey, paths in sorted(flag_bins.items()):
        add_c, rem_c, per_file = Counter(), Counter(), {}
        for p in paths:
            pf_b = _extract_flags(read_blob(base, p) or "")
            pf_t = _extract_flags(read_blob(target, p) or "")
            a, r = pf_t - pf_b, pf_b - pf_t
            if a or r:
                per_file[p] = (a, r)
                add_c.update(a)
                rem_c.update(r)
        bin_deltas[bkey] = (per_file, add_c, rem_c)
        bin_added.setdefault(bkey, Counter()).update(add_c)
        bin_removed.setdefault(bkey, Counter()).update(rem_c)

    cancel_add, cancel_rem = {}, {}
    for bkey in set(bin_added) | set(bin_removed):
        a_tot, r_tot = bin_added.get(bkey, Counter()), bin_removed.get(bkey, Counter())
        moved = Counter({fl: min(a_tot[fl], r_tot[fl]) for fl in a_tot if r_tot[fl]})
        cancel_add[bkey] = Counter(moved)
        cancel_rem[bkey] = Counter(moved)

    def _net_flags(bkey, add_c, rem_c):
        added, removed = [], []
        c_add, c_rem = cancel_add[bkey], cancel_rem[bkey]
        for fl, cnt in sorted(add_c.items()):
            used = min(cnt, c_add[fl])
            c_add[fl] -= used
            if cnt > used:
                added.append(fl)
        for fl, cnt in sorted(rem_c.items()):
            used = min(cnt, c_rem[fl])
            c_rem[fl] -= used
            if cnt > used:
                removed.append(fl)
        return added, removed

    for grp, (paths, added_hdrs, removed_hdrs, add_c, rem_c) in sorted(grp_deltas.items()):
        added_flgs, removed_flgs = _net_flags(_cmd_binary(paths[0]), add_c, rem_c)
        notes = [f"{len(paths)} file(s) changed"]
        if added_hdrs:
            notes.append("headers: " + ", ".join(f"`{h}`" for h in added_hdrs))
        if removed_hdrs:
            notes.append("removed headers: " + ", ".join(f"`{h}`" for h in removed_hdrs))
        if added_flgs:
            notes.append("flags: " + ", ".join(f"`--{f}`" for f in added_flgs))
        if removed_flgs:
            notes.append("removed flags: " + ", ".join(f"`--{f}`" for f in removed_flgs))
        if removed_flgs:
            ctype = "breaking"
        elif added_hdrs or removed_hdrs or added_flgs:
            ctype = "addition"
        else:
            ctype = "trivial"
        if upstream_main is None:
            up_st, up_dt = "not checked", "no upstream/main ref provided"
        elif all(cp.blob(target, p) == cp.blob(upstream_main, p) for p in paths):
            up_st, up_dt = "matches upstream/main", "all changed files match upstream/main"
        else:
            up_st, up_dt = "differs from upstream/main", "inspect behavioral contract vs upstream/main"
        findings.append(Finding(
            f"contract:{grp}", "contract", ctype,
            f"Contract/behavior changes under `{grp}`", paths[0], "; ".join(notes) + ".", up_st, up_dt, paths=paths,
        ))

    for bkey, (per_file, add_c, rem_c) in sorted(bin_deltas.items()):
        added_flgs, removed_flgs = _net_flags(bkey, add_c, rem_c)
        if not added_flgs and not removed_flgs:
            continue
        add_s, rem_s = set(added_flgs), set(removed_flgs)
        paths = [p for p, (a, r) in sorted(per_file.items()) if (a & add_s) or (r & rem_s)] or sorted(per_file)
        if upstream_main is None:
            up_st, up_dt = "not checked", "no upstream/main ref provided"
        elif all(cp.blob(target, p) == cp.blob(upstream_main, p) for p in paths):
            up_st, up_dt = "matches upstream/main", "identical on upstream/main (waiting for release)"
        elif all(cp.blob(upstream_main, p) is None for p in paths):
            up_st, up_dt = "unclaimed on upstream/main", "file does not exist on upstream/main"
        else:
            up_st, up_dt = "differs from upstream/main", "content differs from upstream/main"
        parts = []
        if added_flgs:
            parts.append("Flags: " + ", ".join(f"`--{f}`" for f in added_flgs))
        if removed_flgs:
            parts.append("Removed flags: " + ", ".join(f"`--{f}`" for f in removed_flgs))
        findings.append(Finding(
            f"contract:{bkey}:flags", "contract", "breaking" if removed_flgs else "addition",
            f"CLI flags changed in `{bkey}`", paths[0], "; ".join(parts) + ".", up_st, up_dt, paths=paths,
        ))
    return findings
