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

// FORK-ONLY(substrate-rl): unit tests for boundarycheck.

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCheckFile(t *testing.T) {
	cases := []struct {
		name string
		mask checkMask
		src  string
		want []string
	}{
		{
			name: "http client missing both fields",
			mask: checkHTTP,
			src: `package p
import "net/http"
var _ = &http.Client{}
`,
			want: []string{"http-client-redirect", "http-client-timeout"},
		},
		{
			name: "http client explicit nil and zero",
			mask: checkHTTP,
			src: `package p
import h "net/http"
var _ = &h.Client{
	CheckRedirect: nil,
	Timeout:       0,
}
`,
			want: []string{"http-client-redirect", "http-client-timeout"},
		},
		{
			name: "http client configured is allowed",
			mask: checkHTTP,
			src: `package p
import (
	"net/http"
	"time"
)
var _ = &http.Client{
	Timeout: 5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}
var _ *http.Client
`,
		},
		{
			name: "http client new and zero-value var",
			mask: checkHTTP,
			src: `package p
import "net/http"
func f() {
	_ = new(http.Client)
	var c http.Client
	_ = c
}
`,
			want: []string{
				"http-client-redirect", "http-client-timeout",
				"http-client-redirect", "http-client-timeout",
			},
		},
		{
			name: "http client dot import and unrelated package",
			mask: checkHTTP,
			src: `package p
import (
	. "net/http"
	other "example.com/http"
)
var _ = Client{}
var _ = other.Client{}
`,
			want: []string{"http-client-redirect", "http-client-timeout"},
		},
		{
			name: "http client ignored without checkHTTP",
			mask: checkFS,
			src: `package p
import "net/http"
var _ = &http.Client{}
`,
		},
		{
			name: "unmount requires UMOUNT_NOFOLLOW",
			mask: checkHTTP,
			src: `package p
import (
	"syscall"
	u "golang.org/x/sys/unix"
)
func f(p string, flags int) {
	_ = u.Unmount(p, u.MNT_DETACH)
	_ = u.Unmount(p, flags&^u.UMOUNT_NOFOLLOW)
	_ = syscall.Unmount(p, syscall.MNT_DETACH)
	_ = u.Unmount(p, u.MNT_DETACH|u.UMOUNT_NOFOLLOW)
	_ = u.Unmount(p, (u.UMOUNT_NOFOLLOW))
}
`,
			want: []string{"unmount-nofollow", "unmount-nofollow", "unmount-nofollow"},
		},
		{
			name: "openfile and unix open flags",
			mask: checkFS,
			src: `package p
import (
	"os"
	"syscall"
	"golang.org/x/sys/unix"
)
func f(p string, dirfd int, r *os.Root) {
	_, _ = os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	_, _ = os.OpenFile(p, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	_, _ = os.OpenFile(p, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0)
	_, _ = os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	_, _ = os.OpenFile(p, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	_, _ = os.OpenFile(p, os.O_RDONLY|unix.O_NONBLOCK, 0)
	_, _ = unix.Open(p, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0o600)
	_, _ = unix.Open(p, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	_, _ = unix.Openat(dirfd, p, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	_, _ = unix.Openat(dirfd, p, unix.O_RDONLY, 0)
	_, _ = syscall.Open(p, syscall.O_RDONLY, 0)
	_, _ = r.OpenFile(p, os.O_RDONLY|unix.O_NONBLOCK, 0)
	_, _ = r.OpenFile(p, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	_, _ = r.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	_, _ = r.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
}
`,
			want: []string{
				"openfile-flags",
				"openfile-flags",
				"openfile-flags",
				"openfile-flags",
				"openfile-flags",
				"openfile-flags",
				"root-openfile-flags",
			},
		},
		{
			name: "http client non-positive timeout and typed-nil redirect",
			mask: checkHTTP,
			src: `package p
import (
	"net/http"
	"time"
)
func nr(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
func f(d time.Duration) {
	_ = &http.Client{CheckRedirect: nr, Timeout: -1}
	_ = &http.Client{CheckRedirect: nr, Timeout: -5 * time.Second}
	_ = &http.Client{CheckRedirect: nr, Timeout: 0 * time.Second}
	_ = &http.Client{CheckRedirect: nr, Timeout: time.Duration(0)}
	_ = &http.Client{CheckRedirect: nr, Timeout: -0}
	_ = &http.Client{CheckRedirect: nr, Timeout: 0.0}
	_ = &http.Client{CheckRedirect: (func(*http.Request, []*http.Request) error)(nil), Timeout: time.Second}
	_ = &http.Client{CheckRedirect: nr, Timeout: 0 * d}
	_ = &http.Client{CheckRedirect: nr, Timeout: +0}
	_ = &http.Client{CheckRedirect: nr, Timeout: time.Duration(-2)}
	_ = &http.Client{CheckRedirect: nr, Timeout: (-2) * (-time.Second)}
	_ = &http.Client{CheckRedirect: nr, Timeout: d}
	_ = &http.Client{CheckRedirect: (func(*http.Request, []*http.Request) error)(nr), Timeout: time.Second}
}
`,
			want: []string{
				"http-client-timeout",
				"http-client-timeout",
				"http-client-timeout",
				"http-client-timeout",
				"http-client-timeout",
				"http-client-timeout",
				"http-client-redirect",
				"http-client-timeout",
				"http-client-timeout",
				"http-client-timeout",
			},
		},
		{
			name: "http client struct fields, elided literals, and parenthesized new",
			mask: checkHTTP,
			src: `package p
import (
	"net/http"
	"time"
)
func nr(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
type holder struct {
	c http.Client
	p *http.Client
}
var (
	_ = []http.Client{{}, {CheckRedirect: nr, Timeout: time.Second}}
	_ = []*http.Client{0: {}}
	_ = map[string]http.Client{"a": {}}
	_ = []http.Client{http.Client{}}
	_ = (new)((http.Client))
)
`,
			want: []string{
				"http-client-redirect", "http-client-timeout",
				"http-client-redirect", "http-client-timeout",
				"http-client-redirect", "http-client-timeout",
				"http-client-redirect", "http-client-timeout",
				"http-client-redirect", "http-client-timeout",
				"http-client-redirect", "http-client-timeout",
			},
		},
		{
			name: "parenthesized calls and root OpenFile method expression",
			mask: checkFS,
			src: `package p
import (
	"os"
	"golang.org/x/sys/unix"
)
func f(p string, r *os.Root) {
	_ = (unix.Unmount)(p, 0)
	_, _ = (os.OpenFile)(p, os.O_RDONLY, 0)
	_, _ = (*os.Root).OpenFile(r, p, os.O_RDONLY, 0)
	_, _ = (*os.Root).OpenFile(r, p, os.O_RDONLY|unix.O_NONBLOCK, 0)
	_, _ = ((r).OpenFile)(p, os.O_RDONLY, 0)
}
`,
			want: []string{
				"unmount-nofollow",
				"openfile-flags",
				"root-openfile-flags",
				"root-openfile-flags",
			},
		},
		{
			name: "unaliased import sharing basename does not shadow tracked package",
			mask: checkHTTP,
			src: `package p
import (
	"net/http"
	"example.com/http"
)
var _ = &http.Client{}
`,
			want: []string{"http-client-redirect", "http-client-timeout"},
		},
		{
			name: "allow comment requires rule scope and reason",
			mask: checkHTTP | checkFS,
			src: `package p
import (
	"net/http"
	"os"
)
func f(p string) {
	// boundarycheck:allow(http-client-redirect,http-client-timeout) streaming client uses per-request deadlines
	_ = &http.Client{}
	// boundarycheck:allow(http-client-timeout) timeout only
	_ = &http.Client{}
	// boundarycheck:allow blanket suppression is rejected
	_, _ = os.OpenFile(p, os.O_RDWR, 0)
	_, _ = os.OpenFile(p, os.O_RDWR, 0) // boundarycheck:allow(openfile-flags) fixed host device
	_, _ = os.OpenFile(p, os.O_RDWR, 0) // boundarycheck:allow(openfile-flags) // slash-prefixed reason
	_, _ = os.OpenFile(p, os.O_RDWR, 0) //nolint:gosec // boundarycheck:allow(openfile-flags) // chained reason
	_, _ = os.OpenFile(p, os.O_RDWR, 0) // boundarycheck:allow(openfile-flags)
	_, _ = os.OpenFile(p, os.O_RDWR, 0) // boundarycheck:allow(openfile-flags) //
	_, _ = os.OpenFile(p, os.O_RDWR, 0) // boundarycheck:allowed(openfile-flags) nope
	_, _ = os.OpenFile(p, os.O_RDWR, 0) // boundarycheck:allow() empty
	_, _ = os.OpenFile(p, os.O_RDWR, 0) // boundarycheck:allow(unknown-rule) typo
}
`,
			want: []string{
				"http-client-redirect",
				"openfile-flags",
				"openfile-flags",
				"openfile-flags",
				"openfile-flags",
				"openfile-flags",
				"openfile-flags",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotFindings, err := checkFile("a.go", []byte(tc.src), tc.mask)
			if err != nil {
				t.Fatalf("checkFile() error = %v", err)
			}
			var got []string
			for _, f := range gotFindings {
				got = append(got, f.rule)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("rules = %v, want %v (findings: %v)", got, tc.want, gotFindings)
			}
		})
	}
}

