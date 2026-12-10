/*
Copyright 2026 The Arcology Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package observability

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// TestLogLinesFollowTheStyle is the lint-style test from the plan: every string-literal log
// message in cmd/ and internal/ starts with a capital letter and has no final period. (Past tense
// and naming the object type are reviewed by hand; they cannot be checked mechanically.)
func TestLogLinesFollowTheStyle(t *testing.T) {
	root := filepath.Join("..", "..")
	checked := 0
	for _, dir := range []string{"cmd", "internal"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			f, perr := parser.ParseFile(fset, path, nil, 0)
			if perr != nil {
				t.Errorf("%s: %v", path, perr)
				return nil
			}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !isLogger(sel.X) {
					return true
				}
				idx := 0
				switch sel.Sel.Name {
				case "Info":
				case "Error":
					idx = 1 // Error(err, msg, ...)
				default:
					return true
				}
				if len(call.Args) <= idx {
					return true
				}
				lit, ok := call.Args[idx].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				msg, _ := strconv.Unquote(lit.Value)
				checked++
				pos := fset.Position(lit.Pos())
				if msg == "" || !unicode.IsUpper([]rune(msg)[0]) {
					t.Errorf("%s: log message %q must start with a capital letter", pos, msg)
				}
				if strings.HasSuffix(msg, ".") {
					t.Errorf("%s: log message %q must not end with a period", pos, msg)
				}
				return true
			})
			return nil
		})
	}
	if checked == 0 {
		t.Fatal("no log lines found; the lint is not looking at the right files")
	}
}

// isLogger matches identifiers named log or *Log (log, setupLog), which is how this repo names
// its loggers.
func isLogger(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && (id.Name == "log" || strings.HasSuffix(id.Name, "Log"))
}
