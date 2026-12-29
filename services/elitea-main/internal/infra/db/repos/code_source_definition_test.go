package repos

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	code "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/codesandbox"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/proto"
)

func TestCodeDefinitionSourceAdapterConsumesProtectedCapturedRoot(t *testing.T) {
	fixture := newOriginalCodeFixture(t)
	for _, name := range []string{"captured source", "missing protected reference", "editable source pin", "different actor", "missing row", "different node", "wrong thread", "wrong purpose", "changed captured bytes", "unregistered child"} {
		t.Run(name, func(t *testing.T) {
			access := fixture.access
			thread := fixture.visit.Thread
			node := fixture.visit.Node
			purpose := "code_recovery"
			rawScope := json.RawMessage("null")
			rows := []scriptedRow{{values: []any{fixture.source.CanonicalWire, []byte(fixture.source.PreRedemptionVersion)}}}
			if name == "missing row" {
				rows = nil
			}
			if name == "different actor" {
				access.actorID = objectids.UserIDFromTestNumber(987651)
			}
			if name == "different node" {
				node = "nonexistent"
			}
			if name == "wrong thread" {
				thread += "/made-up"
			}
			if name == "wrong purpose" {
				purpose = "execute"
			}
			if name == "changed captured bytes" {
				rows[0].values[1] = bytes.Replace([]byte(fixture.source.PreRedemptionVersion), []byte("python"), []byte("bash"), 1)
			}
			if name == "unregistered child" {
				rawScope = []byte(`{"scope_id":"` + strings.Repeat("a", 64) + `","revision":1,"digest_sha256":"` + strings.Repeat("b", 64) + `"}`)
				rows = nil
			}
			if name == "missing protected reference" || name == "editable source pin" {
				var input runtimev1.AgentExecutionInputV1
				if proto.Unmarshal(access.input, &input) != nil {
					t.Fatal("fixture protobuf")
				}
				var app map[string]json.RawMessage
				if json.Unmarshal(input.Application, &app) != nil {
					t.Fatal("fixture application")
				}
				if name == "missing protected reference" {
					delete(app, "source_definition")
				} else {
					ref := fixture.source.Reference
					ref.SourceDefinitionSHA256 = strings.Repeat("e", 64)
					app["source_definition"], _ = json.Marshal(ref)
				}
				input.Application, _ = json.Marshal(app)
				access.input, _ = proto.Marshal(&input)
			}
			tx := &scriptedExecutor{rowResults: rows}
			adapter, err := NewCodeDefinitionSourceAdapter(&ExecutionChildScopesRepository{})
			if err != nil {
				t.Fatal(err)
			}
			source, directKind, directNode, err := adapter.readOriginalCodeSource(t.Context(), tx, fixture.claim.ExecutionID, fixture.claim.Generation, access, rawScope, purpose, thread, node)
			if name == "captured source" {
				if err != nil || directKind != "" || directNode != "" || source.Reference != fixture.source.Reference || source.Instructions != fixture.source.Instructions || source.Reference.SourceDefinitionSHA256 == code.Digest([]byte(source.Instructions)) {
					t.Fatal("capture identity was replaced by runtime/YAML hash", source, directKind, directNode, err)
				}
				return
			}
			if err == nil || source.Reference != (scope.SourceReference{}) {
				t.Fatal("invalid source/member authority admitted", source, err)
			}
		})
	}
}

func TestReadOriginalCodeSourcePreservesTransientRegisteredScopeError(t *testing.T) {
	fixture := newOriginalCodeFixture(t)
	rawScope := json.RawMessage(`{"scope_id":"` + strings.Repeat("a", 64) + `","revision":1,"digest_sha256":"` + strings.Repeat("b", 64) + `"}`)

	registry := &ExecutionChildScopesRepository{
		purposes: map[scope.Purpose]bool{scope.CodeRecovery: true},
	}
	adapter, err := NewCodeDefinitionSourceAdapter(registry)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Transient DB error (SQLSTATE 40P01) while reading the registered scope
	//    must propagate as scope.ErrUnavailable (never collapsed into code.ErrRejected).
	txTransient := &scriptedExecutor{
		rowResults: []scriptedRow{
			{values: []any{fixture.source.CanonicalWire, []byte(fixture.source.PreRedemptionVersion)}},
			{err: &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}},
		},
	}
	_, _, _, err = adapter.readOriginalCodeSource(t.Context(), txTransient, fixture.claim.ExecutionID, fixture.claim.Generation, fixture.access, rawScope, "code_recovery", fixture.visit.Thread, fixture.visit.Node)
	if !errors.Is(err, scope.ErrUnavailable) {
		t.Fatalf("transient registered-scope DB error got %v, want scope.ErrUnavailable", err)
	}
	if errors.Is(err, code.ErrRejected) {
		t.Fatalf("transient registered-scope DB error was collapsed into code.ErrRejected: %v", err)
	}

	// 2. Genuine missing scope row (pgx.ErrNoRows -> scope.ErrDenied) maps to code.ErrRejected.
	txDenied := &scriptedExecutor{
		rowResults: []scriptedRow{
			{values: []any{fixture.source.CanonicalWire, []byte(fixture.source.PreRedemptionVersion)}},
			{err: pgx.ErrNoRows},
		},
	}
	_, _, _, err = adapter.readOriginalCodeSource(t.Context(), txDenied, fixture.claim.ExecutionID, fixture.claim.Generation, fixture.access, rawScope, "code_recovery", fixture.visit.Thread, fixture.visit.Node)
	if !errors.Is(err, code.ErrRejected) {
		t.Fatalf("missing registered-scope row got %v, want code.ErrRejected", err)
	}
}
