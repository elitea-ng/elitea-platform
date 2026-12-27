package eliteacore_test

// The toolkit target scope on the plan and the apply of an agent file
// (ADR-0044 amendment 2, issue 4595), against a real PostgreSQL. Requires
// ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type targetScopeGrants struct{}

func (targetScopeGrants) ApprovedConnectors(context.Context, objectids.ProjectID) ([]connectorapproval.ApprovedConnector, error) {
	return nil, nil
}

func targetScopeGate(t *testing.T, scope platformconfig.ToolkitTargetScope) *connectorapproval.Gate {
	t.Helper()
	gate, err := connectorapproval.NewGate(func(context.Context) (platformconfig.CatalogueSettings, error) {
		return platformconfig.CatalogueSettings{ToolkitTargetScope: scope}, nil
	}, targetScopeGrants{}, false)
	if err != nil {
		t.Fatal(err)
	}
	return gate
}

// A file that asks for a new toolkit of a family that can write, with no list
// of allowed targets, is a problem of the plan under `required`: the plan says
// it before anything is written, and the apply writes nothing.
func TestAgentFilePlanRefusesANewToolkitWithNoListUnderRequired(t *testing.T) {
	noList := afFile("scoped", "Scoped", "x", "toolkits:\n  - toolkit: fresh repo\n    type: github\n    settings:\n      url: https://fresh.invalid\n")
	withList := afFile("scoped", "Scoped", "x", "toolkits:\n  - toolkit: fresh repo\n    type: github\n    settings:\n      url: https://fresh.invalid\n      allowed_targets: [acme/widgets]\n")

	required := newAFEnv(t, eliteacore.WithConnectorGate(targetScopeGate(t, platformconfig.ToolkitTargetScopeRequired)))
	status, plan := required.plan(noList, nil)
	if status != 200 || !hasCode(plan, "import_invalid") {
		t.Fatalf("plan with no list: %d %v", status, plan)
	}
	problem := firstProblem(plan)
	if path, _ := problem["path"].(string); !strings.HasSuffix(path, "settings") {
		t.Fatalf("the problem is on %q, want the settings of the toolkit", problem["path"])
	}
	if status, apply := required.apply(noList, nil); status != 422 || apply["code"] != "import_invalid" {
		t.Fatalf("apply with no list: %d %v", status, apply)
	}
	if required.count(`SELECT count(*) FROM `+afSchema+`.elitea_tools WHERE name = 'fresh repo'`) != 0 {
		t.Fatal("a refused file made the toolkit")
	}

	if status, plan := required.plan(withList, nil); status != 200 || hasCode(plan, "import_invalid") {
		t.Fatalf("plan with a list: %d %v", status, plan)
	}

	open := newAFEnv(t, eliteacore.WithConnectorGate(targetScopeGate(t, platformconfig.ToolkitTargetScopeOpen)))
	if status, plan := open.plan(noList, nil); status != 200 || hasCode(plan, "import_invalid") {
		t.Fatalf("open, plan with no list: %d %v", status, plan)
	}
}
