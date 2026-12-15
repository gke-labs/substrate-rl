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

"""Surface 2: Protobuf wire/JSON parser (via proto-schema-parser) and upstream tag collision scanner."""

import glob
import os
import re
import sys

from .audit import Finding, _TOOLS_DIR, compare_blob_upstream, cp, read_blob

PERSISTED_PROTO_RE = re.compile(
    r"^(?:api/(?:ateapi|credprovider|objectstore)/|internal/proto/ateletpb/|pkg/proto/).+\.proto$"
)
EXTERN_API_PROTO_RE = re.compile(r"^_fork/extern/[^/]+/api/.+\.proto$")

_PSP = None


def _proto_parser():
    global _PSP
    if _PSP is not None:
        return _PSP
    try:
        from antlr4.error.ErrorListener import ErrorListener
        from proto_schema_parser import ast as past
        from proto_schema_parser.parser import Parser
    except ImportError:
        for sp in sorted(glob.glob(os.path.join(_TOOLS_DIR, "venv", "lib", "python*", "site-packages"))):
            if sp not in sys.path:
                sys.path.insert(0, sp)
        try:
            from antlr4.error.ErrorListener import ErrorListener
            from proto_schema_parser import ast as past
            from proto_schema_parser.parser import Parser
        except ImportError as exc:
            sys.exit(
                f"proto-schema-parser is required ({exc}); "
                + "run via _fork/tools/run-python.sh to provision _fork/tools/venv"
            )
    _PSP = (Parser, past, ErrorListener)
    return _PSP


def _strict_parse(text, source=""):
    Parser, past, ErrorListener = _proto_parser()

    class _FailFastListener(ErrorListener):
        def syntaxError(self, recognizer, offendingSymbol, line, column, msg, e):
            loc = f"{source}:{line}:{column}" if source else f"line {line}:{column}"
            raise ValueError(f"failed to parse proto {loc}: {msg}")

    def attach(obj):
        obj.removeErrorListeners()
        obj.addErrorListener(_FailFastListener())

    try:
        return Parser(setup_lexer=attach, setup_parser=attach).parse(text), past
    except ValueError:
        raise
    except Exception as exc:
        ctx = f" {source}" if source else ""
        raise ValueError(f"failed to parse proto{ctx}: {exc}") from exc


def _default_json_name(name):
    out, cap = [], False
    for ch in name:
        if ch == "_":
            cap = True
        elif cap:
            out.append(ch.upper())
            cap = False
        else:
            out.append(ch)
    return "".join(out)


def _effective_json_name(field_val):
    return field_val[4] or _default_json_name(field_val[0])


def _json_name(node):
    for opt in getattr(node, "options", None) or ():
        if getattr(opt, "name", None) == "json_name" and isinstance(opt.value, str):
            return opt.value
    return ""


def _add_reserved(res, el, scope, max_tag):
    for r in el.ranges:
        lo_s, sep, hi_s = str(r).partition(" to ")
        lo = int(lo_s.strip())
        hi = lo if not sep else (max_tag if hi_s.strip() == "max" else int(hi_s.strip()))
        res["reserved"].setdefault(scope, []).append((lo, hi))
    if el.names:
        res["reserved_names"].setdefault(scope, set()).update(el.names)


