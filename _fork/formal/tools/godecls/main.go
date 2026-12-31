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

// FORK-ONLY(substrate-rl): Go declaration fingerprinter adapted from gke-labs/env-rl.

// Command godecls prints a SHA-256 token fingerprint for each top-level
// declaration of the Go files passed on the command line. Paths must be
// relative to the current working directory. Output is one JSON object mapping
// file path to declaration name to hex digest. Comments, blank lines, and
// indentation are excluded.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"strings"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "godecls: %v\n", err)
		os.Exit(1)
	}
}

func run(paths []string) (retErr error) {
	root, err := os.OpenRoot(".")
	if err != nil {
		return err
	}
	defer func() {
		retErr = errors.Join(retErr, root.Close())
	}()

	out := map[string]map[string]string{}
	for _, path := range paths {
		src, err := root.ReadFile(path)
		if err != nil {
			return err
		}
		out[path], err = fingerprints(path, src)
		if err != nil {
			return err
		}
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}

func fingerprints(path string, src []byte) (map[string]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	tokens := map[string][]string{}
	add := func(name, prefix string, from, to token.Pos) {
		if prefix != "" {
			tokens[name] = append(tokens[name], prefix)
		}
		tokens[name] = append(tokens[name], scan(src[fset.Position(from).Offset:fset.Position(to).Offset])...)
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) == 1 {
				name = receiver(d.Recv.List[0].Type) + "." + name
			}
			add(name, "", d.Pos(), d.End())
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			whole := !d.Lparen.IsValid() || (d.Tok == token.CONST && positional(d))
			for _, spec := range d.Specs {
				var names []*ast.Ident
				switch s := spec.(type) {
				case *ast.ValueSpec:
					names = s.Names
				case *ast.TypeSpec:
					names = []*ast.Ident{s.Name}
				}
				for _, n := range names {
					if whole {
						add(n.Name, "", d.Pos(), d.End())
					} else {
						add(n.Name, d.Tok.String(), spec.Pos(), spec.End())
					}
				}
			}
		}
	}
	out := make(map[string]string, len(tokens))
	for name, toks := range tokens {
		sum := sha256.Sum256([]byte(strings.Join(toks, "\n")))
		out[name] = hex.EncodeToString(sum[:])
	}
	return out, nil
}

func positional(d *ast.GenDecl) bool {
	found := false
	for _, spec := range d.Specs {
		s, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		if len(s.Values) == 0 {
			return true
		}
		for _, v := range s.Values {
			ast.Inspect(v, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "iota" {
					found = true
				}
				return !found
			})
		}
	}
	return found
}

func receiver(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		default:
			return "?"
		}
	}
}

func scan(src []byte) []string {
	fset := token.NewFileSet()
	var s scanner.Scanner
	s.Init(fset.AddFile("", fset.Base(), len(src)), src, nil, 0)
	var out []string
	for {
		_, tok, lit := s.Scan()
		switch {
		case tok == token.EOF:
			return out
		case tok == token.SEMICOLON:
			out = append(out, ";")
		case lit != "":
			out = append(out, lit)
		default:
			out = append(out, tok.String())
		}
	}
}
