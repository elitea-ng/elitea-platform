package encstore_test

// ADR-0063 verification: "every logical bucket and platform scope written in
// code is classified, and unknown names are encrypted". The test reads the Go
// sources of elitea-main for every call that makes an object or bucket reference
// with a name that the source spells out (a literal, or a constant of the same
// package or of another one), and fails for a name that is not on the list in
// policy.go. A name that is a variable (the bucket of a person) is encrypted by
// default and is not looked at.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore"
)

// bucketArgument is the index of the bucket among the arguments of a call that
// makes a reference, and whether the reference is platform scoped.
var bucketArgument = map[string]struct {
	index    int
	platform bool
}{
	"NewObjectRef":         {1, false},
	"NewBucketRef":         {1, false},
	"NewPlatformObjectRef": {0, true},
	"NewPlatformBucketRef": {0, true},
}

type namedUse struct {
	name     string
	platform bool
	where    string
}

func TestEveryBucketInTheCodeIsOnTheList(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	fset := token.NewFileSet()
	type parsed struct {
		path string
		file *ast.File
	}
	var files []parsed
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); name == "testdata" || name == "node_modules" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files = append(files, parsed{path, file})
		return nil
	})
	require.NoError(t, err)

	// String constants: by directory and name, and by package name and name.
	byDir := map[string]map[string]string{}
	byPackage := map[string]string{}
	for _, f := range files {
		for _, decl := range f.file.Decls {
			general, ok := decl.(*ast.GenDecl)
			if !ok || general.Tok != token.CONST {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range value.Names {
					if i >= len(value.Values) {
						continue
					}
					literal, ok := value.Values[i].(*ast.BasicLit)
					if !ok || literal.Kind != token.STRING {
						continue
					}
					text, err := strconv.Unquote(literal.Value)
					if err != nil {
						continue
					}
					dir := filepath.Dir(f.path)
					if byDir[dir] == nil {
						byDir[dir] = map[string]string{}
					}
					byDir[dir][name.Name] = text
					byPackage[f.file.Name.Name+"."+name.Name] = text
				}
			}
		}
	}

	var uses []namedUse
	for _, f := range files {
		dir := filepath.Dir(f.path)
		ast.Inspect(f.file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			var function string
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				function = fun.Sel.Name
			case *ast.Ident:
				function = fun.Name
			}
			spec, ok := bucketArgument[function]
			if !ok || len(call.Args) <= spec.index {
				return true
			}
			var name string
			switch arg := call.Args[spec.index].(type) {
			case *ast.BasicLit:
				if arg.Kind == token.STRING {
					name, _ = strconv.Unquote(arg.Value)
				}
			case *ast.Ident:
				name = byDir[dir][arg.Name]
			case *ast.SelectorExpr:
				if pkg, ok := arg.X.(*ast.Ident); ok {
					name = byPackage[pkg.Name+"."+arg.Sel.Name]
				}
			}
			if name != "" {
				uses = append(uses, namedUse{name, spec.platform, fset.Position(call.Pos()).String()})
			}
			return true
		})
	}

	project, platform := encstore.Rules()
	var missing []string
	known := map[string]bool{}
	for _, use := range uses {
		list := project
		if use.platform {
			list = platform
		}
		known[use.name] = true
		if _, ok := list[use.name]; !ok && (use.platform || !encstore.PlatformOnlyBucket(use.name)) {
			missing = append(missing, use.name+" ("+use.where+")")
		}
	}
	sort.Strings(missing)
	require.Empty(t, missing, "a bucket or scope that the code names is not on the list in policy.go: put it there, as encrypted, public, cache or deferred, and say why")
	// A scan that finds nothing proves nothing.
	for _, name := range []string{"code-debug", "icons", "avatars", "agent-media", "skill-files", "run-evidence", "code-platform-private", "sandbox-dependencies", "branding", "project-backups", "reports"} {
		require.True(t, known[name], "the scan did not see %q: it no longer reads the code that it is meant to read", name)
	}
}
