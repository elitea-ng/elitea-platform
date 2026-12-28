package api

// The agent governance routes of ADR-0059 R0.15 (issue 2552): the agent
// registry, the delegation review list and scan and the worker egress hosts
// each accept the agent governance pair; the retired configuration.governance
// is refused.
//
// Every request goes through the production router (NewRouter) with no
// database; the resolver grants exactly the holder's names.

import (
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// agentGovernanceRoutes are the routes of R0.15, each with the narrow names it
// accepts. A read accepts either name of the pair; the scan only the manage
// name.
var agentGovernanceRoutes = []struct {
	method, path string
	accepts      []string
}{
	{http.MethodGet, "/api/v2/console/agent_registry", []string{adminaccess.AgentsGovernanceView, adminaccess.AgentsGovernanceManage}},
	{http.MethodGet, "/api/v2/console/delegation_review", []string{adminaccess.AgentsGovernanceView, adminaccess.AgentsGovernanceManage}},
	{http.MethodPost, "/api/v2/console/delegation_review/scan", []string{adminaccess.AgentsGovernanceManage}},
	{http.MethodGet, "/api/v2/console/worker_egress/hosts", []string{adminaccess.AgentsGovernanceView, adminaccess.AgentsGovernanceManage}},
}

// TestAgentGovernanceRoutesRefuseTheRetiredName: a holder of the retired
// configuration.governance alone is refused on every touched route.
func TestAgentGovernanceRoutesRefuseTheRetiredName(t *testing.T) {
	router := newPlatformGateRouter(t, "configuration.governance")
	for _, route := range agentGovernanceRoutes {
		if got := servePlatformGate(t, router, route.method, route.path, "").Code; got != http.StatusForbidden {
			t.Errorf("%s %s = %d for the retired name, want 403", route.method, route.path, got)
		}
	}
}

// A holder of one name of the pair gets the answer of a holder of the whole pair on the
// routes that accept it and the gate's 403 on the others. A holder of nothing
// is refused everywhere.
func TestAgentGovernanceRoutesAdmitThePair(t *testing.T) {
	admitted := newPlatformGateRouter(t, adminaccess.AgentsGovernanceView, adminaccess.AgentsGovernanceManage)
	for _, holder := range []string{"", adminaccess.AgentsGovernanceView, adminaccess.AgentsGovernanceManage} {
		router := newPlatformGateRouter(t, holder)
		for _, route := range agentGovernanceRoutes {
			got := servePlatformGate(t, router, route.method, route.path, "").Code
			accepted := false
			for _, name := range route.accepts {
				accepted = accepted || name == holder
			}
			if !accepted {
				if got != http.StatusForbidden {
					t.Errorf("holder %q: %s %s = %d, want 403", holder, route.method, route.path, got)
				}
				continue
			}
			want := servePlatformGate(t, admitted, route.method, route.path, "").Code
			if got != want || got == http.StatusForbidden {
				t.Errorf("holder %q: %s %s = %d, want the answer %d of a holder of the whole pair", holder, route.method, route.path, got, want)
			}
		}
	}
}

// The acceptance case of issue 2552, against a database
// (ELITEA_TEST_DATABASE_URL), so "passes the gate" is not mistaken for
// "works": a holder of only agents.governance.view reads the agent registry
// (200) and is refused the delegation review scan, the write route of the
// review under /admin (decisions on a grant are made on the project-plane
// grant routes).
func TestAgentGovernanceViewReadsTheRegistryAndCannotScan(t *testing.T) {
	router := newPlatformGateDatabaseRouter(t, adminaccess.AgentsGovernanceView)
	registry := servePlatformGate(t, router, http.MethodGet, "/api/v2/console/agent_registry", "")
	if registry.Code != http.StatusOK {
		t.Errorf("agent registry = %d %s, want 200", registry.Code, registry.Body)
	}
	scan := servePlatformGate(t, router, http.MethodPost, "/api/v2/console/delegation_review/scan", "")
	if scan.Code != http.StatusForbidden {
		t.Errorf("delegation review scan = %d, want 403", scan.Code)
	}
}