def parse_proto(text, source=""):
    """Extracts meta, messages, fields, enums, RPCs, and reserved ranges/names from a .proto file."""
    res = {
        "meta": {}, "messages": set(), "fields": {}, "enums": {},
        "rpcs": {}, "reserved": {}, "reserved_names": {},
    }
    if not text.strip():
        return res
    parsed, past = _strict_parse(text, source)
    if parsed.syntax is not None:
        res["meta"]["syntax"] = parsed.syntax
    if parsed.edition is not None:
        res["meta"]["edition"] = parsed.edition

    def walk(elems, stack):
        sc = ".".join(stack)
        for el in elems:
            if not stack and isinstance(el, past.Package):
                res["meta"]["package"] = el.name
            elif not stack and isinstance(el, past.Option) and el.name == "go_package" and isinstance(el.value, str):
                res["meta"]["go_package"] = el.value
            elif isinstance(el, past.Message):
                nxt = stack + [el.name]
                res["messages"].add(".".join(nxt))
                walk(el.elements, nxt)
            elif isinstance(el, past.Extension):
                walk(el.elements, stack + [f"extend:{el.typeName}"])
            elif isinstance(el, past.OneOf):
                for sub in el.elements:
                    if isinstance(sub, past.Field):
                        res["fields"][(sc, sub.number)] = (sub.name, sub.type, "", el.name, _json_name(sub))
            elif isinstance(el, past.Field):
                lbl = el.cardinality.value.lower() if el.cardinality else ""
                res["fields"][(sc, el.number)] = (el.name, el.type, lbl, "", _json_name(el))
            elif isinstance(el, past.MapField):
                res["fields"][(sc, el.number)] = (
                    el.name, f"map<{el.key_type},{el.value_type}>", "map", "", _json_name(el)
                )
            elif isinstance(el, past.Enum):
                esc = ".".join(stack + [el.name])
                for sub in el.elements:
                    if isinstance(sub, past.EnumValue):
                        k = (esc, sub.number)
                        prev = res["enums"].get(k, ())
                        res["enums"][k] = prev if sub.name in prev else prev + (sub.name,)
                    elif isinstance(sub, past.EnumReserved):
                        _add_reserved(res, sub, esc, 2147483647)
            elif isinstance(el, past.Service):
                ssc = ".".join(stack + [el.name])
                for sub in el.elements:
                    if isinstance(sub, past.Method):
                        req = ("stream " if sub.input_type.stream else "") + sub.input_type.type
                        resp = ("stream " if sub.output_type.stream else "") + sub.output_type.type
                        res["rpcs"][(ssc, sub.name)] = (req, resp)
            elif isinstance(el, past.Reserved) and sc:
                _add_reserved(res, el, sc, 536870911)

    walk(parsed.file_elements, [])
    return res


def _proto_name_index(parsed):
    f_idx = {(msg, v[0]): tag for (msg, tag), v in parsed["fields"].items()}
    j_idx = {(msg, _effective_json_name(v)): (tag, v[0]) for (msg, tag), v in parsed["fields"].items()}
    e_idx = {(en, nm): num for (en, num), names in parsed["enums"].items() for nm in names}
    return f_idx, j_idx, e_idx


def tag_is_reserved(reserved_map, scope, num):
    return any(lo <= num <= hi for lo, hi in reserved_map.get(scope, ()))


def _fmt_proto_val(kind, val):
    if kind == "fields":
        fname, ftype, label, oneof, jname = val
        pre = f"{label} " if label and label != "map" else ""
        oo = f" (oneof {oneof})" if oneof else ""
        jn = f" [json_name={jname}]" if jname else ""
        return f"{pre}{ftype} {fname}{oo}{jn}".strip()
    if kind == "enums":
        return "/".join(val)
    return f"({val[0]}) -> ({val[1]})"


def classify_proto_tier(path):
    if not path.endswith(".proto") or path.startswith("vendor/"):
        return None
    if "/third_party/" in f"/{path}":
        return "third-party"
    if PERSISTED_PROTO_RE.match(path):
        return "persisted"
    if EXTERN_API_PROTO_RE.match(path):
        return "external-plugin"
    return "ephemeral"


def _short_proto(path):
    for p in ("api/", "internal/proto/", "pkg/proto/"):
        if path.startswith(p):
            return path[len(p) :]
    return path


