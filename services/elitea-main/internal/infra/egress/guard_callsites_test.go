package egress_test

// Every production guard of elitea-main names the surface its refusals are
// reported under (ADR-0058 E3.5a, issue 2373). A guard built by New has no
// surface, and the signal of its refusals would be dropped (a refusal
// without a surface derives no signal), so a silent gap: this test reads
// every production file of the service and fails on
//
//   - a call of egress.New or egress.NewWithResolver outside this package;
//   - a call of egress.NewForSurface, webhook.NewDestinationGuard or
//     webhook.NewDestinationGuardWithResolver whose surface is not one of the
//     egress.Surface constants (or, in the one function that forwards it, the
//     parameter named surface).

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
)

func TestEveryProductionGuardNamesItsSurface(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	constants := map[string]bool{}
	for _, s := range egress.Surfaces() {
		name, ok := surfaceConstants[s]
		if !ok {
			t.Fatalf("surface %q has no constant name in this test", s)
		}
		constants[name] = true
	}
	surfaceCalls := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".") && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		inEgress := filepath.Dir(path) == filepath.Join(root, "internal", "infra", "egress")
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			pkg, fn := callee(call)
			switch {
			case pkg == "egress" && (fn == "New" || fn == "NewWithResolver") && !inEgress:
				t.Errorf("%s: egress.%s builds a guard with no surface; use egress.NewForSurface", path, fn)
			case (pkg == "egress" && fn == "NewForSurface") ||
				(fn == "NewDestinationGuard" || fn == "NewDestinationGuardWithResolver") && (pkg == "webhook" || pkg == ""):
				surfaceCalls++
				if len(call.Args) == 0 || !namesASurface(call.Args[0], constants) {
					t.Errorf("%s: %s must name an egress.Surface constant", path, fn)
				}
			case inEgress && pkg == "" && fn == "NewForSurface":
				surfaceCalls++
				if len(call.Args) == 0 || !namesASurface(call.Args[0], constants) {
					t.Errorf("%s: NewForSurface must name a Surface constant", path)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The webhook, MCP OAuth, MCP, connection check, web push, audit export,
	// Code workspace, access notice, identity provider and the two action
	// constructors: a walk that finds far fewer read the wrong tree.
	if surfaceCalls < 12 {
		t.Fatalf("found %d guard constructions, want at least 12: the walk missed the service", surfaceCalls)
	}
}

func callee(call *ast.CallExpr) (pkg, fn string) {
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		if x, ok := f.X.(*ast.Ident); ok {
			return x.Name, f.Sel.Name
		}
	case *ast.Ident:
		return "", f.Name
	}
	return "", ""
}

func namesASurface(arg ast.Expr, constants map[string]bool) bool {
	switch a := arg.(type) {
	case *ast.SelectorExpr:
		x, ok := a.X.(*ast.Ident)
		return ok && x.Name == "egress" && constants[a.Sel.Name]
	case *ast.Ident:
		return constants[a.Name] || a.Name == "surface"
	}
	return false
}

// surfaceConstants names the constant of every surface; a surface added to
// Surfaces() without an entry here fails the test.
var surfaceConstants = map[egress.Surface]string{
	egress.SurfaceWebhook:           "SurfaceWebhook",
	egress.SurfaceMCPOAuth:          "SurfaceMCPOAuth",
	egress.SurfaceMCP:               "SurfaceMCP",
	egress.SurfaceToolkitCheck:      "SurfaceToolkitCheck",
	egress.SurfaceWebPush:           "SurfaceWebPush",
	egress.SurfaceAuditExport:       "SurfaceAuditExport",
	egress.SurfaceCodeWorkspace:     "SurfaceCodeWorkspace",
	egress.SurfaceGovernedMCP:       "SurfaceGovernedMCP",
	egress.SurfaceAccessNotice:      "SurfaceAccessNotice",
	egress.SurfaceIdentityProvider:  "SurfaceIdentityProvider",
	egress.SurfaceHTTPAction:        "SurfaceHTTPAction",
	egress.SurfaceDBAction:          "SurfaceDBAction",
	egress.SurfaceExternalCondition: "SurfaceExternalCondition",
	egress.SurfaceClientMetadata:    "SurfaceClientMetadata",
	egress.SurfaceObjectKeyRoot:     "SurfaceObjectKeyRoot",
}
