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

// FORK-ONLY(substrate-rl): structural AST boundary checks that complement
// forbidigo in _fork/.golangci-boundary.yaml.

// Command boundarycheck checks Go source files for structural API-hardening
// rules that identifier-only linters cannot express:
//
//   - http-client-redirect: http.Client values in -http-dir must set a non-nil
//     CheckRedirect field.
//   - http-client-timeout: http.Client values in -http-dir must set a positive
//     Timeout field.
//   - unmount-nofollow: unix.Unmount and syscall.Unmount calls in any scanned
//     directory must include UMOUNT_NOFOLLOW in their flags.
//   - openfile-flags: os.OpenFile, unix.Open, unix.Openat, syscall.Open, and
//     syscall.Openat calls in -fs-dir must pass O_CREATE|O_EXCL, or O_NOFOLLOW
//     with O_NONBLOCK or O_DIRECTORY.
//   - root-openfile-flags: other three-argument OpenFile method calls and
//     four-argument (*os.Root).OpenFile method expressions in -fs-dir must pass
//     O_CREATE|O_EXCL, O_NONBLOCK, or O_DIRECTORY.
//
// Add "// boundarycheck:allow(<rule>[,<rule>...]) <reason>" on the flagged
// line or as a standalone comment on the line above it to permit an
// intentional exception.
//
// With -diff-stdin, pass a zero-context unified diff (git diff -U0
// --src-prefix=a/ --dst-prefix=b/); non-zero context lines inside a hunk are
// treated as changed. Because boundarycheck inspects syntax without full type
// or data-flow analysis, it does not track type aliases, make-allocated
// slices, non-constant flags or timeouts, or post-init field mutations, and it
// conservatively flags unkeyed http.Client literals.
package main

import (
	"bufio"
	"cmp"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type checkMask uint8

const (
	checkHTTP checkMask = 1 << iota
	checkFS
)

const (
	allowPrefix = "boundarycheck:allow"

	ruleHTTPRedirect = "http-client-redirect"
	ruleHTTPTimeout  = "http-client-timeout"
	ruleUnmount      = "unmount-nofollow"
	ruleOpenFile     = "openfile-flags"
	ruleRootOpenFile = "root-openfile-flags"

	msgHTTPRedirect = "set an explicit non-nil CheckRedirect on http.Client"
	msgHTTPTimeout  = "set an explicit positive Timeout on http.Client"
	msgRootOpenFile = "pass O_CREATE|O_EXCL, O_NONBLOCK, or O_DIRECTORY"
)

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(v string) error {
	clean, err := cleanRelPath(v)
	if err != nil {
		return err
	}
	*s = append(*s, clean)
	return nil
}

type lineRange struct {
	start    int
	end      int
	deletion bool // true for +start,0 hunks (lines deleted between start and start+1)
}

type diffRename struct {
	from string
	to   string
}

type parsedDiff struct {
	changed map[string][]lineRange
	renames []diffRename
}

type finding struct {
	path      string
	line      int
	col       int
	spanStart int
	spanEnd   int
	rule      string
	msg       string
}

func (f finding) String() string {
	return fmt.Sprintf("%s:%d:%d: [%s] %s (boundarycheck)", f.path, f.line, f.col, f.rule, f.msg)
}

func main() {
	code, err := run(os.Args[1:], ".", os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "boundarycheck: %v\n", err)
	}
	os.Exit(code)
}