def _check_proto_upstream(up_p, up_idx, kind, key, t_val, upstream_main):
    """Unified upstream/main collision check for protobuf fields, enums, and RPCs."""
    if upstream_main is None:
        return "not checked", "no upstream/main ref provided"
    if t_val is None:
        if up_p is None:
            return "matches upstream/main", "file also absent on upstream/main"
        if key not in up_p[kind]:
            return "matches upstream/main", "also absent on upstream/main"
        return "differs from upstream/main", "still present on upstream/main"
    if up_p is None:
        return "unclaimed on upstream/main", "file absent on upstream/main"

    scope, ident = key
    if kind in ("fields", "enums") and tag_is_reserved(up_p["reserved"], scope, ident):
        return "COLLISION", f"upstream/main marks `{ident}` as `reserved` in `{scope}`"

    up_val = up_p[kind].get(key)
    if up_val == t_val:
        return "matches upstream/main", "identical on upstream/main"
    if up_val is not None:
        return (
            "COLLISION",
            f"upstream/main allocates `{scope}` `{ident}` to `{_fmt_proto_val(kind, up_val)}`",
        )

    if kind == "fields":
        if t_val[0] in up_p["reserved_names"].get(scope, ()):
            return "COLLISION", f"upstream/main marks field name `{t_val[0]}` as `reserved` in `{scope}`"
        other = up_idx[0].get((scope, t_val[0]))
        if other is not None and other != ident:
            return (
                "COLLISION",
                f"upstream/main defines `{scope}.{t_val[0]}` at tag `{other}` (fork uses `{ident}`)",
            )
        jname = _effective_json_name(t_val)
        other_j = up_idx[1].get((scope, jname))
        if other_j is not None and other_j[0] != ident:
            return (
                "COLLISION",
                f"upstream/main uses JSON name `{jname}` on `{scope}.{other_j[1]}` at tag `{other_j[0]}` (fork uses `{ident}`)",
            )
    elif kind == "enums":
        r_names = up_p["reserved_names"].get(scope, ())
        for nm in t_val:
            if nm in r_names:
                return "COLLISION", f"upstream/main marks enum name `{nm}` as `reserved` in `{scope}`"
            other = up_idx[2].get((scope, nm))
            if other is not None and other != ident:
                return (
                    "COLLISION",
                    f"upstream/main defines `{scope}.{nm}` at `{other}` (fork uses `{ident}`)",
                )
    return "unclaimed on upstream/main", f"`{scope}` `{ident}` is not allocated on upstream/main"


def _proto_delta_text(path, sp, tier, kind, scope, ident, b_val, t_val):
    verb = "Added" if b_val is None else ("Removed" if t_val is None else "Changed")
    b_fmt = _fmt_proto_val(kind, b_val) if b_val is not None else ""
    t_fmt = _fmt_proto_val(kind, t_val) if t_val is not None else ""
    if kind == "rpcs":
        suffix = ":removed" if t_val is None else ""
        fid = f"proto:{path}:{scope}.{ident}{suffix}"
        title = f"{verb} RPC `{scope}.{ident}` in `{sp}` ({tier})"
        if b_val and t_val:
            detail = f"Changed RPC from `{b_fmt}` to `{t_fmt}`."
        else:
            detail = f"{verb} RPC `{t_fmt or b_fmt}`."
        return fid, title, detail

    if kind == "enums":
        prefix, noun, sep, unit = "enum ", "Enum value", "=", "value"
    else:
        prefix, noun, sep, unit = "", "Tag", ".tag", "tag"

    if b_val and t_val:
        b_lbl = b_fmt if kind == "enums" else b_val[0]
        t_lbl = t_fmt if kind == "enums" else t_val[0]
        fid = f"proto:{path}:{scope}{sep}{ident}:changed"
        title = f"Changed {prefix}`{scope}` {unit} `{ident}` in `{sp}` ({b_lbl} -> {t_lbl}, {tier})"
        return fid, title, f"{noun} `{ident}` changed from `{b_fmt}` to `{t_fmt}`."

    val = t_val if b_val is None else b_val
    name = _fmt_proto_val(kind, val) if kind == "enums" else val[0]
    suffix = ":removed" if t_val is None else ""
    fid = f"proto:{path}:{scope}.{name}={ident}{suffix}"
    title = f"{verb} {prefix}`{scope}.{name} = {ident}` in `{sp}` ({tier})"
    detail = f"{noun} `{ident}` (`{t_fmt or b_fmt}`) {verb.lower()} in `{scope}`."
    return fid, title, detail


