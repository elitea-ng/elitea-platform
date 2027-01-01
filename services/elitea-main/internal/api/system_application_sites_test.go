package api

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// reviewedApplicationQuerySites is the number of statements per file that read
// or write a tenant's `applications` table, each REVIEWED for the platform's
// system application (the evaluation code scorer, issue 4128): a route that
// names an id is answered by middleware.RefuseSystemApplications before it
// runs; a statement that takes an id from a body, a name, or lists rows says
// `meta->>'system'` itself or follows a stored reference that cannot point at
// the scorer (attach and composition refuse it), or reads published rows only
// (a pipeline is never published).
//
// A NEW statement raises a file's count or adds a file, and fails this test
// until its author has decided which of those it is: either guard it with
// NotSystemApplicationSQL / the `meta->>'system'` predicate, or say here, with
// the number, that it needs none.
var reviewedApplicationQuerySites = map[string]int{
	// The console assistant's own agent, in the hidden project nobody lists: both
	// statements name it by its marker, and no person's query reaches them.
	"internal/api/v2/adminassistant/agent.go": 2,
	"internal/api/v2/applications/handler.go": 1,
	// The description behind a version that the same request has just read.
	"internal/api/v2/applications/discovery_inherit.go":    1,
	"internal/api/v2/eliteacore/admin_published_agents.go": 2,
	// The agent file routes (ADR-0070). Every read names NotSystemApplicationSQL;
	// the three writes take the id of an agent that read returned, or make a new row.
	"internal/api/v2/eliteacore/agentfile_bindings.go":   1,
	"internal/api/v2/eliteacore/agentfile_eval.go":       4,
	"internal/api/v2/eliteacore/agentfile_write.go":      3,
	"internal/api/v2/eliteacore/application_relation.go": 1,
	"internal/api/v2/eliteacore/author_lookup.go":        2,
	// Project backup (issue 3920): both statements name NotSystemApplicationSQL.
	"internal/api/v2/eliteacore/backup_sink.go":              1,
	"internal/api/v2/eliteacore/backup_source.go":            1,
	"internal/api/v2/eliteacore/catalog_mirror.go":           3,
	"internal/api/v2/eliteacore/export_nested.go":            1,
	"internal/api/v2/eliteacore/handler.go":                  14,
	"internal/api/v2/eliteacore/marketplace_apply.go":        2,
	"internal/api/v2/eliteacore/marketplace_hire.go":         2,
	"internal/api/v2/eliteacore/public_applications.go":      1,
	"internal/api/v2/eliteacore/publish_ai_validation.go":    1,
	"internal/api/v2/eliteacore/publish_validation_token.go": 1,
	"internal/api/v2/eliteacore/team_import.go":              1,
	"internal/api/v2/mcp/catalog.go":                         2,
	"internal/api/v2/mcp/internal_applications_version.go":   1,
	"internal/api/v2/mcp/pipeline_draft_execute.go":          1,
	"internal/api/v2/pipelinetriggers/run.go":                1,
	// The name of the agent a webhook is bound to, for the member who must
	// accept it. A webhook is made through resolveRunTarget, which is reviewed
	// above, so it cannot name the scorer.
	"internal/api/v2/pipelinetriggers/webhook_owner_view.go": 1,
	// The names of the agents and pipelines a list of webhooks runs, and the
	// names of the versions of the old triggers: each row is bound through
	// resolveRunTarget, which is reviewed above, so none can be the scorer.
	"internal/api/v2/pipelinetriggers/webhook_list_extras.go":   1,
	"internal/api/v2/pipelinetriggers/webhook_project_views.go": 1,
	"internal/api/v2/skillpublish/attach.go":                    2,
	"internal/api/v2/supportassistant/store.go":                 1,
	// The test seed inserts the agent a test names. It reads and updates no
	// other row, so no system agent can reach it.
	"internal/infra/db/dbtest/seed.go": 1,
	// What Auto-discovery can find past legacy: the statement names NotSystemApplicationSQL.
	"internal/infra/db/repos/findable_items.go":          1,
	"internal/infra/db/repos/agent_breaker.go":           1,
	"internal/infra/db/repos/agent_heartbeats.go":        1,
	"internal/infra/db/repos/agent_lifecycle.go":         2,
	"internal/infra/db/repos/agent_memory.go":            3,
	"internal/infra/db/repos/agent_proposals.go":         4,
	"internal/infra/db/repos/agent_teams.go":             1,
	"internal/infra/db/repos/agent_workforce.go":         1,
	"internal/infra/db/repos/agent_workforce_ladder.go":  4,
	"internal/infra/db/repos/application_composition.go": 1,
	"internal/infra/db/repos/applications.go":            16,
	"internal/infra/db/repos/conversations.go":           1,
	"internal/infra/db/repos/credential_grants.go":       1,
	"internal/infra/db/repos/credential_inventory.go":    2,
	"internal/infra/db/repos/delegation_callee.go":       2,
	"internal/infra/db/repos/delegation_drift.go":        1,
	"internal/infra/db/repos/delegation_edges.go":        3,
	"internal/infra/db/repos/delegation_grant_edges.go":  2,
	"internal/infra/db/repos/delegation_marketplace.go":  2,
	"internal/infra/db/repos/delegation_notice.go":       3,
	// The name of the agent that an answer of the caller is about. The row was
	// written for a version that a run started, and no run starts the scorer.
	"internal/infra/db/repos/discovery_clearances.go":   1,
	"internal/infra/db/repos/entitlements.go":           1,
	"internal/infra/db/repos/entity_folders.go":         2,
	"internal/infra/db/repos/eval_code_scorer_store.go": 2,
	// The agent picker of the governance forms lists agents without the platform's own.
	"internal/infra/db/repos/governance_choices.go": 2,
	// The agent of a new run comes from the body: the statement refuses the scorer.
	"internal/infra/db/repos/eval_runs.go": 1,
	// The watch statement refuses the scorer, so it is never in monitored_agents
	// and the other statements, which follow that list, cannot reach it.
	"internal/infra/db/repos/monitoring_watch.go":           7,
	"internal/infra/db/repos/orchestrator_capabilities.go":  2,
	"internal/infra/db/repos/orchestrator_launch_target.go": 1,
	"internal/infra/db/repos/permission_trimming.go":        2,
	"internal/infra/db/repos/scheduled_evaluations.go":      1,
	"internal/marketplace/backfill.go":                      1,
	"internal/marketplace/snapshot.go":                      1,
}

func TestEveryApplicationsQuerySiteHasBeenReviewedForTheSystemApplication(t *testing.T) {
	site := regexp.MustCompile(`(FROM|JOIN|UPDATE|INTO) (%[s0-9\[\]]*|[a-z_"]+)\.applications\b`)
	root := filepath.Join("..", "..") // services/elitea-main
	found := map[string]int{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if !strings.Contains(filepath.ToSlash(path), "/internal/") && !strings.HasPrefix(filepath.ToSlash(path), "../../internal/") {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if count := len(site.FindAll(raw, -1)); count > 0 {
			found[filepath.ToSlash(strings.TrimPrefix(filepath.ToSlash(path), "../../"))] = count
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 {
		t.Fatal("the scan found no statements: the test is not reading the source tree")
	}
	for file, count := range found {
		reviewed, ok := reviewedApplicationQuerySites[file]
		switch {
		case !ok:
			t.Errorf("%s has %d statement(s) on applications that nobody reviewed for the system application: guard them (NotSystemApplicationSQL) or list the file in reviewedApplicationQuerySites", file, count)
		case count > reviewed:
			t.Errorf("%s has %d statements on applications, %d were reviewed: guard the new one or raise the count with a reason", file, count, reviewed)
		}
	}
}
