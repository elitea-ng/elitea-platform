package repos

// TestNoGuardrailOutcomeLiteralOutsideTheVocabulary — the guard of issue 2487
// (pattern of internal/nativeauth/hook_guard_test.go).
//
// The guardrail verdict outcomes once lived in five lists that disagreed: the
// SQL CHECK, the gateway writer, the notice reader, the scorecard and the
// evaluation figures. They now live in libs/go/guardrailoutcome. This test
// parses every non-test Go file of elitea-main (internal/, cmd/) and of the
// LLM gateway (a separate module, read from disk) and refuses:
//
//   - a SQL string literal that names gateway.guardrail_verdicts and spells an
//     outcome or an action as a quoted SQL value ('blocked'): the set must be
//     a bound parameter from the package;
//   - a Go string literal equal to error_open or error_closed anywhere (no
//     other vocabulary uses these words);
//   - a Go string literal equal to any other outcome (pass, flagged, warned,
//     masked, blocked) in a file that mentions guardrails. These words are
//     common, so files that never mention guardrails may use them for their
//     own vocabularies; a guardrail file that needs one for another meaning
//     names the constant in literalAllowlist with the reason.
//
// It refuses to pass vacuously: it must find the gateway's and Main's known
// guardrail files.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// literalAllowlist names "<module>/<file>:<constant or function>" whose
// literal equals an outcome but means something else, with the reason.
var literalAllowlist = map[string]string{
	// The notice kinds are the client-visible kinds of the notices
	// endpoint (v2.yaml RunNotice.kind); they share two words with the
	// outcomes and are mapped from them by noticeKind.
	"elitea-main/internal/api/v2/runevidence/notices.go:NoticeBlocked": "notice kind",
	"elitea-main/internal/api/v2/runevidence/notices.go:NoticeWarned":  "notice kind",
	// A status of an automatic workforce action, in a file that names the
	// guardrail-hit metric of the scorecard.
	"elitea-main/internal/domain/agentworkforce/policy.go:ActionFlagged": "workforce action status",
	// The keys of the evaluation figures (evidence.guardrail), which
	// count groups of outcomes.
	"elitea-main/internal/api/v2/evaluation/runtime_plane.go:figureBlocked": "figure key",
	"elitea-main/internal/api/v2/evaluation/runtime_plane.go:figureMasked":  "figure key",
	"elitea-main/internal/api/v2/evaluation/runtime_plane.go:figureWarned":  "figure key",
}

// knownGuardrailFiles must be found and read as guardrail files, so the
// guard cannot go blind.
var knownGuardrailFiles = []string{
	"elitea-llm-gateway/internal/guardrail/verdict.go",
	"elitea-llm-gateway/internal/requestlog/verdicts.go",
	"elitea-main/internal/infra/db/repos/guardrail_verdicts.go",
	"elitea-main/internal/infra/db/repos/agent_workforce_scorecard.go",
	"elitea-main/internal/api/v2/runevidence/notices.go",
}

var (
	guardrailMention = regexp.MustCompile(`(?i)guardrail`)
	verdictTable     = regexp.MustCompile(`(?i)\bguardrail_verdicts\b`)
)

func TestNoGuardrailOutcomeLiteralOutsideTheVocabulary(t *testing.T) {
	services := filepath.Join("..", "..", "..", "..", "..")
	outcomes := guardrailoutcome.Outcomes()
	quotedValues := slices.Concat(outcomes, guardrailoutcome.Actions())
	var problems []string
	seen := map[string]bool{}
	for _, root := range []string{
		"elitea-main/internal", "elitea-main/cmd",
		"elitea-llm-gateway/internal", "elitea-llm-gateway/cmd",
	} {
		err := filepath.WalkDir(filepath.Join(services, root), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
				strings.HasSuffix(path, ".gen.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(services, path)
			rel = filepath.ToSlash(rel)
			guardrailFile := guardrailMention.Match(src)
			if guardrailFile {
				seen[rel] = true
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
			if err != nil {
				return err
			}
			for _, lit := range stringLiterals(file) {
				value, uerr := strconv.Unquote(lit.lit.Value)
				if uerr != nil {
					continue
				}
				if verdictTable.MatchString(value) {
					for _, v := range quotedValues {
						if strings.Contains(value, "'"+v+"'") {
							problems = append(problems, rel+": SQL on guardrail_verdicts spells '"+v+"'")
						}
					}
				}
				if !slices.Contains(outcomes, value) {
					continue
				}
				distinct := value == guardrailoutcome.ErrorOpen || value == guardrailoutcome.ErrorClosed
				if !distinct && !guardrailFile {
					continue
				}
				if _, ok := literalAllowlist[rel+":"+lit.owner]; ok {
					continue
				}
				problems = append(problems, rel+":"+lit.owner+": literal "+strconv.Quote(value))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	if len(problems) > 0 {
		t.Fatalf("guardrail outcomes spelled outside libs/go/guardrailoutcome (issue 2487):\n  %s\n"+
			"Use the package's constants and subsets; a different meaning goes in literalAllowlist with the reason.",
			strings.Join(problems, "\n  "))
	}
	for _, file := range knownGuardrailFiles {
		if !seen[file] {
			t.Fatalf("the guard did not read %s as a guardrail file; the walk went blind", file)
		}
	}
}

type ownedLiteral struct {
	lit   *ast.BasicLit
	owner string
}

// stringLiterals answers every string literal of file with the name that
// owns it: the constant or variable it initialises, else the enclosing
// function, else the file level ("-").
func stringLiterals(file *ast.File) []ownedLiteral {
	var out []ownedLiteral
	collect := func(node ast.Node, owner string) {
		ast.Inspect(node, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				out = append(out, ownedLiteral{lit: lit, owner: owner})
			}
			return true
		})
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			collect(d, d.Name.Name)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, value := range vs.Values {
					owner := "-"
					if i < len(vs.Names) {
						owner = vs.Names[i].Name
					} else if len(vs.Names) > 0 {
						owner = vs.Names[0].Name
					}
					collect(value, owner)
				}
			}
		}
	}
	return out
}
