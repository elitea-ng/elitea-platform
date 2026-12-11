package authsvc

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The platform never signs a stored token row again (issue 2961). The only
// function that makes a legacy-format bearer is SignBaselinePAT, the test
// fixture of the legacy reader. This test parses every non-test Go file of
// the module and fails when one of them refers to it: a production caller
// would bring back a path where a read of auth_core__token and the signing
// key give a working credential.
func TestSignBaselinePATIsReferencedOnlyFromTests(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root %s has no go.mod: %v", root, err)
	}
	definition := filepath.Join(root, "internal", "infra", "authsvc", "legacy_pat_fixture.go")
	fset := token.NewFileSet()
	scanned := 0
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			switch entry.Name() {
			case "testdata", "node_modules", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if parseErr != nil {
			return parseErr
		}
		scanned++
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.FuncDecl:
				if n.Name.Name == "SignBaselinePAT" && path == definition && n.Recv == nil {
					// The definition itself; its body is inspected below.
					ast.Inspect(n.Body, func(inner ast.Node) bool {
						if ident, ok := inner.(*ast.Ident); ok && ident.Name == "SignBaselinePAT" {
							t.Errorf("%s: SignBaselinePAT calls itself", fset.Position(ident.Pos()))
						}
						return true
					})
					return false
				}
			case *ast.Ident:
				if n.Name == "SignBaselinePAT" {
					t.Errorf("%s: a non-test file refers to SignBaselinePAT; the platform must not sign a stored token row",
						fset.Position(n.Pos()))
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 100 {
		t.Fatalf("scanned %d non-test files; the walk did not reach the module", scanned)
	}
}
