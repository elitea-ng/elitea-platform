package mcp_test

// Every tagged version of an agent or a pipeline is an MCP tool (real
// PostgreSQL). The newest keeps the bare name; an older one is named from the
// application and the version; tools/call runs exactly the version that
// tools/list showed under the name.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
)

// seedTaggedVersion adds a version, tagged mcp, to the application of an
// existing version, and answers the new version's id.
func seedTaggedVersion(t *testing.T, pool *pgxpool.Pool, schema string, sibling objectids.ApplicationVersionID, name string) objectids.ApplicationVersionID {
	t.Helper()
	ctx := context.Background()
	var versionID objectids.ApplicationVersionID
	if err := pool.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO %[1]q.application_versions (id, application_id, name, status, author_id, agent_type, created_at)
		SELECT gen_random_uuid(), application_id, $2, 'published', '00000000-0000-0000-0000-000000000007', agent_type, now() AT TIME ZONE 'UTC'
		FROM %[1]q.application_versions WHERE id = $1 RETURNING id`, schema), sibling, name).Scan(&versionID); err != nil {
		t.Fatalf("seed version %s: %v", name, err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %[1]q.application_version_tag_association (version_id, tag_id)
		SELECT $1, id FROM %[1]q.tags WHERE name = 'mcp'`, schema), versionID); err != nil {
		t.Fatalf("tag version %s: %v", name, err)
	}
	return versionID
}

var runs int

// runOf calls the tool and answers the version the run was admitted for, or 0
// with the tool result when it was refused before the run.
func runOf(t *testing.T, pool *pgxpool.Pool, target, name string, start *fakeStart) (objectids.ApplicationVersionID, map[string]any) {
	t.Helper()
	runs++
	responseMessageID := fmt.Sprintf("6f1d1d3a-0d0a-4a0e-9a0e-%012d", runs)
	if start.err == nil {
		start.outcome = agentexecutionappOutcome(responseMessageID)
		start.onStart = func(request agentexecutionapp.CurrentApplicationStartRequest) {
			projectAnswer(t, pool, homeSchema, request.ConversationUUID, responseMessageID, completedMeta, "done")
		}
	}
	before := len(start.requests)
	result := callTool(t, pool, start, target, name, "go")
	if len(start.requests) == before {
		return objectids.ApplicationVersionID{}, result
	}
	last := start.requests[len(start.requests)-1]
	var version objectids.ApplicationVersionID
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(`
		SELECT (mapping.entity_settings ->> 'version_id')::uuid
		FROM %[1]q.chat_participant_mapping AS mapping
		JOIN %[1]q.chat_conversations AS conversation ON conversation.id = mapping.conversation_id
		WHERE mapping.participant_id = $1 AND conversation.id = $2::uuid`, homeSchema),
		last.TargetParticipantID, last.ConversationUUID).Scan(&version); errors.Is(err, pgx.ErrNoRows) {
		return objectids.ApplicationVersionID{}, result // a refused admission leaves no participant behind
	} else if err != nil {
		t.Fatalf("read participant mapping: %v", err)
	}
	return version, result
}

func agentexecutionappOutcome(responseMessageID string) agentexecutionapp.CurrentApplicationStartOutcome {
	return agentexecutionapp.CurrentApplicationStartOutcome{ExecutionID: "exec-v", ResponseMessageID: responseMessageID}
}

