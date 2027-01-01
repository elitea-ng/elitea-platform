package eliteacore

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type noGrants struct{}

func (noGrants) ApprovedConnectors(context.Context, objectids.ProjectID) ([]connectorapproval.ApprovedConnector, error) {
	return nil, nil
}

func scopeHandler(t *testing.T, scope platformconfig.ToolkitTargetScope, governed bool, readErr error) *Handler {
	t.Helper()
	gate, err := connectorapproval.NewGate(func(context.Context) (platformconfig.CatalogueSettings, error) {
		return platformconfig.CatalogueSettings{ToolkitTargetScope: scope}, readErr
	}, noGrants{}, governed)
	if err != nil {
		t.Fatal(err)
	}
	return &Handler{connectors: gate}
}

func TestTheScopeRefusesAnImportedToolkitWithNoList(t *testing.T) {
	ctx := context.Background()
	noList := map[string]any{"repository": "acme/widgets"}
	withList := map[string]any{"allowed_targets": []any{"acme/widgets"}}

	required := scopeHandler(t, platformconfig.ToolkitTargetScopeRequired, false, nil)
	if err := required.toolkitTargetScopeRefusal(ctx, "github", noList); !errors.Is(err, errToolkitTargetsRequired) {
		t.Fatalf("required, no list: %v", err)
	}
	if err := required.toolkitTargetScopeRefusal(ctx, "github", withList); err != nil {
		t.Fatalf("required, with a list: %v", err)
	}
	if err := required.toolkitTargetScopeRefusal(ctx, "jira", noList); err != nil {
		t.Fatalf("a family with no list: %v", err)
	}
	governed := scopeHandler(t, platformconfig.ToolkitTargetScopeOpen, true, nil)
	if err := governed.toolkitTargetScopeRefusal(ctx, "qtest", nil); !errors.Is(err, errToolkitTargetsRequired) {
		t.Fatalf("governed profile over an open setting: %v", err)
	}
	open := scopeHandler(t, platformconfig.ToolkitTargetScopeOpen, false, nil)
	if err := open.toolkitTargetScopeRefusal(ctx, "github", noList); err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := (&Handler{}).toolkitTargetScopeRefusal(ctx, "github", noList); err != nil {
		t.Fatalf("a handler with no gate is open: %v", err)
	}
	down := scopeHandler(t, platformconfig.ToolkitTargetScopeOpen, false, errors.New("down"))
	if err := down.toolkitTargetScopeRefusal(ctx, "github", noList); !errors.Is(err, errToolkitTargetScopeUnreadable) {
		t.Fatalf("an unreadable setting: %v", err)
	}
}

// insertImportedToolkit is the one place an import, a fork and an agent file
// write a toolkit row. The refusal comes before any use of the database, so a
// handler with no pool proves that nothing is written.
func TestInsertImportedToolkitRefusesBeforeItWrites(t *testing.T) {
	handler := scopeHandler(t, platformconfig.ToolkitTargetScopeRequired, false, nil)
	_, err := handler.insertImportedToolkit(context.Background(), nil, "p_x", "x", "kit", "github",
		map[string]any{"repository": "acme/widgets"}, objectids.ProjectID{}, objectids.UserID{}, "", false)
	if !errors.Is(err, errToolkitTargetsRequired) {
		t.Fatalf("err = %v, want the target refusal", err)
	}
}

// A list the form would refuse is refused on an import, a fork and an agent
// file too, whatever the scope is.
func TestAMalformedListIsRefusedWhateverTheScope(t *testing.T) {
	ctx := context.Background()
	for _, scope := range []platformconfig.ToolkitTargetScope{platformconfig.ToolkitTargetScopeOpen, platformconfig.ToolkitTargetScopeRequired} {
		handler := scopeHandler(t, scope, false, nil)
		for name, settings := range map[string]map[string]any{
			"not a list":     {"allowed_targets": "acme/widgets"},
			"entry not read": {"allowed_targets": []any{"not-a-repository"}},
		} {
			if err := handler.toolkitTargetScopeRefusal(ctx, "github", settings); !errors.Is(err, errToolkitTargetsInvalid) {
				t.Fatalf("scope %q, %s: %v", scope, name, err)
			}
		}
		if err := handler.toolkitTargetScopeRefusal(ctx, "jira", map[string]any{"allowed_targets": "x"}); err != nil {
			t.Fatalf("a family with no list is not judged: %v", err)
		}
	}
}