func run(args []string, rootDir string, stdin io.Reader, stdout, stderr io.Writer) (code int, retErr error) {
	var fsDirs, httpDirs, newFiles stringList
	var diffStdin bool

	fset := flag.NewFlagSet("boundarycheck", flag.ContinueOnError)
	fset.SetOutput(stderr)
	fset.Var(&fsDirs, "fs-dir", "relative directory to check for open-flag and unmount rules (repeatable)")
	fset.Var(&httpDirs, "http-dir", "relative directory to check for http.Client and unmount rules (repeatable)")
	fset.BoolVar(&diffStdin, "diff-stdin", false, "read a zero-context unified diff (-U0) from stdin and report only findings whose AST span overlaps changed lines")
	fset.Var(&newFiles, "new-file", "relative file whose lines all count as new with -diff-stdin (repeatable)")
	if err := fset.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, nil
		}
		return 2, nil
	}
	if fset.NArg() != 0 || (len(fsDirs) == 0 && len(httpDirs) == 0) {
		return 2, errors.New("specify at least one -fs-dir or -http-dir and no positional arguments")
	}
	if len(newFiles) > 0 && !diffStdin {
		return 2, errors.New("-new-file requires -diff-stdin")
	}

	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return 2, err
	}
	defer func() {
		if cerr := root.Close(); cerr != nil {
			retErr = errors.Join(retErr, cerr)
			if code == 0 {
				code = 2
			}
		}
	}()

	var (
		changed    map[string][]lineRange
		newFileSet map[string]struct{}
		targets    map[string]checkMask
	)
	if diffStdin {
		diff, parseErr := parseUnifiedDiff(stdin)
		if parseErr != nil {
			return 2, fmt.Errorf("parsing diff: %w", parseErr)
		}
		changed = diff.changed
		newFileSet = make(map[string]struct{}, len(newFiles)+len(diff.renames))
		for _, p := range newFiles {
			newFileSet[p] = struct{}{}
		}
		for _, rn := range diff.renames {
			srcMask := maskForPath(rn.from, fsDirs, httpDirs)
			dstMask := maskForPath(rn.to, fsDirs, httpDirs)
			if dstMask&^srcMask != 0 {
				newFileSet[rn.to] = struct{}{}
			}
		}
		targets = collectDiffTargets(fsDirs, httpDirs, changed, newFileSet)
	} else {
		targets, err = collectAllTargets(root.FS(), fsDirs, httpDirs)
		if err != nil {
			return 2, err
		}
	}

	var findings []finding
	for _, rel := range slices.Sorted(maps.Keys(targets)) {
		if diffStdin {
			lfi, lerr := root.Lstat(rel)
			if lerr != nil {
				if errors.Is(lerr, fs.ErrNotExist) {
					continue
				}
				return 2, fmt.Errorf("stat %s: %w", rel, lerr)
			}
			if !lfi.Mode().IsRegular() {
				continue
			}
		}
		src, err := root.ReadFile(rel)
		if err != nil {
			if diffStdin && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return 2, fmt.Errorf("reading %s: %w", rel, err)
		}
		fileFindings, err := checkFile(rel, src, targets[rel])
		if err != nil {
			return 2, fmt.Errorf("parsing %s: %w", rel, err)
		}
		if diffStdin {
			_, allNew := newFileSet[rel]
			ranges := changed[rel]
			for _, f := range fileFindings {
				if allNew || overlapsRanges(f.spanStart, f.spanEnd, ranges) {
					findings = append(findings, f)
				}
			}
		} else {
			findings = append(findings, fileFindings...)
		}
	}

	for _, f := range findings {
		fmt.Fprintln(stdout, f)
	}
	if len(findings) > 0 {
		fmt.Fprintf(stdout, "%d issues (boundarycheck).\n", len(findings))
		return 1, nil
	}
	fmt.Fprintln(stdout, "0 issues.")
	return 0, nil
}

func cleanRelPath(p string) (string, error) {
	if p == "" {
		return "", errors.New("path must not be empty")
	}
	slash := path.Clean(filepath.ToSlash(p))
	if !fs.ValidPath(slash) {
		return "", fmt.Errorf("path %q must be relative and stay within the repository root", p)
	}
	return slash, nil
}

func maskForPath(rel string, fsDirs, httpDirs []string) checkMask {
	if !isCheckableFileName(rel) {
		return 0
	}
	dir := path.Dir(rel)
	var m checkMask
	for _, d := range httpDirs {
		if underDir(rel, d) && !isExcludedDir(dir, d) {
			m |= checkHTTP
			break
		}
	}
	for _, d := range fsDirs {
		if underDir(rel, d) && !isExcludedDir(dir, d) {
			m |= checkFS
			break
		}
	}
	return m
}

func underDir(rel, dir string) bool {
	return dir == "." || rel == dir || strings.HasPrefix(rel, dir+"/")
}

