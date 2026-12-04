package audit

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// serviceRoot is services/elitea-main, seen from this package's directory.
var serviceRoot = filepath.Join("..", "..")

// sourceFile is one parsed non-test Go file of the service.
type sourceFile struct {
	// path is relative to services/elitea-main, with forward slashes.
	path string
	// dir is the package directory of path.
	dir  string
	file *ast.File
	// importsAudit is true when the file imports this package.
	importsAudit bool
}

const auditImportPath = "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"

// serviceSources parses every non-test, non-generated Go file under cmd/ and
// internal/ of services/elitea-main.
func serviceSources(t *testing.T) []sourceFile {
	t.Helper()
	var files []sourceFile
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(serviceRoot, dir), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
				strings.HasSuffix(path, ".gen.go") {
				return nil
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			relative, _ := filepath.Rel(serviceRoot, path)
			relative = filepath.ToSlash(relative)
			source := sourceFile{path: relative, dir: filepath.ToSlash(filepath.Dir(relative)), file: parsed}
			for _, spec := range parsed.Imports {
				if strings.Trim(spec.Path.Value, `"`) == auditImportPath {
					source.importsAudit = true
				}
			}
			files = append(files, source)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	if len(files) < 100 {
		t.Fatalf("found %d source files; the walk went blind", len(files))
	}
	return files
}

// inAuditPackage is true for this package's own files.
func (s sourceFile) inAuditPackage() bool { return s.dir == "internal/audit" }

// isAuditType reports an expression naming this package's type `name`:
// audit.<name> from outside, <name> from inside.
func (s sourceFile) isAuditType(expression ast.Expr, name string) bool {
	switch typed := expression.(type) {
	case *ast.SelectorExpr:
		ident, ok := typed.X.(*ast.Ident)
		return ok && s.importsAudit && ident.Name == "audit" && typed.Sel.Name == name
	case *ast.Ident:
		return s.inAuditPackage() && typed.Name == name
	}
	return false
}