func TestEveryTaggedVersionIsAToolAndRunsItsOwnVersion(t *testing.T) {
	pool := newMCPPool(t)
	seedUser(t, pool, callerUserID)
	router := newRouter(mcp.NewHandler(pool, apimw.NewDBPersonalProjectResolver(pool), nil, nil), callerUserID)
	first := seedAgent(t, pool, homeSchema, "Release Notes", "writes notes", "mcp")
	second := seedTaggedVersion(t, pool, homeSchema, first, "v2")
	third := seedTaggedVersion(t, pool, homeSchema, first, "v3")
	pipelineFirst := seedPipeline(t, pool, homeSchema, "Release Pipeline", "", "mcp")
	pipelineSecond := seedTaggedVersion(t, pool, homeSchema, pipelineFirst, "p2")

	for _, scope := range []string{"/app/" + homeProject + "/mcp", "/app/" + homeProject + "/mcp/applications"} {
		names := listToolNames(t, router, scope)
		for _, want := range []string{"Release_Notes", "Release_Notes__v2", "Release_Notes__latest", "Release_Pipeline", "Release_Pipeline__latest"} {
			if !contains(names, want) {
				t.Errorf("%s lists %v, want %s", scope, names, want)
			}
		}
	}
	tool := listedTool(t, router, "/app/"+homeProject+"/mcp", "Release_Notes__v2")
	if description, _ := tool["description"].(string); !strings.Contains(description, `Runs version "v2" of "Release Notes"`) {
		t.Errorf("description = %q, want the version named", description)
	}

	start := &fakeStart{}
	for name, want := range map[string]objectids.ApplicationVersionID{
		"Release_Notes": third, "Release_Notes__v2": second, "Release_Notes__latest": first,
		"Release_Pipeline": pipelineSecond, "Release_Pipeline__latest": pipelineFirst,
	} {
		got, result := runOf(t, pool, "/app/"+homeProject+"/mcp", name, start)
		if got != want {
			t.Errorf("%s ran version %s, want %s (%v)", name, got, want, result)
		}
	}

	// The version-scoped URL keeps working, with the bare name.
	scoped := listToolNames(t, router, fmt.Sprintf("/app/%s/mcp/agent/%s", homeProject, first))
	if len(scoped) != 1 || scoped[0] != "Release_Notes" {
		t.Errorf("version scope lists %v, want the bare name", scoped)
	}
	if got, _ := runOf(t, pool, fmt.Sprintf("/app/%s/mcp/agent/%s", homeProject, first), "Release_Notes", start); got != first {
		t.Errorf("version scope ran %s, want %s", got, first)
	}
}

func TestVersionNamesThatSanitiseAlikeAreToldApartWithoutIDs(t *testing.T) {
	pool := newMCPPool(t)
	router := newRouter(mcp.NewHandler(pool, apimw.NewDBPersonalProjectResolver(pool), nil, nil), callerUserID)
	a := seedAgent(t, pool, homeSchema, "Two Step", "", "mcp")
	b := seedAgent(t, pool, homeSchema, "Two_Step", "", "mcp")
	for version, name := range map[objectids.ApplicationVersionID]string{a: "a b", b: "a_b"} {
		if _, err := pool.Exec(context.Background(), `UPDATE p_00000000000000000000000000000001.application_versions SET name = $2 WHERE id = $1`, version, name); err != nil {
			t.Fatal(err)
		}
	}
	seedTaggedVersion(t, pool, homeSchema, a, "newer")
	seedTaggedVersion(t, pool, homeSchema, b, "newer")

	names := listToolNames(t, router, "/app/"+homeProject+"/mcp")
	seen := map[string]bool{}
	hashed := 0
	for _, name := range names {
		if seen[name] {
			t.Errorf("duplicate tool name %s in %v", name, names)
		}
		seen[name] = true
		if strings.HasPrefix(name, "Two_Step__a_b_") {
			hashed++
		}
	}
	if hashed != 2 {
		t.Errorf("want two hashed names for the two a_b versions, got %v", names)
	}
	again := listToolNames(t, router, "/app/"+homeProject+"/mcp")
	if strings.Join(names, ",") != strings.Join(again, ",") {
		t.Errorf("the listing is not stable: %v vs %v", names, again)
	}
}