func isExcludedDir(dir, root string) bool {
	if dir == "pkg/client" || strings.HasPrefix(dir, "pkg/client/") {
		return true
	}
	if dir == "hack/tools" || strings.HasPrefix(dir, "hack/tools/") ||
		strings.HasSuffix(dir, "/hack/tools") || strings.Contains(dir, "/hack/tools/") {
		return true
	}
	for seg := range strings.SplitSeq(dir, "/") {
		if seg == "vendor" || seg == "_LICENSES" {
			return true
		}
	}
	var sub string
	switch {
	case dir == root:
		return false
	case root == ".":
		sub = dir
	case strings.HasPrefix(dir, root+"/"):
		sub = strings.TrimPrefix(dir, root+"/")
	default:
		return false
	}
	if sub == "pkg/client" || strings.HasPrefix(sub, "pkg/client/") {
		return true
	}
	for seg := range strings.SplitSeq(sub, "/") {
		if seg == "testdata" || strings.HasPrefix(seg, "_") {
			return true
		}
	}
	return false
}

func isCheckableFileName(rel string) bool {
	if !strings.HasSuffix(rel, ".go") ||
		strings.HasSuffix(rel, "_test.go") ||
		strings.HasSuffix(rel, ".pb.go") ||
		strings.HasSuffix(rel, ".pb.gw.go") {
		return false
	}
	return !strings.HasPrefix(path.Base(rel), "zz_generated")
}

func collectAllTargets(fsys fs.FS, fsDirs, httpDirs []string) (map[string]checkMask, error) {
	targets := make(map[string]checkMask)
	walk := func(dir string, bit checkMask) error {
		return fs.WalkDir(fsys, dir, func(rel string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if isExcludedDir(rel, dir) {
					return fs.SkipDir
				}
				return nil
			}
			if d.Type().IsRegular() && isCheckableFileName(rel) && !isExcludedDir(path.Dir(rel), dir) {
				targets[rel] |= bit
			}
			return nil
		})
	}
	for _, d := range httpDirs {
		if err := walk(d, checkHTTP); err != nil {
			return nil, fmt.Errorf("walking %s: %w", d, err)
		}
	}
	for _, d := range fsDirs {
		if err := walk(d, checkFS); err != nil {
			return nil, fmt.Errorf("walking %s: %w", d, err)
		}
	}
	return targets, nil
}

func collectDiffTargets(fsDirs, httpDirs []string, changed map[string][]lineRange, newFiles map[string]struct{}) map[string]checkMask {
	targets := make(map[string]checkMask)
	add := func(rel string) {
		if m := maskForPath(rel, fsDirs, httpDirs); m != 0 {
			targets[rel] = m
		}
	}
	for rel := range changed {
		add(rel)
	}
	for rel := range newFiles {
		add(rel)
	}
	return targets
}

// parseUnifiedDiff extracts 1-based changed line ranges (including deletion
// anchors for +start,0 hunks) and rename pairs from a zero-context unified diff
// generated with -U0 --src-prefix=a/ --dst-prefix=b/.
func parseUnifiedDiff(r io.Reader) (parsedDiff, error) {
	out := parsedDiff{changed: make(map[string][]lineRange)}
	br := bufio.NewReader(r)
	var (
		cur        string
		renameFrom string
		renameTo   string
		inHeader   = true
	)
	flushRename := func() error {
		if renameFrom == "" && renameTo == "" {
			return nil
		}
		if renameFrom == "" || renameTo == "" {
			return fmt.Errorf("incomplete rename header (from=%q, to=%q)", renameFrom, renameTo)
		}
		out.renames = append(out.renames, diffRename{from: renameFrom, to: renameTo})
		renameFrom, renameTo = "", ""
		return nil
	}
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			line = strings.TrimRight(line, "\r\n")
			switch {
			case strings.HasPrefix(line, "diff --git "):
				if rerr := flushRename(); rerr != nil {
					return parsedDiff{}, rerr
				}
				cur = ""
				inHeader = true
			case inHeader && strings.HasPrefix(line, "rename from "):
				rel, pathErr := parseDiffPath(strings.TrimPrefix(line, "rename from "), "")
				if pathErr != nil {
					return parsedDiff{}, fmt.Errorf("invalid rename path %q: %w", line, pathErr)
				}
				renameFrom = rel
			case inHeader && strings.HasPrefix(line, "rename to "):
				rel, pathErr := parseDiffPath(strings.TrimPrefix(line, "rename to "), "")
				if pathErr != nil {
					return parsedDiff{}, fmt.Errorf("invalid rename path %q: %w", line, pathErr)
				}
				renameTo = rel
			case inHeader && strings.HasPrefix(line, "+++ "):
				// Git appends a trailing tab to unquoted +++ paths containing
				// spaces; literal tabs in filenames are always C-quoted.
				raw := strings.TrimSuffix(strings.TrimPrefix(line, "+++ "), "\t")
				if raw == "/dev/null" {
					cur = ""
				} else {
					rel, pathErr := parseDiffPath(raw, "b/")
					if pathErr != nil {
						return parsedDiff{}, fmt.Errorf("invalid diff path %q: %w", line, pathErr)
					}
					cur = rel
				}
			case cur != "" && strings.HasPrefix(line, "@@ "):
				inHeader = false
				rng, ok, parseErr := parseHunkNewRange(line)
				if parseErr != nil {
					return parsedDiff{}, parseErr
				}
				if ok {
					out.changed[cur] = append(out.changed[cur], rng)
				}
			}
		}
		if errors.Is(err, io.EOF) {
			if rerr := flushRename(); rerr != nil {
				return parsedDiff{}, rerr
			}
			return out, nil
		}
		if err != nil {
			return parsedDiff{}, err
		}
	}
}

