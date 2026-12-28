package toolkits

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type dynamicMCPTypeSchemas struct{}

func (dynamicMCPTypeSchemas) ListToolkitTypeSchemas(context.Context) (map[string]map[string]any, error) {
	return map[string]map[string]any{
		"mcp_ado": {
			"properties": map[string]any{
				"api_token": map[string]any{
					"type": "string", "secret": true, "format": "password",
				},
				"org_name": map[string]any{"type": "string"},
			},
		},
	}, nil
}

type toolkitSecretSealerStub struct{}

func (toolkitSecretSealerStub) SealProjectHiddenSecrets(context.Context, pgx.Tx, objectids.ProjectID, []configurationapp.HiddenSecretMutation) error {
	return nil
}

func TestDynamicMCPSecretExtractionKeepsPlaintextOutOfSettings(t *testing.T) {
	handler := &Handler{
		pool:               &pgxpool.Pool{},
		dynamicTypeSchemas: dynamicMCPTypeSchemas{},
		secretSealer:       toolkitSecretSealerStub{},
	}
	sealed, mutations, failure := handler.sealToolkitSettings(
		context.Background(),
		"mcp_ado",
		map[string]any{"api_token": "project-token", "org_name": "engineering"},
	)
	if failure != nil || len(mutations) != 1 {
		t.Fatalf("failure=%+v mutations=%d", failure, len(mutations))
	}
	if sealed["api_token"] == "project-token" || mutations[0].Value != "project-token" {
		t.Fatal("plaintext was not moved into the vault mutation")
	}
	if sealed["org_name"] != "engineering" {
		t.Fatal("non-secret parameter changed")
	}
}

func TestDynamicMCPSecretExtractionFailsClosedWithoutVault(t *testing.T) {
	handler := &Handler{dynamicTypeSchemas: dynamicMCPTypeSchemas{}}
	_, mutations, failure := handler.sealToolkitSettings(
		context.Background(), "mcp_ado", map[string]any{"api_token": "project-token"})
	if failure == nil || failure.status != 503 || mutations != nil {
		t.Fatalf("failure=%+v mutations=%v", failure, mutations)
	}
}

// sealingHandler is a handler with a vault and no catalogue beyond the
// hand-written types and the Remote MCP projection (NewHandlerWithRepo).
func sealingHandler() *Handler {
	handler := NewHandlerWithRepo(nil, WithSecretSealer(toolkitSecretSealerStub{}))
	handler.pool = &pgxpool.Pool{}
	return handler
}

// #2964: a type this deployment does not describe is refused. There is no
// store-verbatim path left.
func TestAnUncataloguedToolkitTypeIsRefused(t *testing.T) {
	t.Parallel()
	for _, settings := range []map[string]any{nil, {}, {"api_token": "project-token"}} {
		_, mutations, failure := sealingHandler().sealToolkitSettings(
			context.Background(), "not_a_toolkit_type", settings)
		if failure == nil || failure.status != 400 || failure.message != errUnknownToolkitType {
			t.Fatalf("settings %v: failure=%+v", settings, failure)
		}
		if mutations != nil {
			t.Fatal("a refused write produced vault mutations")
		}
	}
}

// A catalogued type is sealed as today: the dynamic type's secret field goes
// to the vault (above), and so does a built-in type's `secret: true` field,
// the fields the claim-time resolver reads back from the vault.
func TestACataloguedBuiltInSecretFieldIsSealed(t *testing.T) {
	t.Parallel()
	handler := sealingHandler()
	handler.catalogue = secretCatalogue{}
	sealed, mutations, failure := handler.sealToolkitSettings(
		context.Background(), "kubernetes",
		map[string]any{"url": "https://k8s.example.test", "token": "cluster-token"})
	if failure != nil {
		t.Fatalf("failure=%+v", failure)
	}
	if len(mutations) != 1 || mutations[0].Value != "cluster-token" {
		t.Fatalf("mutations=%d", len(mutations))
	}
	if sealed["token"] == "cluster-token" || sealed["url"] != "https://k8s.example.test" {
		t.Fatalf("sealed=%v", sealed)
	}
}