func TestAllowCommentLeadingBlockAndLineDirective(t *testing.T) {
	src := strings.Join([]string{
		"package p",
		`import "os"`,
		"func f(p string) {",
		"\t/* boundarycheck:allow(openfile-flags) leading block */ _, _ = os.OpenFile(p, os.O_RDONLY, 0)",
		"\t_, _ = os.OpenFile(p, os.O_RDONLY, 0)",
		"\t/* boundarycheck:allow(openfile-flags) standalone block */",
		"\t_, _ = os.OpenFile(p, os.O_RDONLY, 0)",
		"//line other.go:9999",
		"\t_, _ = os.OpenFile(p, os.O_RDONLY, 0)",
		"}",
		"",
	}, "\n")
	gotFindings, err := checkFile("a.go", []byte(src), checkFS)
	if err != nil {
		t.Fatalf("checkFile() error = %v", err)
	}
	var got []string
	for _, f := range gotFindings {
		got = append(got, fmt.Sprintf("%d:%s", f.line, f.rule))
	}
	want := []string{"5:openfile-flags", "9:openfile-flags"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v (findings: %v)", got, want, gotFindings)
	}
}

func writeTestFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunFullAndDiff(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		writeTestFile(t, dir, rel, content)
	}

	write("cmd/worker/a.go", strings.Join([]string{
		"package worker",
		`import ("net/http"; "os"; "golang.org/x/sys/unix")`,
		"func f(p string) {",
		"\t_ = &http.Client{}",
		"\t_, _ = os.OpenFile(p, os.O_RDWR, 0)",
		"\t_ = unix.Unmount(p, unix.MNT_DETACH)",
		"}",
		"",
	}, "\n"))
	write("cmd/worker/a_test.go", "package worker\nimport \"net/http\"\nvar _ = &http.Client{}\n")
	write("cmd/worker/gen.pb.go", "package worker\nimport \"net/http\"\nvar _ = &http.Client{}\n")
	write("cmd/worker/zz_generated.deepcopy.go", "package worker\nimport \"net/http\"\nvar _ = &http.Client{}\n")
	write("cmd/other/b.go", "package other\nimport \"os\"\nfunc f(p string) { _, _ = os.OpenFile(p, os.O_RDWR, 0) }\n")
	write("cmd/other/untracked.go", "package other\nimport \"net/http\"\nvar _ = &http.Client{}\n")
	write("pkg/client/c.go", "package client\nimport \"net/http\"\nvar _ = &http.Client{}\n")
	write("cmd/worker/testdata/bad.go", "not valid go {{{\n")
	write("cmd/worker/_ignored/bad.go", "not valid go {{{\n")
	write("ext/hack/tools/t.go", "package tools\nimport \"net/http\"\nvar _ = &http.Client{}\n")
	write("ext/vendor/v/v.go", "package v\nimport \"net/http\"\nvar _ = &http.Client{}\n")
	write("ext/pkg/client/c.go", "package client\nimport \"net/http\"\nvar _ = &http.Client{}\n")
	write("_fork/extern/mod/m.go", "package mod\nimport \"net/http\"\nvar _ = &http.Client{}\n")
	write("_fork/extern/mod/_skip/bad.go", "not valid go {{{\n")

	// Full scan deduplicates overlapping cmd and cmd/worker, skips excluded
	// files and testdata/_-prefixed subdirs below configured roots (while still
	// scanning a configured _-prefixed root), and does not apply openfile-flags
	// to cmd/other.
	var stdout, stderr bytes.Buffer
	code, err := run([]string{"-http-dir", "cmd", "-http-dir", "pkg", "-http-dir", "ext", "-http-dir", "_fork/extern/mod", "-fs-dir", "cmd/worker"}, dir, nil, &stdout, &stderr)
	if err != nil {
		t.Fatalf("full run error = %v (stderr=%s)", err, stderr.String())
	}
	if code != 1 {
		t.Fatalf("full run code = %d, want 1 (stdout=%s)", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "8 issues (boundarycheck).") ||
		!strings.Contains(stdout.String(), "_fork/extern/mod/m.go:3:") {
		t.Fatalf("unexpected full output:\n%s", stdout.String())
	}
	if strings.Contains(stdout.String(), "cmd/other/b.go") {
		t.Fatalf("openfile-flags leaked outside -fs-dir:\n%s", stdout.String())
	}

	// Diff scan reports only changed line 5 of cmd/worker/a.go and the
	// untracked file, ignoring deleted files, excluded testdata, and
	// deletion-only hunks outside an AST node span.
	diff := strings.Join([]string{
		"diff --git a/cmd/worker/a.go b/cmd/worker/a.go",
		"--- a/cmd/worker/a.go",
		"+++ b/cmd/worker/a.go",
		"@@ -3,1 +3,0 @@",
		"-// removed before line 4",
		"@@ -5,1 +4,0 @@",
		"-// removed after single-line node on line 4",
		"@@ -6 +5 @@",
		"+\t_, _ = os.OpenFile(p, os.O_RDWR, 0)",
		"diff --git a/cmd/worker/gone.go b/cmd/worker/gone.go",
		"--- a/cmd/worker/gone.go",
		"+++ /dev/null",
		"@@ -1 +0,0 @@",
		"-package worker",
		"",
	}, "\n")
	stdout.Reset()
	stderr.Reset()
	code, err = run(
		[]string{"-http-dir", "cmd", "-fs-dir", "cmd/worker", "-diff-stdin", "-new-file", "cmd/other/untracked.go", "-new-file", "cmd/worker/testdata/bad.go"},
		dir, strings.NewReader(diff), &stdout, &stderr,
	)
	if err != nil {
		t.Fatalf("diff run error = %v (stderr=%s)", err, stderr.String())
	}
	if code != 1 {
		t.Fatalf("diff run code = %d, want 1", code)
	}
	got := stdout.String()
	if !strings.Contains(got, "cmd/worker/a.go:5:") ||
		strings.Contains(got, "cmd/worker/a.go:4:") ||
		strings.Contains(got, "cmd/worker/a.go:6:") ||
		!strings.Contains(got, "cmd/other/untracked.go:3:") ||
		!strings.Contains(got, "3 issues (boundarycheck).") {
		t.Fatalf("unexpected diff output:\n%s", got)
	}

	// Empty diff passes with exit code 0.
	stdout.Reset()
	stderr.Reset()
	code, err = run([]string{"-http-dir", "cmd", "-fs-dir", "cmd/worker", "-diff-stdin"}, dir, strings.NewReader(""), &stdout, &stderr)
	if err != nil || code != 0 {
		t.Fatalf("empty diff got code=%d err=%v stdout=%s", code, err, stdout.String())
	}

	// Paths escaping the root are rejected.
	stdout.Reset()
	stderr.Reset()
	code, _ = run([]string{"-fs-dir", "../outside"}, dir, nil, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("escaping path code = %d, want 2", code)
	}
	// Help flag exits 0.
	stdout.Reset()
	stderr.Reset()
	code, err = run([]string{"-h"}, dir, nil, &stdout, &stderr)
	if err != nil || code != 0 {
		t.Fatalf("-h got code=%d err=%v", code, err)
	}
}