def _merge_ranges(rngs):
    out = []
    for lo, hi in sorted(rngs):
        if out and lo <= out[-1][1] + 1:
            out[-1] = (out[-1][0], max(out[-1][1], hi))
        else:
            out.append((lo, hi))
    return out


def _subtract_ranges(a, b):
    """Returns merged intervals present in `a` but not in `b`."""
    out, b_merged = [], _merge_ranges(b)
    for lo, hi in _merge_ranges(a):
        cur = lo
        for b_lo, b_hi in b_merged:
            if b_hi < cur:
                continue
            if b_lo > hi:
                break
            if b_lo > cur:
                out.append((cur, b_lo - 1))
            cur = b_hi + 1
            if cur > hi:
                break
        if cur <= hi:
            out.append((cur, hi))
    return out


def _diff_meta_and_reserved(path, sp, tier, status, base_p, target_p, up_p, up_idx, upstream_main):
    """Diffs file-level declarations (syntax, edition, package, go_package) and reserved entries."""
    out = []
    for mkey in ("syntax", "edition", "package", "go_package"):
        b_val, t_val = base_p["meta"].get(mkey), target_p["meta"].get(mkey)
        if b_val == t_val or (status == "A" and (up_p is None or up_p["meta"].get(mkey) == t_val)):
            continue
        if upstream_main is None:
            up_st, up_dt = "not checked", "no upstream/main ref provided"
        elif up_p is None:
            up_st, up_dt = (
                ("matches upstream/main", "file also absent on upstream/main")
                if t_val is None else ("unclaimed on upstream/main", "file absent on upstream/main")
            )
        elif up_p["meta"].get(mkey) == t_val:
            up_st, up_dt = "matches upstream/main", "identical on upstream/main"
        else:
            up_st = "differs from upstream/main"
            up_dt = f"upstream/main has `{mkey} = {up_p['meta'].get(mkey) or '<unset>'}`"
        b_s, t_s = b_val or "<unset>", t_val or "<unset>"
        ctype = "trivial" if tier == "third-party" else "breaking"
        out.append(Finding(
            f"proto:{path}:meta:{mkey}", "proto", ctype,
            f"Changed `{mkey}` in `{sp}` ({b_s} -> {t_s}, {tier})", path,
            f"File `{mkey}` changed from `{b_s}` to `{t_s}`.", up_st, up_dt,
        ))

    up_alloc = {}
    if up_p is not None:
        for sc, num in set(up_p["fields"]) | set(up_p["enums"]):
            up_alloc.setdefault(sc, []).append(num)

    for sc in sorted(set(base_p["reserved"]) | set(target_p["reserved"])):
        b_rngs, t_rngs = base_p["reserved"].get(sc, ()), target_p["reserved"].get(sc, ())
        up_rngs = up_p["reserved"].get(sc, ()) if up_p is not None else ()
        deltas = [
            (True, rng) for rng in _subtract_ranges(t_rngs, b_rngs)
        ] + [
            (False, rng) for rng in _subtract_ranges(b_rngs, t_rngs)
        ]
        for added, (lo, hi) in deltas:
            r_lbl = str(lo) if lo == hi else f"{lo} to {hi}"
            r_id = str(lo) if lo == hi else f"{lo}-{hi}"
            if upstream_main is None:
                up_st, up_dt = "not checked", "no upstream/main ref provided"
            elif up_p is None:
                up_st, up_dt = (
                    ("unclaimed on upstream/main", "file absent on upstream/main")
                    if added else ("matches upstream/main", "file also absent on upstream/main")
                )
            elif added:
                hit = next((n for n in sorted(up_alloc.get(sc, ())) if lo <= n <= hi), None)
                if hit is not None:
                    up_st = "COLLISION"
                    up_dt = f"upstream/main allocates `{sc}` tag `{hit}` inside fork `reserved {r_lbl}`"
                elif not _subtract_ranges([(lo, hi)], up_rngs):
                    up_st, up_dt = "matches upstream/main", "also reserved on upstream/main"
                else:
                    up_st, up_dt = "unclaimed on upstream/main", f"`reserved {r_lbl}` in `{sc}` is fork-only"
            else:
                if _subtract_ranges([(lo, hi)], up_rngs) == [(lo, hi)]:
                    up_st, up_dt = "matches upstream/main", "also not reserved on upstream/main"
                else:
                    up_st, up_dt = "differs from upstream/main", f"still reserved on upstream/main in `{sc}`"
            verb = "Added" if added else "Removed"
            ctype = "trivial" if tier == "third-party" else ("addition" if added else "breaking")
            out.append(Finding(
                f"proto:{path}:{sc}:reserved:{r_id}" + ("" if added else ":removed"), "proto", ctype,
                f"{verb} `reserved {r_lbl}` in `{sc}` ({sp}, {tier})", path,
                f"Reserved tag range `{r_lbl}` {verb.lower()} in `{sc}`.", up_st, up_dt,
            ))

    for sc in sorted(set(base_p["reserved_names"]) | set(target_p["reserved_names"])):
        b_nms, t_nms = base_p["reserved_names"].get(sc, set()), target_p["reserved_names"].get(sc, set())
        for nm in sorted(b_nms ^ t_nms):
            added = nm in t_nms
            if upstream_main is None:
                up_st, up_dt = "not checked", "no upstream/main ref provided"
            elif up_p is None:
                up_st, up_dt = (
                    ("unclaimed on upstream/main", "file absent on upstream/main")
                    if added else ("matches upstream/main", "file also absent on upstream/main")
                )
            elif added:
                if (sc, nm) in up_idx[0] or (sc, nm) in up_idx[1] or (sc, nm) in up_idx[2]:
                    up_st, up_dt = "COLLISION", f"upstream/main allocates `{nm}` in `{sc}` while fork reserves it"
                elif nm in up_p["reserved_names"].get(sc, ()):
                    up_st, up_dt = "matches upstream/main", "also reserved on upstream/main"
                else:
                    up_st, up_dt = "unclaimed on upstream/main", f'`reserved "{nm}"` in `{sc}` is fork-only'
            else:
                if nm not in up_p["reserved_names"].get(sc, ()):
                    up_st, up_dt = "matches upstream/main", "also not reserved on upstream/main"
                else:
                    up_st, up_dt = "differs from upstream/main", f'still reserved on upstream/main in `{sc}`'
            verb = "Added" if added else "Removed"
            ctype = "trivial" if tier == "third-party" else ("addition" if added else "breaking")
            out.append(Finding(
                f"proto:{path}:{sc}:reserved-name:{nm}" + ("" if added else ":removed"), "proto", ctype,
                f'{verb} `reserved "{nm}"` in `{sc}` ({sp}, {tier})', path,
                f'Reserved name `"{nm}"` {verb.lower()} in `{sc}`.', up_st, up_dt,
            ))
    return out