// secretCatalogue is a one-type SDK catalogue whose `token` is secret.
type secretCatalogue struct{}

func (secretCatalogue) ToolkitTypes() []string { return []string{"kubernetes"} }

func (secretCatalogue) ToolkitCatalogueEntry(toolkitType string) (map[string]any, map[string]any, bool, error) {
	if toolkitType != "kubernetes" {
		return nil, nil, false, nil
	}
	return map[string]any{"properties": map[string]any{
		"url":   map[string]any{"type": "string"},
		"token": map[string]any{"type": "string", "secret": true, "format": "password"},
	}}, map[string]any{"label": "Kubernetes"}, true, nil
}

func (secretCatalogue) ToolkitImportKey(string) (string, bool) { return "", true }

// A catalogued type with no secret value is stored unchanged, with no vault.
func TestACataloguedTypeWithoutSecretsNeedsNoVault(t *testing.T) {
	t.Parallel()
	handler := NewHandlerWithRepo(nil)
	settings := map[string]any{"repository": "org/repo", "github_configuration": map[string]any{"elitea_title": "gh"}}
	sealed, mutations, failure := handler.sealToolkitSettings(context.Background(), "github", settings)
	if failure != nil || len(mutations) != 0 || sealed["repository"] != "org/repo" {
		t.Fatalf("failure=%+v mutations=%d sealed=%v", failure, len(mutations), sealed)
	}
}

// An undeclared field with a credential-shaped name and value is refused,
// and the refusal names the field. An undeclared ordinary field is kept.
func TestAnUndeclaredPlaintextCredentialIsRefusedNamingTheField(t *testing.T) {
	t.Parallel()
	handler := sealingHandler()
	_, _, failure := handler.sealToolkitSettings(context.Background(), "github", map[string]any{
		"repository": "org/repo",
		"extra":      map[string]any{"api_token": "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"},
	})
	if failure == nil || failure.status != 400 || failure.field != "extra.api_token" {
		t.Fatalf("failure=%+v", failure)
	}
	sealed, _, failure := handler.sealToolkitSettings(context.Background(), "github", map[string]any{
		"repository": "org/repo", "notes": "kept",
	})
	if failure != nil || sealed["notes"] != "kept" {
		t.Fatalf("failure=%+v sealed=%v", failure, sealed)
	}
}

// A dynamic catalogue that cannot be read fails closed: nothing is stored
// unjudged.
func TestAnUnreadableDynamicCatalogueFailsClosed(t *testing.T) {
	t.Parallel()
	handler := sealingHandler()
	handler.dynamicTypeSchemas = failingTypeSchemas{}
	_, _, failure := handler.sealToolkitSettings(context.Background(), "github", map[string]any{"repository": "o/r"})
	if failure == nil || failure.status != 503 {
		t.Fatalf("failure=%+v", failure)
	}
}

type failingTypeSchemas struct{}

func (failingTypeSchemas) ListToolkitTypeSchemas(context.Context) (map[string]map[string]any, error) {
	return nil, context.DeadlineExceeded
}

// Review: a projection source that cannot be read does not stop the write of
// a type the built-in catalogue already describes; for a type only a
// projection would describe, the write still fails closed.
func TestAnUnreadableProjectionOnlyBlocksTypesItAloneDescribes(t *testing.T) {
	t.Parallel()
	handler := sealingHandler()
	handler.projections = []ToolkitTypeProjection{&stubProjection{name: "down", err: errors.New("unavailable")}}
	sealed, _, failure := handler.sealToolkitSettings(context.Background(), "github", map[string]any{"repository": "o/r"})
	if failure != nil || sealed["repository"] != "o/r" {
		t.Fatalf("built-in type: failure=%+v sealed=%v", failure, sealed)
	}
	_, _, failure = handler.sealToolkitSettings(context.Background(), "projected_only", map[string]any{"a": "b"})
	if failure == nil || failure.status != 503 {
		t.Fatalf("projection-only type: failure=%+v, want 503", failure)
	}
}