func TestRenamedVersionRenamesItsToolAndTheOldNameIsUnknown(t *testing.T) {
	pool := newMCPPool(t)
	seedUser(t, pool, callerUserID)
	router := newRouter(mcp.NewHandler(pool, apimw.NewDBPersonalProjectResolver(pool), nil, nil), callerUserID)
	first := seedAgent(t, pool, homeSchema, "Notes", "", "mcp")
	seedTaggedVersion(t, pool, homeSchema, first, "beta")
	if names := listToolNames(t, router, "/app/"+homeProject+"/mcp"); !contains(names, "Notes__latest") {
		t.Fatalf("before rename: %v", names)
	}
	if _, err := pool.Exec(context.Background(), `UPDATE p_00000000000000000000000000000001.application_versions SET name = 'stable' WHERE id = $1`, first); err != nil {
		t.Fatal(err)
	}
	names := listToolNames(t, router, "/app/"+homeProject+"/mcp")
	if contains(names, "Notes__latest") || !contains(names, "Notes__stable") {
		t.Fatalf("after rename: %v", names)
	}
	start := &fakeStart{}
	if got, result := runOf(t, pool, "/app/"+homeProject+"/mcp", "Notes__stable", start); got != first {
		t.Fatalf("renamed tool ran %s, want %s (%v)", got, first, result)
	}
	assertUnknownTool(t, pool, "Notes__latest")
}

// assertUnknownTool calls a name that is no longer listed: it is a protocol
// error and nothing is started.
func assertUnknownTool(t *testing.T, pool *pgxpool.Pool, name string) {
	t.Helper()
	start := &fakeStart{}
	router := newRouter(mcp.NewHandler(pool, apimw.NewDBPersonalProjectResolver(pool), start, allowRuns{userID: callerUserID}), callerUserID)
	recorder := do(t, router, http.MethodPost, "/app/"+homeProject+"/mcp",
		fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":{"task":"go"}}}`, name))
	if _, present := decode(t, recorder)["error"]; !present {
		t.Fatalf("%s was accepted: %s", name, recorder.Body.String())
	}
	if len(start.requests) != 0 {
		t.Fatalf("a run started for %s", name)
	}
}

func TestTagRemovedBetweenListAndCallLeavesNoTool(t *testing.T) {
	pool := newMCPPool(t)
	router := newRouter(mcp.NewHandler(pool, apimw.NewDBPersonalProjectResolver(pool), nil, nil), callerUserID)
	first := seedAgent(t, pool, homeSchema, "Notes", "", "mcp")
	seedTaggedVersion(t, pool, homeSchema, first, "beta")
	if names := listToolNames(t, router, "/app/"+homeProject+"/mcp"); !contains(names, "Notes__latest") {
		t.Fatalf("listing: %v", names)
	}
	if _, err := pool.Exec(context.Background(), `DELETE FROM p_00000000000000000000000000000001.application_version_tag_association WHERE version_id = $1`, first); err != nil {
		t.Fatal(err)
	}
	assertUnknownTool(t, pool, "Notes__latest")
}

func TestSuspendedOlderVersionIsRefusedAsTheNewestWouldBe(t *testing.T) {
	pool := newMCPPool(t)
	seedUser(t, pool, callerUserID)
	first := seedAgent(t, pool, homeSchema, "Notes", "", "mcp") // a draft: unpublished
	seedTaggedVersion(t, pool, homeSchema, first, "beta")
	router := newRouter(mcp.NewHandler(pool, apimw.NewDBPersonalProjectResolver(pool), nil, nil), callerUserID)
	if names := listToolNames(t, router, "/app/"+homeProject+"/mcp"); !contains(names, "Notes__latest") {
		t.Fatalf("an unpublished tagged version is a tool as before: %v", names)
	}
	start := &fakeStart{err: fmt.Errorf("admit: %w", &safety.SuspendedError{SuspensionID: objectids.V4FromTestNumber[objectids.ObjectID](6), Scope: safety.ScopeToolkitType, Key: "github"})}
	for _, name := range []string{"Notes", "Notes__latest"} {
		before := len(start.requests)
		_, result := runOf(t, pool, "/app/"+homeProject+"/mcp", name, start)
		if len(start.requests) != before+1 {
			t.Errorf("%s: the run was not admitted through the same path", name)
		}
		if result["isError"] != true || !strings.Contains(resultText(t, result), "execution_suspended") {
			t.Errorf("%s: result = %v, want the suspension refusal", name, result)
		}
	}
}
