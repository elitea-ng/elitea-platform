package guardrail

// TestNoGuardrailOutcomeLiteralOutsideTheVocabulary — the gateway half of
// the guard of issue 2487 (elitea-main runs the same guard over its own
// sources: internal/infra/db/repos/guardrail_outcome_guard_test.go). It runs
// in this module's CI (ci-gateway.yml), so a gateway-only change is checked.
//
// Every non-test Go file of the gateway (internal/, cmd/) is parsed, and it
// refuses:
//
//   - a SQL string literal that names gateway.guardrail_verdicts and spells
//     an outcome or an action as a quoted SQL value;
//   - a Go string literal equal to error_open or error_closed anywhere;
//   - a Go string literal equal to any other outcome in a file that mentions
//     guardrails.
//
// The values live in libs/go/guardrailoutcome; this package aliases them.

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

// knownGuardrailFiles must be read as guardrail files, so the walk cannot
// go blind.
var knownGuardrailFiles = []string{"internal/guardrail/verdict.go", "internal/requestlog/verdicts.go"}

func TestNoGuardrailOutcomeLiteralOutsideTheVocabulary(t *testing.T) {
	module := filepath.Join("..", "..")
	mention := regexp.MustCompile(`(?i)guardrail`)
	table := regexp.MustCompile(`(?i)\bguardrail_verdicts\b`)
	outcomes := guardrailoutcome.Outcomes()
	quoted := slices.Concat(outcomes, guardrailoutcome.Actions())
	var problems []string
	seen := map[string]bool{}
	for _, root := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(module, root), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(module, path)
			rel = filepath.ToSlash(rel)
			guardrailFile := mention.Match(src)
			seen[rel] = guardrailFile
			file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				if table.MatchString(value) {
					for _, v := range quoted {
						if strings.Contains(value, "'"+v+"'") {
							problems = append(problems, rel+": SQL on guardrail_verdicts spells '"+v+"'")
						}
					}
				}
				distinct := value == guardrailoutcome.ErrorOpen || value == guardrailoutcome.ErrorClosed
				if slices.Contains(outcomes, value) && (distinct || guardrailFile) {
					problems = append(problems, rel+": literal "+strconv.Quote(value))
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	if len(problems) > 0 {
		t.Fatalf("guardrail outcomes spelled outside libs/go/guardrailoutcome (issue 2487):\n  %s",
			strings.Join(problems, "\n  "))
	}
	for _, f := range knownGuardrailFiles {
		if !seen[f] {
			t.Fatalf("the guard did not read %s as a guardrail file; the walk went blind", f)
		}
	}
}
