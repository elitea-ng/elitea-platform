package browsersession

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The session identifier is the credential (issue 2962): it must never reach
// a log. This gate reads every non-test file of the packages that hold one
// and refuses a log call (slog or a *slog.Logger method) whose arguments name
// it: the identifier and cookie variables these files use, a Session's ID
// field, or a call that produces the identifier or its hash. The session
// reference (session_ref) is how a log names a session.
func TestNoLogCallNamesASessionIdentifier(t *testing.T) {
	dirs := []string{
		".",
		"../../api/v2/auth",
		"../../api/adminui",
		"../../api/middleware",
	}
	forbiddenNames := map[string]bool{
		"id": true, "cookieValue": true, "sessionID": true, "sessionCookie": true,
		"value": true, "renewed": true, "replaced": true,
	}
	forbiddenCalls := map[string]bool{"IDHash": true, "CookieValue": true, "ParseCookieValue": true, "NewID": true}
	logMethods := map[string]bool{
		"Debug": true, "Info": true, "Warn": true, "Error": true,
		"DebugContext": true, "InfoContext": true, "WarnContext": true, "ErrorContext": true, "Log": true,
	}
	files := 0
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			path := filepath.Join(dir, name)
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			files++
			ast.Inspect(file, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !logMethods[selector.Sel.Name] {
					return true
				}
				for _, argument := range call.Args {
					ast.Inspect(argument, func(inner ast.Node) bool {
						switch value := inner.(type) {
						case *ast.Ident:
							if forbiddenNames[value.Name] {
								t.Errorf("%s: a log call names %q, a session identifier", path, value.Name)
							}
						case *ast.SelectorExpr:
							if value.Sel.Name == "ID" || value.Sel.Name == "OldID" || value.Sel.Name == "NewID" {
								t.Errorf("%s: a log call names .%s, a session identifier", path, value.Sel.Name)
							}
						case *ast.CallExpr:
							if fun, ok := value.Fun.(*ast.Ident); ok && forbiddenCalls[fun.Name] {
								t.Errorf("%s: a log call names %s(...)", path, fun.Name)
							}
						}
						return true
					})
				}
				return true
			})
		}
	}
	if files < 20 {
		t.Fatalf("the gate read %d files; a moved package would make it vacuous", files)
	}
}
