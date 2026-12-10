package browserauth

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The packages whose code emits sign-in failure signals, relative to this
// package's directory.
var signInSignalProducers = []string{".", "../../api/browserauth", "../../api/v2/auth"}

// TestTheSignInReasonSetIsClosed fails when a reason outside the closed set
// can be emitted: every constant of type SignInFailureReason is in the set,
// the set holds nothing else, and no producer converts other text into a
// reason (a new branch must use a constant of the set).
func TestTheSignInReasonSetIsClosed(t *testing.T) {
	declared := map[string]bool{}
	for _, dir := range signInSignalProducers {
		for _, file := range goFiles(t, dir) {
			ast.Inspect(file.node, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.ValueSpec:
					if typeName(n.Type) != "SignInFailureReason" {
						return true
					}
					for index, name := range n.Names {
						if file.dir != "." {
							t.Errorf("%s declares reason %s outside the closed set's package", file.path, name.Name)
						}
						if index < len(n.Values) {
							if literal, ok := n.Values[index].(*ast.BasicLit); ok {
								declared[strings.Trim(literal.Value, `"`)] = true
							}
						}
					}
				case *ast.CallExpr:
					if typeName(n.Fun) == "SignInFailureReason" && len(n.Args) == 1 {
						t.Errorf("%s:%d converts a value to SignInFailureReason: use a constant of the closed set",
							file.path, file.fset.Position(n.Pos()).Line)
					}
				}
				return true
			})
		}
	}
	set := map[string]bool{}
	for _, reason := range SignInFailureReasons() {
		if set[string(reason)] {
			t.Errorf("reason %q is listed twice", reason)
		}
		set[string(reason)] = true
		if !reason.Valid() {
			t.Errorf("reason %q is not Valid", reason)
		}
	}
	for reason := range declared {
		if !set[reason] {
			t.Errorf("reason %q is declared but not in SignInFailureReasons", reason)
		}
	}
	for reason := range set {
		if !declared[reason] {
			t.Errorf("reason %q is in the set but not declared as a constant", reason)
		}
	}
	if SignInFailureReason("free text").Valid() || SignInFailureReason("").Valid() {
		t.Error("a reason outside the set is Valid")
	}
}

type parsedFile struct {
	dir, path string
	fset      *token.FileSet
	node      *ast.File
}

func goFiles(t *testing.T, dir string) []parsedFile {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []parsedFile
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		fset := token.NewFileSet()
		node, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, parsedFile{dir: dir, path: path, fset: fset, node: node})
	}
	if len(files) == 0 {
		t.Fatalf("no Go files in %s", dir)
	}
	return files
}

// typeName is the name an expression refers to: X or pkg.X.
func typeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

func TestPlanesOfTheLimiterStages(t *testing.T) {
	for stage, want := range map[BrowserAttemptStage]SignInPlane{
		BrowserAttemptFormBegin: SignInPlaneForm, BrowserAttemptFormCredential: SignInPlaneForm,
		BrowserAttemptOIDCBegin: SignInPlaneOIDC, BrowserAttemptOIDCCallback: SignInPlaneOIDC,
		BrowserAttemptSAMLBegin: SignInPlaneSAML, BrowserAttemptSAMLACS: SignInPlaneSAML,
		BrowserAttemptSealedCredential: SignInPlaneSealed,
	} {
		if got := PlaneOf(stage); got != want {
			t.Errorf("PlaneOf(%q) = %q, want %q", stage, got, want)
		}
	}
}

// The verifier names the configured account of a known login with a wrong
// password, and nobody for an unknown login or a malformed submission.
func TestTheFormVerifierNamesOnlyAConfiguredAccount(t *testing.T) {
	provider, err := NewFormProvider([]byte(`{"users":[
		{"login":"admin","password":"secret","attributes":{"email":"admin@example.test"}},
		{"login":"nomail","password":"secret-2"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	verification := formVerification("origin-session")
	for name, testCase := range map[string]struct {
		login, password string
		want            SignInFailure
	}{
		"wrong password for a known login": {"admin", "wrong", SignInFailure{Reason: SignInBadCredentials, AccountIdentifier: "admin@example.test"}},
		"unknown login":                    {"stranger", "secret", SignInFailure{Reason: SignInBadCredentials}},
		"known password, unknown login":    {"admin2", "secret", SignInFailure{Reason: SignInBadCredentials}},
		"malformed login":                  {"", "secret", SignInFailure{Reason: SignInBadCredentials}},
		"misconfigured user, right secret": {"nomail", "secret-2", SignInFailure{Reason: SignInFormUserMisconfigured}},
		"misconfigured user, wrong secret": {"nomail", "wrong", SignInFailure{Reason: SignInBadCredentials}},
	} {
		t.Run(name, func(t *testing.T) {
			verifier := provider.AssertionVerifier(FormSubmission{Login: testCase.login, Password: testCase.password})
			if _, err := verifier.Verify(context.Background(), verification); err == nil {
				t.Fatal("Verify accepted")
			}
			if got := verifier.VerifyFailure(); got != testCase.want {
				t.Fatalf("VerifyFailure = %+v, want %+v", got, testCase.want)
			}
		})
	}
	if !slices.Contains(SignInFailureReasons(), SignInBadCredentials) {
		t.Fatal("bad_credentials is not in the set")
	}
}
