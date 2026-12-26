package connectorapproval

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

func TestTheGovernedProfileForcesTheTargetScopeRequired(t *testing.T) {
	open := platformconfig.CatalogueSettings{ToolkitTargetScope: platformconfig.ToolkitTargetScopeOpen}
	cases := []struct {
		name     string
		settings platformconfig.CatalogueSettings
		governed bool
		want     platformconfig.ToolkitTargetScope
	}{
		{"open", open, false, platformconfig.ToolkitTargetScopeOpen},
		{"zero value", platformconfig.CatalogueSettings{}, false, platformconfig.ToolkitTargetScopeOpen},
		{"required", platformconfig.CatalogueSettings{ToolkitTargetScope: platformconfig.ToolkitTargetScopeRequired}, false, platformconfig.ToolkitTargetScopeRequired},
		{"governed over open", open, true, platformconfig.ToolkitTargetScopeRequired},
	}
	for _, tc := range cases {
		if got := EffectiveTargetScope(tc.settings, tc.governed); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestTargetScopeOfAGate(t *testing.T) {
	var none *Gate
	if scope, err := none.TargetScope(context.Background()); err != nil || scope != platformconfig.ToolkitTargetScopeOpen {
		t.Fatalf("a nil gate: %q, %v", scope, err)
	}
	failing, err := NewGate(func(context.Context) (platformconfig.CatalogueSettings, error) {
		return platformconfig.DefaultCatalogueSettings(), errors.New("down")
	}, grantsNone{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if scope, err := failing.TargetScope(context.Background()); err == nil || scope != platformconfig.ToolkitTargetScopeRequired {
		t.Fatalf("an unreadable setting: %q, %v; want required and an error", scope, err)
	}
}

type grantsNone struct{}

func (grantsNone) ApprovedConnectors(context.Context, objectids.ProjectID) ([]ApprovedConnector, error) {
	return nil, nil
}
