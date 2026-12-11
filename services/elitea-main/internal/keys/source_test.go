package keys_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Issue 2972: only this package reads APPLICATION_SECRET_KEY. Every other
// non-test Go file of the module is parsed and refused when it
//
//   - holds the string literal "APPLICATION_SECRET_KEY" at all (an
//     os.Getenv, an os.LookupEnv, an injected getenv or lookup: every way the
//     variable was read named it so), or
//   - passes keys.ApplicationSecretEnv to a call whose name reads the
//     environment (Getenv, LookupEnv, getenv, lookup, Lookup, Env).
//
// Messages that name the variable use keys.ApplicationSecretEnv, which the
// second rule allows outside an environment read.
func TestOnlyTheRegistryReadsTheApplicationSecret(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	self, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	readers := map[string]bool{"Getenv": true, "LookupEnv": true, "getenv": true, "lookup": true, "Lookup": true, "Env": true}
	scanned := 0
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path == self || entry.Name() == "testdata" || entry.Name() == "node_modules" ||
				(strings.HasPrefix(entry.Name(), ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, parseErr := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if parseErr != nil {
			return parseErr
		}
		scanned++
		rel, _ := filepath.Rel(root, path)
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					if value, err := strconv.Unquote(n.Value); err == nil && value == "APPLICATION_SECRET_KEY" {
						t.Errorf("%s: names APPLICATION_SECRET_KEY; take the key from internal/keys", rel)
					}
				}
			case *ast.CallExpr:
				name := ""
				switch fn := n.Fun.(type) {
				case *ast.Ident:
					name = fn.Name
				case *ast.SelectorExpr:
					name = fn.Sel.Name
				}
				if !readers[name] {
					return true
				}
				for _, arg := range n.Args {
					if selector, ok := arg.(*ast.SelectorExpr); ok && selector.Sel.Name == "ApplicationSecretEnv" {
						t.Errorf("%s: reads APPLICATION_SECRET_KEY through %s; take the key from internal/keys", rel, name)
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 500 {
		t.Fatalf("only %d files were scanned; the walk did not reach the module", scanned)
	}
}
