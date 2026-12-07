package repos

// Every writer that ends a suspension signals the end (ADR-0058 E3.7c,
// resource.suspended phase end): a function of the module that stamps
// execution_suspensions.resumed_at must call signalSuspensionEnd or
// signalSuspensionEnds in the same function, and the writers are the ones
// listed here, so a new writer fails this test until it is reviewed.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// suspensionResumeWriters are the functions that stamp resumed_at, as
// file:function.
var suspensionResumeWriters = []string{
	"agent_lifecycle.go:applyTierCadence",
	"agent_lifecycle.go:finalize",
	"agent_recertification.go:releaseSuspensions",
	"agent_workforce_ladder.go:resumeDismissalSuspension",
	"agent_workforce_ladder.go:resumeSuspensionByID",
	"execution_suspensions.go:ResumeSuspension",
}

func TestEverySuspensionResumeWriterSignalsTheEnd(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	var found []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			stamps, signals := false, false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BasicLit:
					if n.Kind == token.STRING && strings.Contains(n.Value, "execution_suspensions") &&
						strings.Contains(n.Value, "SET resumed_at") {
						stamps = true
					}
				case *ast.CallExpr:
					if id, ok := n.Fun.(*ast.Ident); ok && (id.Name == "signalSuspensionEnd" || id.Name == "signalSuspensionEnds") {
						signals = true
					}
				}
				return true
			})
			if !stamps {
				continue
			}
			name := filepath.Base(path) + ":" + fn.Name.Name
			found = append(found, name)
			if !signals {
				t.Errorf("%s stamps resumed_at but does not signal the end (call signalSuspensionEnd or signalSuspensionEnds in its transaction)", name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(found)
	if !slices.Equal(found, suspensionResumeWriters) {
		t.Fatalf("suspension resume writers = %v, want %v: review a new writer and list it", found, suspensionResumeWriters)
	}
}