func parseDiffPath(raw, prefix string) (string, error) {
	if strings.HasPrefix(raw, `"`) {
		unquoted, err := strconv.Unquote(raw)
		if err != nil {
			return "", fmt.Errorf("malformed quoted path %q: %w", raw, err)
		}
		raw = unquoted
	}
	rest, ok := strings.CutPrefix(raw, prefix)
	if !ok {
		return "", fmt.Errorf("path %q missing expected prefix %q", raw, prefix)
	}
	return cleanRelPath(rest)
}

func parseHunkNewRange(header string) (lineRange, bool, error) {
	// Format: "@@ -old[,count] +new[,count] @@..."
	fields := strings.Fields(header)
	if len(fields) < 4 || fields[0] != "@@" || !strings.HasPrefix(fields[2], "+") || fields[3] != "@@" {
		return lineRange{}, false, fmt.Errorf("malformed hunk header %q", header)
	}
	spec := strings.TrimPrefix(fields[2], "+")
	startStr, countStr, hasCount := strings.Cut(spec, ",")
	start, err := strconv.Atoi(startStr)
	if err != nil || start < 0 {
		return lineRange{}, false, fmt.Errorf("malformed hunk start in %q", header)
	}
	count := 1
	if hasCount {
		count, err = strconv.Atoi(countStr)
		if err != nil || count < 0 {
			return lineRange{}, false, fmt.Errorf("malformed hunk count in %q", header)
		}
	}
	if start == 0 {
		return lineRange{}, false, nil
	}
	if count == 0 {
		return lineRange{start: start, end: start, deletion: true}, true, nil
	}
	return lineRange{start: start, end: start + count - 1}, true, nil
}

func overlapsRanges(spanStart, spanEnd int, ranges []lineRange) bool {
	for _, r := range ranges {
		if r.deletion {
			if spanStart <= r.start && r.start < spanEnd {
				return true
			}
			continue
		}
		if spanStart <= r.end && r.start <= spanEnd {
			return true
		}
	}
	return false
}

const (
	pkgHTTP    = "net/http"
	pkgOS      = "os"
	pkgSyscall = "syscall"
	pkgTime    = "time"
	pkgUnix    = "golang.org/x/sys/unix"
)

func isTrackedPkg(pkgPath string) bool {
	switch pkgPath {
	case pkgHTTP, pkgOS, pkgSyscall, pkgTime, pkgUnix:
		return true
	}
	return false
}

type pkgImports struct {
	aliases map[string]string   // local name -> import path
	dots    map[string]struct{} // dot-imported paths
}

func collectImports(file *ast.File) pkgImports {
	imp := pkgImports{
		aliases: make(map[string]string),
		dots:    make(map[string]struct{}),
	}
	for _, spec := range file.Imports {
		pkgPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if spec.Name == nil {
			base := path.Base(pkgPath)
			// In valid Go, a second unaliased import sharing a tracked
			// package's basename must declare a different package name, so do
			// not let it shadow the tracked package.
			if !isTrackedPkg(imp.aliases[base]) {
				imp.aliases[base] = pkgPath
			}
			continue
		}
		switch spec.Name.Name {
		case "_":
		case ".":
			imp.dots[pkgPath] = struct{}{}
		default:
			imp.aliases[spec.Name.Name] = pkgPath
		}
	}
	return imp
}