func TestRunDiffRegressions(t *testing.T) {
	dir := t.TempDir()
	// 1-3: deleted CheckRedirect and edited flags on multiline OpenFile/Unmount.
	writeTestFile(t, dir, "cmd/w/ml.go", strings.Join([]string{
		"package w",
		`import ("net/http"; "os"; "time"; "golang.org/x/sys/unix")`,
		"func f(p string) {",
		"\t_ = &http.Client{",
		"\t\tTimeout: 5 * time.Second,",
		"\t}",
		"\t_, _ = os.OpenFile(",
		"\t\tp,",
		"\t\tos.O_RDONLY,",
		"\t\t0,",
		"\t)",
		"\t_ = unix.Unmount(",
		"\t\tp,",
		"\t\tunix.MNT_DETACH,",
		"\t)",
		"}",
		"",
	}, "\n"))
	// 4: pure rename and partial rename into -fs-dir, plus same-scope rename.
	writeTestFile(t, dir, "cmd/w/moved.go", "package w\nimport \"os\"\nfunc m(p string) { _, _ = os.OpenFile(p, os.O_RDONLY, 0) }\n")
	writeTestFile(t, dir, "cmd/w/partial.go", "package w\nimport \"os\"\n// edited\nfunc pm(p string) { _, _ = os.OpenFile(p, os.O_RDONLY, 0) }\n")
	writeTestFile(t, dir, "cmd/w/fromtest.go", "package w\nimport \"os\"\nfunc ft(p string) { _, _ = os.OpenFile(p, os.O_RDONLY, 0) }\n")
	writeTestFile(t, dir, "cmd/w/same.go", "package w\nimport \"os\"\nfunc s(p string) { _, _ = os.OpenFile(p, os.O_RDONLY, 0) }\n")
	// 5: space in filename (git appends trailing tab to +++ line).
	writeTestFile(t, dir, "cmd/w/has space.go", "package w\nimport \"net/http\"\nvar _ = &http.Client{}\n")
	// 6: C-quoted filename containing a double quote.
	writeTestFile(t, dir, `cmd/w/has"quote.go`, "package w\nimport \"net/http\"\nvar _ = &http.Client{}\n")
	// 7: //line directive must not hide an added line from -diff-stdin.
	writeTestFile(t, dir, "cmd/w/linedir.go", strings.Join([]string{
		"package w",
		`import "os"`,
		"//line other.go:9999",
		"func ld(p string) { _, _ = os.OpenFile(p, os.O_RDONLY, 0) }",
		"",
	}, "\n"))

	diff := strings.Join([]string{
		"diff --git a/cmd/w/ml.go b/cmd/w/ml.go",
		"--- a/cmd/w/ml.go",
		"+++ b/cmd/w/ml.go",
		"@@ -5 +4,0 @@",
		"-\t\tCheckRedirect: nr,",
		"@@ -10 +9 @@",
		"-\t\tos.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK,",
		"+\t\tos.O_RDONLY,",
		"@@ -15 +14 @@",
		"-\t\tunix.MNT_DETACH|unix.UMOUNT_NOFOLLOW,",
		"+\t\tunix.MNT_DETACH,",
		"diff --git a/cmd/other/moved.go b/cmd/w/moved.go",
		"similarity index 100%",
		"rename from cmd/other/moved.go",
		"rename to cmd/w/moved.go",
		"diff --git a/cmd/other/partial.go b/cmd/w/partial.go",
		"similarity index 80%",
		"rename from cmd/other/partial.go",
		"rename to cmd/w/partial.go",
		"--- a/cmd/other/partial.go",
		"+++ b/cmd/w/partial.go",
		"@@ -3 +3 @@",
		"-// old",
		"+// edited",
		"diff --git a/cmd/w/fromtest_test.go b/cmd/w/fromtest.go",
		"similarity index 100%",
		"rename from cmd/w/fromtest_test.go",
		"rename to cmd/w/fromtest.go",
		"diff --git a/cmd/w/old.go b/cmd/w/same.go",
		"similarity index 100%",
		"rename from cmd/w/old.go",
		"rename to cmd/w/same.go",
		"diff --git a/cmd/w/has space.go b/cmd/w/has space.go",
		"new file mode 100644",
		"--- /dev/null",
		"+++ b/cmd/w/has space.go\t",
		"@@ -0,0 +1,3 @@",
		"+package w",
		`+import "net/http"`,
		"+var _ = &http.Client{}",
		`diff --git "a/cmd/w/has\"quote.go" "b/cmd/w/has\"quote.go"`,
		"new file mode 100644",
		"--- /dev/null",
		`+++ "b/cmd/w/has\"quote.go"`,
		"@@ -0,0 +1,3 @@",
		"+package w",
		`+import "net/http"`,
		"+var _ = &http.Client{}",
		"diff --git a/cmd/w/linedir.go b/cmd/w/linedir.go",
		"--- a/cmd/w/linedir.go",
		"+++ b/cmd/w/linedir.go",
		"@@ -2,0 +3,2 @@",
		"+//line other.go:9999",
		"+func ld(p string) { _, _ = os.OpenFile(p, os.O_RDONLY, 0) }",
		"",
	}, "\n")

	var stdout, stderr bytes.Buffer
	code, err := run([]string{"-http-dir", "cmd", "-fs-dir", "cmd/w", "-diff-stdin"}, dir, strings.NewReader(diff), &stdout, &stderr)
	if err != nil {
		t.Fatalf("diff run error = %v (stderr=%s)", err, stderr.String())
	}
	if code != 1 {
		t.Fatalf("diff run code = %d, want 1 (stdout=%s)", code, stdout.String())
	}
	got := stdout.String()
	for _, want := range []string{
		"cmd/w/ml.go:4:",
		"cmd/w/ml.go:7:",
		"cmd/w/ml.go:12:",
		"cmd/w/moved.go:3:",
		"cmd/w/partial.go:4:",
		"cmd/w/fromtest.go:3:",
		"cmd/w/has space.go:3:",
		`cmd/w/has"quote.go:3:`,
		"cmd/w/linedir.go:4:",
		"11 issues (boundarycheck).",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in output:\n%s", want, got)
		}
	}
	if strings.Contains(got, "cmd/w/same.go") {
		t.Errorf("same-scope pure rename should not be flagged:\n%s", got)
	}

	// Malformed quoted paths and incomplete rename headers fail closed.
	for _, bad := range []string{
		"diff --git a/x b/x\n--- /dev/null\n+++ \"b/cmd/w/unterminated\n",
		"diff --git a/x b/x\n--- /dev/null\n+++ \"c/cmd/w/wrongprefix.go\"\n",
		"diff --git a/x b/x\nrename from cmd/other/a.go\n",
		"diff --git a/x b/x\nrename from \"cmd/other/bad\nrename to cmd/w/a.go\n",
	} {
		stdout.Reset()
		stderr.Reset()
		code, err = run([]string{"-http-dir", "cmd", "-fs-dir", "cmd/w", "-diff-stdin"}, dir, strings.NewReader(bad), &stdout, &stderr)
		if code != 2 || err == nil {
			t.Errorf("bad diff %q got code=%d err=%v, want code=2 and non-nil error", bad, code, err)
		}
	}
}

func TestParseUnifiedDiffLongLine(t *testing.T) {
	long := "+" + strings.Repeat("x", 128*1024)
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,0 +10,2 @@\n" + long + "\n+y\n"
	got, err := parseUnifiedDiff(strings.NewReader(diff))
	if err != nil {
		t.Fatalf("parseUnifiedDiff() error = %v", err)
	}
	want := []lineRange{{start: 10, end: 11}}
	if !slices.Equal(got.changed["a.go"], want) {
		t.Fatalf("got %v, want %v", got.changed["a.go"], want)
	}
}
