package agentexecution

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
)

// The first message of a chat was refused as "not supported" when the source
// store failed (#4491). Only a denial of the store is a refusal, and it has a
// code; a failure stays a failure and keeps its cause.
func TestOriginalSourceCaptureKeepsARefusalAndAStoreFailureApart(t *testing.T) {
	cause := errors.New("store failed")
	captures := map[string]func(*CurrentApplicationStartService) error{
		"chat without an agent": func(service *CurrentApplicationStartService) error {
			return service.captureAdhocSource(t.Context(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), &CurrentAdhocTarget{}, []byte(`{"tools":[]}`))
		},
		"chat with an agent": func(service *CurrentApplicationStartService) error {
			target := rootSourceTarget()
			return service.captureApplicationSource(t.Context(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), &target)
		},
	}
	for name, capture := range captures {
		t.Run(name, func(t *testing.T) {
			run := func(storeErr error) error {
				return capture((&CurrentApplicationStartService{}).WithOriginalSourceDefinitions(&originalSourceOwnerFixture{err: storeErr}))
			}
			if err := run(nil); err != nil {
				t.Fatal(err)
			}
			if err := run(scope.ErrDenied); !errors.Is(err, ErrUnsupportedCurrentAgentStart) ||
				!slices.Equal(UnsupportedRefusalCodes(err), []StartRefusal{RefusalSourceRefused}) {
				t.Fatalf("denied: %v, codes %v", err, UnsupportedRefusalCodes(err))
			}
			for _, failure := range []error{errors.Join(scope.ErrUnavailable, cause), context.Canceled} {
				if err := run(failure); errors.Is(err, ErrUnsupportedCurrentAgentStart) || !errors.Is(err, failure) {
					t.Fatalf("store failure %v became %v", failure, err)
				}
			}
		})
	}
}

// Every refusal on the start path of a chat names its condition (#4491): a
// bare sentinel in one of these places is a refusal the log cannot explain.
// The continue and regenerate paths are not in the list.
func TestNoStartPathRefusalIsWithoutACode(t *testing.T) {
	repos := filepath.Join("..", "..", "infra", "db", "repos")
	whole := []string{
		"adhoc.go", "db_action_snapshot.go", "instruction_snapshots.go", "model_context_limits.go",
		"original_source.go", "project_skills.go", "reasoning.go", "skills.go", "start.go",
		"subagent_models.go", "summary_model.go", filepath.Join(repos, "human_message.go"),
	}
	functions := map[string][]string{
		filepath.Join(repos, "agent_start.go"): {
			"ResolveCurrentApplication", "ResolveCurrentAdhoc", "resolveCatalogueApplicationSourceAndRuntime",
		},
		filepath.Join(repos, "agent_execution_jobs.go"): {
			"materializeAgentAdmission", "insertCurrentApplicationTurn", "insertCurrentAdhocTurn",
		},
	}
	for _, file := range whole {
		functions[file] = nil
	}
	for file, names := range functions {
		set := token.NewFileSet()
		parsed, err := parser.ParseFile(set, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || names != nil && !slices.Contains(names, function.Name.Name) {
				continue
			}
			seen++
			ast.Inspect(function, func(node ast.Node) bool {
				returned, ok := node.(*ast.ReturnStmt)
				if !ok {
					return true
				}
				for _, result := range returned.Results {
					if selector, ok := result.(*ast.SelectorExpr); ok {
						result = selector.Sel
					}
					if name, ok := result.(*ast.Ident); ok && name.Name == "ErrUnsupportedCurrentAgentStart" {
						t.Errorf("%s: give this refusal a code (UnsupportedStartRefused)", set.Position(returned.Pos()))
					}
				}
				return true
			})
		}
		if seen == 0 || names != nil && seen != len(names) {
			t.Errorf("%s: read %d functions, want %v; correct this test's list", file, seen, names)
		}
	}
}