func (p pkgImports) matches(expr ast.Expr, name string, pkgPaths ...string) bool {
	switch e := unwrapParen(expr).(type) {
	case *ast.SelectorExpr:
		if e.Sel.Name != name {
			return false
		}
		id, ok := unwrapParen(e.X).(*ast.Ident)
		if !ok {
			return false
		}
		return slices.Contains(pkgPaths, p.aliases[id.Name])
	case *ast.Ident:
		if e.Name != name {
			return false
		}
		for _, pkgPath := range pkgPaths {
			if _, ok := p.dots[pkgPath]; ok {
				return true
			}
		}
	}
	return false
}

func (p pkgImports) isPkgIdent(expr ast.Expr, pkgPath string) bool {
	id, ok := unwrapParen(expr).(*ast.Ident)
	return ok && p.aliases[id.Name] == pkgPath
}

func isKnownRule(rule string) bool {
	switch rule {
	case ruleHTTPRedirect, ruleHTTPTimeout, ruleUnmount, ruleOpenFile, ruleRootOpenFile:
		return true
	}
	return false
}

func collectAllowLines(fset *token.FileSet, file *ast.File, src []byte) map[int]map[string]struct{} {
	allowed := make(map[int]map[string]struct{})
	for _, cg := range file.Comments {
		for _, c := range cg.List {
			rules := parseAllowDirective(c.Text)
			if len(rules) == 0 {
				continue
			}
			startPos := fset.PositionFor(c.Pos(), false)
			endPos := fset.PositionFor(c.End(), false)
			targetLine := endPos.Line
			if c.End() > c.Pos() {
				targetLine = fset.PositionFor(c.End()-1, false).Line
			}
			if isStandaloneComment(src, startPos.Offset, endPos.Offset) {
				targetLine++
			}
			set := allowed[targetLine]
			if set == nil {
				set = make(map[string]struct{}, len(rules))
				allowed[targetLine] = set
			}
			for _, r := range rules {
				set[r] = struct{}{}
			}
		}
	}
	return allowed
}

func parseAllowDirective(raw string) []string {
	text := strings.TrimPrefix(raw, "//")
	if text == raw {
		text = strings.TrimSuffix(strings.TrimPrefix(raw, "/*"), "*/")
	}
	for {
		trimmed := strings.TrimSpace(text)
		if rest, ok := strings.CutPrefix(trimmed, allowPrefix); ok {
			if rules := parseAllowSpec(rest); len(rules) > 0 {
				return rules
			}
		}
		_, after, ok := strings.Cut(text, "//")
		if !ok {
			return nil
		}
		text = after
	}
}

func parseAllowSpec(rest string) []string {
	if !strings.HasPrefix(rest, "(") {
		return nil
	}
	ruleList, reason, ok := strings.Cut(rest[1:], ")")
	if !ok || len(reason) == 0 {
		return nil
	}
	if reason[0] != ' ' && reason[0] != '\t' && reason[0] != '\n' && reason[0] != '\r' {
		return nil
	}
	reasonText := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(reason), "/"))
	if reasonText == "" {
		return nil
	}
	var rules []string
	for part := range strings.SplitSeq(ruleList, ",") {
		rule := strings.TrimSpace(part)
		if !isKnownRule(rule) {
			return nil
		}
		rules = append(rules, rule)
	}
	return rules
}

func isStandaloneComment(src []byte, startOffset, endOffset int) bool {
	for i := startOffset - 1; i >= 0 && src[i] != '\n'; i-- {
		if src[i] != ' ' && src[i] != '\t' && src[i] != '\r' {
			return false
		}
	}
	for i := endOffset; i < len(src) && src[i] != '\n'; i++ {
		if src[i] != ' ' && src[i] != '\t' && src[i] != '\r' {
			return false
		}
	}
	return true
}

func isAllowed(line int, rule string, allowed map[int]map[string]struct{}) bool {
	_, ok := allowed[line][rule]
	return ok
}

type reportFunc func(pos, spanStart, spanEnd token.Pos, rule, msg string)