def scan(base, target, upstream_main, diff_map):
    findings, tp_added = [], []
    for path, status in sorted(diff_map.items()):
        tier = classify_proto_tier(path)
        if tier is None:
            continue
        if tier == "third-party" and status == "A":
            tp_added.append(path)
            continue

        base_txt = "" if status == "A" else (read_blob(base, path) or "")
        target_txt = read_blob(target, path)
        base_p = parse_proto(base_txt, f"{base[:cp.SHORT_LEN]}:{path}")
        target_p = parse_proto(target_txt or "", f"{target[:cp.SHORT_LEN]}:{path}")
        up_txt = read_blob(upstream_main, path) if upstream_main else None
        up_p = parse_proto(up_txt, f"{upstream_main[:cp.SHORT_LEN]}:{path}") if up_txt is not None else None
        up_idx = _proto_name_index(up_p) if up_p is not None else ({}, {}, {})

        # New proto file: summarize unless upstream/main has a different file at the same path
        # (in which case fall through to catch per-tag collisions against upstream/main).
        if status == "A" and (up_p is None or target_txt == up_txt):
            if upstream_main is None:
                up_st, up_dt = "not checked", "no upstream/main ref provided"
            elif up_txt is None:
                up_st, up_dt = "unclaimed on upstream/main", "file does not exist on upstream/main"
            else:
                up_st, up_dt = "matches upstream/main", "identical on upstream/main (waiting for release)"
            ctype = "addition" if tier in ("persisted", "external-plugin") else "trivial"
            findings.append(Finding(
                f"proto:{path}:new-file", "proto", ctype, f"Added {tier} proto `{path}`", path,
                f"New proto file ({len(target_p['messages'])} messages, {len(target_p['rpcs'])} RPCs).",
                up_st, up_dt,
            ))
            continue

        file_findings, sp = [], _short_proto(path)

        for kind in ("fields", "enums", "rpcs"):
            for key in sorted(set(base_p[kind]) | set(target_p[kind])):
                b_val, t_val = base_p[kind].get(key), target_p[kind].get(key)
                if b_val == t_val:
                    continue
                up_st, up_dt = _check_proto_upstream(up_p, up_idx, kind, key, t_val, upstream_main)
                fid, title, detail = _proto_delta_text(path, sp, tier, kind, key[0], key[1], b_val, t_val)
                ctype = "trivial" if tier == "third-party" else ("addition" if b_val is None else "breaking")
                file_findings.append(Finding(fid, "proto", ctype, title, path, detail, up_st, up_dt))

        if status != "D":
            file_findings.extend(
                _diff_meta_and_reserved(path, sp, tier, status, base_p, target_p, up_p, up_idx, upstream_main)
            )

        if not file_findings:
            up_st, up_dt = compare_blob_upstream(target, upstream_main, path)
            if status == "D" and tier != "third-party":
                file_findings.append(Finding(
                    f"proto:{path}:deleted", "proto", "breaking",
                    f"Deleted {tier} proto `{path}`", path,
                    "Proto file deleted.", up_st, up_dt,
                ))
            else:
                file_findings.append(Finding(
                    f"proto:{path}:annotations", "proto", "trivial",
                    f"Validation or comment edits in `{path}` ({tier})", path,
                    "No field tags, enum values, or RPC signatures changed.", up_st, up_dt,
                ))
        findings.extend(file_findings)

    grouped = {}
    for p in tp_added:
        prefix = (f"/{p}".split("/third_party/")[0] + "/third_party/").lstrip("/")
        grouped.setdefault(prefix, []).append(p)
    for prefix, paths in sorted(grouped.items()):
        if upstream_main is None:
            up_st, up_dt = "not checked", "no upstream/main ref provided"
        elif all(cp.blob(target, p) == cp.blob(upstream_main, p) for p in paths):
            up_st, up_dt = "matches upstream/main", "all files match upstream/main"
        elif all(cp.blob(upstream_main, p) is None for p in paths):
            up_st, up_dt = "unclaimed on upstream/main", "files do not exist on upstream/main"
        else:
            up_st, up_dt = "differs from upstream/main", "content differs from upstream/main"
        findings.append(Finding(
            f"proto:{prefix}:third-party", "proto", "trivial",
            f"Added {len(paths)} vendored third-party proto(s) under `{prefix}`", paths[0],
            "Internal third-party protocol definitions: " + ", ".join(f"`{os.path.basename(p)}`" for p in paths) + ".",
            up_st, up_dt, paths=paths,
        ))
    return findings