func checkFile(rel string, src []byte, mask checkMask) ([]finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	imp := collectImports(file)
	allowed := collectAllowLines(fset, file, src)

	var out []finding
	report := func(pos, spanStart, spanEnd token.Pos, rule, msg string) {
		p := fset.PositionFor(pos, false)
		if isAllowed(p.Line, rule, allowed) {
			return
		}
		startLine := fset.PositionFor(spanStart, false).Line
		if spanEnd > spanStart {
			spanEnd--
		}
		endLine := fset.PositionFor(spanEnd, false).Line
		out = append(out, finding{
			path:      rel,
			line:      p.Line,
			col:       p.Column,
			spanStart: startLine,
			spanEnd:   endLine,
			rule:      rule,
			msg:       msg,
		})
	}

	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CompositeLit:
			if mask&checkHTTP != 0 {
				if imp.matches(node.Type, "Client", pkgHTTP) {
					checkHTTPClientLit(node, imp, report)
				} else {
					checkElidedHTTPClientElts(node, imp, report)
				}
			}
		case *ast.ValueSpec:
			if mask&checkHTTP != 0 && len(node.Values) == 0 && imp.matches(node.Type, "Client", pkgHTTP) {
				report(node.Pos(), node.Pos(), node.End(), ruleHTTPRedirect, msgHTTPRedirect)
				report(node.Pos(), node.Pos(), node.End(), ruleHTTPTimeout, msgHTTPTimeout)
			}
		case *ast.StructType:
			if mask&checkHTTP != 0 && node.Fields != nil {
				for _, field := range node.Fields.List {
					if imp.matches(field.Type, "Client", pkgHTTP) {
						report(field.Pos(), field.Pos(), field.End(), ruleHTTPRedirect, msgHTTPRedirect)
						report(field.Pos(), field.Pos(), field.End(), ruleHTTPTimeout, msgHTTPTimeout)
					}
				}
			}
		case *ast.CallExpr:
			if mask&checkHTTP != 0 && isNewHTTPClient(node, imp) {
				report(node.Pos(), node.Pos(), node.End(), ruleHTTPRedirect, msgHTTPRedirect)
				report(node.Pos(), node.Pos(), node.End(), ruleHTTPTimeout, msgHTTPTimeout)
			}
			checkUnmountCall(node, imp, report)
			if mask&checkFS != 0 {
				checkOpenCall(node, imp, report)
			}
		}
		return true
	})

	slices.SortFunc(out, func(a, b finding) int {
		return cmp.Or(
			cmp.Compare(a.line, b.line),
			cmp.Compare(a.col, b.col),
			cmp.Compare(a.rule, b.rule),
		)
	})
	return out, nil
}

func isHTTPClientOrPtr(expr ast.Expr, imp pkgImports) bool {
	expr = unwrapParen(expr)
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	return imp.matches(expr, "Client", pkgHTTP)
}

func checkElidedHTTPClientElts(lit *ast.CompositeLit, imp pkgImports, report reportFunc) {
	var elemType ast.Expr
	switch t := unwrapParen(lit.Type).(type) {
	case *ast.ArrayType:
		elemType = t.Elt
	case *ast.MapType:
		elemType = t.Value
	default:
		return
	}
	if !isHTTPClientOrPtr(elemType, imp) {
		return
	}
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			elt = kv.Value
		}
		if inner, ok := elt.(*ast.CompositeLit); ok && inner.Type == nil {
			checkHTTPClientLit(inner, imp, report)
		}
	}
}

func isNewHTTPClient(call *ast.CallExpr, imp pkgImports) bool {
	id, ok := unwrapParen(call.Fun).(*ast.Ident)
	if !ok || id.Name != "new" || len(call.Args) != 1 {
		return false
	}
	return imp.matches(call.Args[0], "Client", pkgHTTP)
}

func checkHTTPClientLit(lit *ast.CompositeLit, imp pkgImports, report reportFunc) {
	hasRedirect, hasTimeout := false, false
	redirectPos, redirectStart, redirectEnd := lit.Pos(), lit.Pos(), lit.End()
	timeoutPos, timeoutStart, timeoutEnd := lit.Pos(), lit.Pos(), lit.End()
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch key.Name {
		case "CheckRedirect":
			if !isNilIdent(kv.Value) {
				hasRedirect = true
			} else {
				redirectPos, redirectStart, redirectEnd = kv.Pos(), kv.Pos(), kv.End()
			}
		case "Timeout":
			if !isNonPositiveDuration(kv.Value, imp) {
				hasTimeout = true
			} else {
				timeoutPos, timeoutStart, timeoutEnd = kv.Pos(), kv.Pos(), kv.End()
			}
		}
	}
	if !hasRedirect {
		report(redirectPos, redirectStart, redirectEnd, ruleHTTPRedirect, msgHTTPRedirect)
	}
	if !hasTimeout {
		report(timeoutPos, timeoutStart, timeoutEnd, ruleHTTPTimeout, msgHTTPTimeout)
	}
}

func isNilIdent(expr ast.Expr) bool {
	for {
		expr = unwrapParen(expr)
		call, ok := expr.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 || call.Ellipsis != token.NoPos {
			break
		}
		if _, isFunc := unwrapParen(call.Fun).(*ast.FuncType); !isFunc {
			break
		}
		expr = call.Args[0]
	}
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == "nil"
}

func isNonPositiveDuration(expr ast.Expr, imp pkgImports) bool {
	v, ok := evalDurationConst(expr, imp)
	return ok && isRealConst(v) && constant.Sign(v) <= 0
}

func isRealConst(v constant.Value) bool {
	return v.Kind() == constant.Int || v.Kind() == constant.Float
}

func evalDurationConst(expr ast.Expr, imp pkgImports) (constant.Value, bool) {
	expr = unwrapParen(expr)
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.INT && e.Kind != token.FLOAT && e.Kind != token.CHAR {
			return nil, false
		}
		v := constant.MakeFromLiteral(e.Value, e.Kind, 0)
		if !isRealConst(v) {
			return nil, false
		}
		return v, true
	case *ast.UnaryExpr:
		if e.Op != token.ADD && e.Op != token.SUB {
			return nil, false
		}
		v, ok := evalDurationConst(e.X, imp)
		if !ok {
			return nil, false
		}
		res := constant.UnaryOp(e.Op, v, 0)
		return res, isRealConst(res)
	case *ast.BinaryExpr:
		lv, lok := evalDurationConst(e.X, imp)
		rv, rok := evalDurationConst(e.Y, imp)
		switch e.Op {
		case token.MUL:
			if (lok && constant.Sign(lv) == 0) || (rok && constant.Sign(rv) == 0) {
				return constant.MakeInt64(0), true
			}
			if lok && rok {
				res := constant.BinaryOp(lv, token.MUL, rv)
				return res, isRealConst(res)
			}
		case token.ADD, token.SUB:
			if lok && rok {
				res := constant.BinaryOp(lv, e.Op, rv)
				return res, isRealConst(res)
			}
		case token.QUO:
			if lok && constant.Sign(lv) == 0 {
				return constant.MakeInt64(0), true
			}
			if lok && rok && constant.Sign(rv) != 0 {
				op := token.QUO
				if lv.Kind() == constant.Int && rv.Kind() == constant.Int {
					op = token.QUO_ASSIGN
				}
				res := constant.BinaryOp(lv, op, rv)
				return res, isRealConst(res)
			}
		}
		return nil, false
	case *ast.CallExpr:
		if len(e.Args) == 1 && e.Ellipsis == token.NoPos && imp.matches(e.Fun, "Duration", pkgTime) {
			return evalDurationConst(e.Args[0], imp)
		}
		return nil, false
	default:
		return evalTimeUnit(expr, imp)
	}
}

func evalTimeUnit(expr ast.Expr, imp pkgImports) (constant.Value, bool) {
	units := [...]struct {
		name string
		val  time.Duration
	}{
		{"Nanosecond", time.Nanosecond},
		{"Microsecond", time.Microsecond},
		{"Millisecond", time.Millisecond},
		{"Second", time.Second},
		{"Minute", time.Minute},
		{"Hour", time.Hour},
	}
	for _, u := range units {
		if imp.matches(expr, u.name, pkgTime) {
			return constant.MakeInt64(int64(u.val)), true
		}
	}
	return nil, false
}

func unwrapParen(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

func checkUnmountCall(call *ast.CallExpr, imp pkgImports, report reportFunc) {
	if len(call.Args) != 2 || !imp.matches(call.Fun, "Unmount", pkgUnix, pkgSyscall) {
		return
	}
	if !hasORFlag(call.Args[1], imp, "UMOUNT_NOFOLLOW", pkgUnix, pkgSyscall) {
		report(call.Pos(), call.Pos(), call.End(), ruleUnmount, "pass unix.UMOUNT_NOFOLLOW to Unmount")
	}
}

func checkOpenCall(call *ast.CallExpr, imp pkgImports, report reportFunc) {
	fun := unwrapParen(call.Fun)
	switch {
	case len(call.Args) == 3 && (imp.matches(fun, "OpenFile", pkgOS) || imp.matches(fun, "Open", pkgUnix, pkgSyscall)):
		if !hasSafeRawOpenFlags(call.Args[1], imp) {
			report(call.Pos(), call.Pos(), call.End(), ruleOpenFile, "pass O_CREATE|O_EXCL, or O_NOFOLLOW with O_NONBLOCK or O_DIRECTORY")
		}
	case len(call.Args) == 4 && imp.matches(fun, "Openat", pkgUnix, pkgSyscall):
		if !hasSafeRawOpenFlags(call.Args[2], imp) {
			report(call.Pos(), call.Pos(), call.End(), ruleOpenFile, "pass O_CREATE|O_EXCL, or O_NOFOLLOW with O_NONBLOCK or O_DIRECTORY")
		}
	case len(call.Args) == 4 && isRootOpenFileMethodExpr(fun, imp):
		if !hasSafeRootOpenFlags(call.Args[2], imp) {
			report(call.Pos(), call.Pos(), call.End(), ruleRootOpenFile, msgRootOpenFile)
		}
	case len(call.Args) == 3:
		sel, ok := fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "OpenFile" || imp.isPkgIdent(sel.X, pkgOS) {
			return
		}
		// Match internal/safefs: (*os.Root).OpenFile does not take O_NOFOLLOW.
		if !hasSafeRootOpenFlags(call.Args[1], imp) {
			report(call.Pos(), call.Pos(), call.End(), ruleRootOpenFile, msgRootOpenFile)
		}
	}
}

func isRootOpenFileMethodExpr(fun ast.Expr, imp pkgImports) bool {
	sel, ok := unwrapParen(fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "OpenFile" {
		return false
	}
	star, ok := unwrapParen(sel.X).(*ast.StarExpr)
	return ok && imp.matches(star.X, "Root", pkgOS)
}

func hasCreateExcl(flagExpr ast.Expr, imp pkgImports) bool {
	hasCreate := hasORFlag(flagExpr, imp, "O_CREATE", pkgOS) ||
		hasORFlag(flagExpr, imp, "O_CREAT", pkgUnix, pkgSyscall)
	hasExcl := hasORFlag(flagExpr, imp, "O_EXCL", pkgOS, pkgUnix, pkgSyscall)
	return hasCreate && hasExcl
}

func hasNonblockOrDir(flagExpr ast.Expr, imp pkgImports) bool {
	return hasORFlag(flagExpr, imp, "O_NONBLOCK", pkgUnix, pkgSyscall) ||
		hasORFlag(flagExpr, imp, "O_DIRECTORY", pkgUnix, pkgSyscall)
}

func hasSafeRawOpenFlags(flagExpr ast.Expr, imp pkgImports) bool {
	if hasCreateExcl(flagExpr, imp) {
		return true
	}
	return hasORFlag(flagExpr, imp, "O_NOFOLLOW", pkgUnix, pkgSyscall) && hasNonblockOrDir(flagExpr, imp)
}

func hasSafeRootOpenFlags(flagExpr ast.Expr, imp pkgImports) bool {
	return hasCreateExcl(flagExpr, imp) || hasNonblockOrDir(flagExpr, imp)
}

// hasORFlag reports whether expr unconditionally ORs in the named constant from
// one of pkgPaths.
func hasORFlag(expr ast.Expr, imp pkgImports, name string, pkgPaths ...string) bool {
	expr = unwrapParen(expr)
	if bin, ok := expr.(*ast.BinaryExpr); ok && bin.Op == token.OR {
		return hasORFlag(bin.X, imp, name, pkgPaths...) || hasORFlag(bin.Y, imp, name, pkgPaths...)
	}
	return imp.matches(expr, name, pkgPaths...)
}
