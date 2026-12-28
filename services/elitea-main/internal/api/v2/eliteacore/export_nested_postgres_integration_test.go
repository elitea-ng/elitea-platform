package eliteacore_test

// #3464 on a real PostgreSQL: an agent with an attached pipeline exports with
// the pipeline, and the import of that export creates both and attaches the
// copy of the pipeline to the copy of the agent, in the shape the run reads.
//
// The pool, the migration corpus and the helpers come from
// import_tool_link_postgres_integration_test.go and
// export_import_roundtrip_postgres_integration_test.go.

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

type nestedSeed struct {
	agentID           objectids.ApplicationID
	agentVersionID    objectids.ApplicationVersionID
	pipelineID        objectids.ApplicationID
	pipelineVersionID objectids.ApplicationVersionID
}

func nestedQueryInt(t *testing.T, pool *pgxpool.Pool, statement string, args ...any) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var id int
	if err := pool.QueryRow(ctx, statement, args...).Scan(&id); err != nil {
		t.Fatalf("run %q: %v", statement, err)
	}
	return id
}

// nestedQueryOne runs a statement that answers one value, an id for instance.
func nestedQueryOne[T any](t *testing.T, pool *pgxpool.Pool, statement string, args ...any) T {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var value T
	if err := pool.QueryRow(ctx, statement, args...).Scan(&value); err != nil {
		t.Fatalf("run %q: %v", statement, err)
	}
	return value
}

func nestedSeedApplication(t *testing.T, pool *pgxpool.Pool, name, agentType, instructions string) (objectids.ApplicationID, objectids.ApplicationVersionID) {
	t.Helper()
	appID := nestedQueryOne[objectids.ApplicationID](t, pool, `
INSERT INTO p_00000000000000000000000000000001.applications (name, description, owner_id, created_at, updated_at) VALUES ($1, 'seeded', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`, name)
	versionID := nestedQueryOne[objectids.ApplicationVersionID](t, pool, `
INSERT INTO p_00000000000000000000000000000001.application_versions
	(application_id, name, status, agent_type, instructions, welcome_message,
	 llm_settings, conversation_starters, author_id, meta, pipeline_settings, created_at)
VALUES ($1, 'base', 'draft', $2, $3, '', '{"model_name": "gpt-4o"}'::jsonb, '[]'::jsonb, $4, '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC')
RETURNING id`, appID, agentType, instructions, importLinkPrincipal)
	return appID, versionID
}

// nestedAttach writes the agent-as-tool pair the editor's "+ Pipeline" writes
// (application_relation.go, insertApplicationToolReference).
func nestedAttach(t *testing.T, pool *pgxpool.Pool, parentVersionID objectids.ApplicationVersionID, childID objectids.ApplicationID, childVersionID objectids.ApplicationVersionID, name string) {
	t.Helper()
	toolID := nestedQueryOne[objectids.ToolkitID](t, pool, `
INSERT INTO p_00000000000000000000000000000001.elitea_tools (name, type, description, settings, meta, owner_id, author_id, created_at)
VALUES ($1, 'application', '', jsonb_build_object('application_id', $2::text, 'application_version_id', $3::text),
	'{}'::jsonb, '00000000-0000-0000-0000-000000000001', $4, now() AT TIME ZONE 'UTC') RETURNING id`, name, childID.String(), childVersionID.String(), importLinkPrincipal)
	roundTripExec(t, pool, `
INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (entity_version_id, entity_type, tool_id, entity_id, created_at)
SELECT id, 'agent', $2, application_id, now() AT TIME ZONE 'UTC' FROM p_00000000000000000000000000000001.application_versions WHERE id = $1`,
		parentVersionID, toolID)
}

func seedAgentWithPipeline(t *testing.T, pool *pgxpool.Pool) nestedSeed {
	t.Helper()
	var seed nestedSeed
	seed.agentID, seed.agentVersionID = nestedSeedApplication(t, pool, "QA porter", "openai",
		"You move parcels between depots and report each move with its reference.")
	seed.pipelineID, seed.pipelineVersionID = nestedSeedApplication(t, pool, "QA porter pipe", "pipeline",
		"entry_point: start\nnodes:\n  - id: start\n    type: state_modifier\n    transition: END\n")
	nestedAttach(t, pool, seed.agentVersionID, seed.pipelineID, seed.pipelineVersionID, "QA porter pipe")
	return seed
}

func applicationNames(t *testing.T, document map[string]any) []string {
	t.Helper()
	applications, _ := document["applications"].([]any)
	names := make([]string, 0, len(applications))
	for _, raw := range applications {
		app, _ := raw.(map[string]any)
		name, _ := app["name"].(string)
		names = append(names, name)
	}
	return names
}

// The JSON export carries the attached pipeline, and its re-import attaches
// the copy of the pipeline to the copy of the agent.
func TestExportCarriesTheAttachedPipelineAndItsImportAttachesIt(t *testing.T) {
	pool := newImportLinkPool(t)
	handler := eliteacore.NewHandler(pool)
	seed := seedAgentWithPipeline(t, pool)

	document := exportRoundTrip(t, handler, seed.agentID, http.StatusOK)
	if names := applicationNames(t, document); len(names) != 2 || names[0] != "QA porter" || names[1] != "QA porter pipe" {
		t.Fatalf("exported applications = %v, want the agent then its pipeline", names)
	}
	toolkits, _ := document["toolkits"].([]any)
	if len(toolkits) != 1 {
		t.Fatalf("exported toolkits = %v, want the one application tool", toolkits)
	}
	toolkit, _ := toolkits[0].(map[string]any)
	settings, _ := toolkit["settings"].(map[string]any)
	if _, leaked := settings["application_id"]; leaked || settings["import_uuid"] == nil || settings["import_version_uuid"] == nil {
		t.Fatalf("application tool settings = %v, want the import keys in place of the project ids", settings)
	}

	// Rename the originals so the copies are told apart by name.
	roundTripExec(t, pool, `UPDATE p_00000000000000000000000000000001.applications SET name = name || ' (original)'`)
	recorder := importLinkDo(t, importLinkRouter(handler), roundTripImportBody(t, document))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("import status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var childName, settingsText string
	if err := pool.QueryRow(ctx, `
SELECT child.name, tool.settings::text
FROM p_00000000000000000000000000000001.applications AS parent
JOIN p_00000000000000000000000000000001.application_versions AS version ON version.application_id = parent.id
JOIN p_00000000000000000000000000000001.entity_tool_mapping AS mapping ON mapping.entity_version_id = version.id AND mapping.entity_type = 'agent'
JOIN p_00000000000000000000000000000001.elitea_tools AS tool ON tool.id = mapping.tool_id AND tool.type = 'application'
JOIN p_00000000000000000000000000000001.applications AS child ON child.id = (tool.settings->>'application_id')::uuid
JOIN p_00000000000000000000000000000001.application_versions AS child_version
	ON child_version.id = (tool.settings->>'application_version_id')::uuid AND child_version.application_id = child.id
WHERE parent.name = 'QA porter'`).Scan(&childName, &settingsText); err != nil {
		t.Fatalf("the imported agent has no attached pipeline: %v", err)
	}
	if childName != "QA porter pipe" {
		t.Errorf("the imported agent is attached to %q, want the imported pipeline", childName)
	}
	// The run admits an application tool whose settings are the id pair and
	// the project that owns the linked agent, nothing else (agentexecution,
	// freezeCurrentStoredApplicationReference; #4690).
	var stored map[string]any
	if err := json.Unmarshal([]byte(settingsText), &stored); err != nil || len(stored) != 3 {
		t.Errorf("imported application tool settings = %s, want exactly application_id, application_version_id and application_project_id", settingsText)
	}
	if _, ok := stored["application_project_id"].(string); !ok {
		t.Errorf("imported application tool settings = %s, want the project of the linked agent", settingsText)
	}
}

// A cycle (A uses B, B uses A) exports each application once and stops.
func TestExportOfACycleCarriesEachApplicationOnce(t *testing.T) {
	pool := newImportLinkPool(t)
	handler := eliteacore.NewHandler(pool)
	seed := seedAgentWithPipeline(t, pool)
	nestedAttach(t, pool, seed.pipelineVersionID, seed.agentID, seed.agentVersionID, "QA porter")

	document := exportRoundTrip(t, handler, seed.agentID, http.StatusOK)
	if names := applicationNames(t, document); len(names) != 2 {
		t.Fatalf("exported applications = %v, want each of the two once", names)
	}
	if toolkits, _ := document["toolkits"].([]any); len(toolkits) != 2 {
		t.Errorf("exported toolkits = %v, want both application tools", toolkits)
	}
}

// A pinned export of A, whose pipeline uses ANOTHER version of A, carries A
// at the named version only: the cycle points back at it.
func TestPinnedExportOfACycleKeepsTheRootAtTheNamedVersion(t *testing.T) {
	pool := newImportLinkPool(t)
	handler := eliteacore.NewHandler(pool)
	seed := seedAgentWithPipeline(t, pool)
	otherVersion := nestedQueryOne[objectids.ApplicationVersionID](t, pool, `
INSERT INTO p_00000000000000000000000000000001.application_versions
	(application_id, name, status, agent_type, instructions, welcome_message,
	 llm_settings, conversation_starters, author_id, meta, pipeline_settings, created_at)
VALUES ($1, 'v2', 'draft', 'openai', 'second', '', '{}'::jsonb, '[]'::jsonb, $2, '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC')
RETURNING id`, seed.agentID, importLinkPrincipal)
	nestedAttach(t, pool, seed.pipelineVersionID, seed.agentID, otherVersion, "QA porter")

	recorder := exportWithQuery(t, handler, seed.agentID, fmt.Sprintf("?follow_version_ids=%s", seed.agentVersionID))
	var document struct {
		Applications []struct {
			Name     string `json:"name"`
			Versions []struct {
				Name string `json:"name"`
			} `json:"versions"`
		} `json:"applications"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &document); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body.String(), err)
	}
	if len(document.Applications) != 2 || len(document.Applications[0].Versions) != 1 || document.Applications[0].Versions[0].Name != "base" {
		t.Fatalf("pinned export = %s, want the root at its named version only", recorder.Body.String())
	}
}

// #4334: a fork copies one version, and its document names the sub-agent of that
// version only. The client forks every sub-agent the document names, so the
// sub-agent of the other version arrived as a second copy.
func TestForkDocumentNamesTheSubAgentOfTheForkedVersionOnly(t *testing.T) {
	pool := newImportLinkPool(t)
	handler := eliteacore.NewHandler(pool)
	seed := seedAgentWithPipeline(t, pool)
	published := nestedQueryOne[objectids.ApplicationVersionID](t, pool, `
INSERT INTO p_00000000000000000000000000000001.application_versions
	(application_id, name, status, agent_type, instructions, welcome_message,
	 llm_settings, conversation_starters, author_id, meta, pipeline_settings, created_at)
VALUES ($1, 'v1', 'published', 'openai', 'second', '', '{}'::jsonb, '[]'::jsonb, $2, '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC')
RETURNING id`, seed.agentID, importLinkPrincipal)
	copyID, copyVersionID := nestedSeedApplication(t, pool, "QA porter pipe", "pipeline", "entry_point: start\nnodes: []\n")
	nestedAttach(t, pool, published, copyID, copyVersionID, "QA porter pipe")

	for version, wantChild := range map[objectids.ApplicationVersionID]objectids.ApplicationID{published: copyID, seed.agentVersionID: seed.pipelineID} {
		recorder := exportWithQuery(t, handler, seed.agentID, fmt.Sprintf("?fork=true&follow_version_ids=%s", version))
		var document struct {
			Toolkits []struct {
				Settings struct {
					ApplicationID string `json:"application_id"`
				} `json:"settings"`
			} `json:"toolkits"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &document); err != nil {
			t.Fatalf("decode %s: %v", recorder.Body.String(), err)
		}
		if len(document.Toolkits) != 1 || document.Toolkits[0].Settings.ApplicationID != wantChild.String() {
			t.Fatalf("fork document of version %s names %+v, want the sub-agent %s once", version, document.Toolkits, wantChild)
		}
	}
}

// A child application whose ROW is written but none of whose versions is (a
// version entry that is not an object: the row survives, see
// TestImportReportsAnEntryItCannotRead) resolves to version 0. The link is
// refused on the toolkits channel and no application tool row is written;
// without the `versionID <= 0` guard the import wrote a link to version 0.
func TestImportRefusesALinkToAChildWithNoImportedVersion(t *testing.T) {
	pool := newImportLinkPool(t)
	router := importLinkRouter(eliteacore.NewHandler(pool))
	body := []map[string]any{
		{"entity": "agents", "name": "parent", "import_uuid": "parent", "versions": []any{map[string]any{
			"name": "base", "agent_type": "openai", "instructions": "Coordinate the depot moves and report each.",
			"import_version_uuid": "parent-v", "tools": []any{map[string]any{"import_uuid": "link-1"}},
		}}},
		{"entity": "agents", "name": "child", "import_uuid": "child", "versions": []any{"not a version"}},
		{"entity": "toolkits", "name": "child", "type": "application", "import_uuid": "link-1",
			"settings": map[string]any{"import_uuid": "child", "import_version_uuid": "child-v"}},
	}
	recorder := importLinkDo(t, router, body)

	// The child row exists, so the refusal below is the version guard and not
	// the unresolved-application one.
	if count := importLinkCount(t, pool, `SELECT count(*) FROM p_00000000000000000000000000000001.applications WHERE name = 'child'`); count != 1 {
		t.Fatalf("child application rows = %d, want 1: the case needs a written row with no version", count)
	}
	answer := decodeImportLink(t, recorder)
	refused := false
	for _, entry := range answer.Errors.Toolkits {
		if strings.Contains(entry.Msg, "to any imported version of that application") {
			refused = true
		}
	}
	if !refused {
		t.Fatalf("errors.toolkits = %+v (body %s), want the link refused for a child with no imported version",
			answer.Errors.Toolkits, recorder.Body.String())
	}
	if count := importLinkCount(t, pool, `SELECT count(*) FROM p_00000000000000000000000000000001.elitea_tools WHERE type = 'application'`); count != 0 {
		t.Errorf("application tool rows = %d, want none: a link at version 0 was written", count)
	}
	if count := importLinkCount(t, pool, `SELECT count(*) FROM p_00000000000000000000000000000001.entity_tool_mapping`); count != 0 {
		t.Errorf("entity_tool_mapping rows = %d, want nothing attached to the parent", count)
	}
}

// The Export button's request (`format=md` with the open version) answers a
// ZIP of the agent's file, naming the pipeline, and the pipeline's file.
func TestMarkdownExportOfAnAgentWithAPipelineIsAZipOfBoth(t *testing.T) {
	pool := newImportLinkPool(t)
	handler := eliteacore.NewHandler(pool)
	seed := seedAgentWithPipeline(t, pool)

	recorder := exportWithQuery(t, handler, seed.agentID, fmt.Sprintf("?format=md&follow_version_ids=%s", seed.agentVersionID))
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("status %d, Content-Type %q, body %s: want a zip", recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.String())
	}
	archive, err := zip.NewReader(bytes.NewReader(recorder.Body.Bytes()), int64(recorder.Body.Len()))
	if err != nil {
		t.Fatalf("not a zip: %v", err)
	}
	names := make([]string, 0, len(archive.File))
	var agentFile string
	for _, entry := range archive.File {
		names = append(names, entry.Name)
		if entry.Name == "qa-porter.agent.md" {
			reader, err := entry.Open()
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			var buffer bytes.Buffer
			if _, err := buffer.ReadFrom(reader); err != nil {
				t.Fatalf("read: %v", err)
			}
			agentFile = buffer.String()
		}
	}
	if len(names) != 2 || names[1] != "qa-porter-pipe.pipeline.md" {
		t.Fatalf("zip entries = %v, want the agent file and the pipeline file", names)
	}
	if !strings.Contains(agentFile, "nested_pipelines:\n  - name: QA porter pipe") {
		t.Errorf("the agent file does not name its pipeline:\n%s", agentFile)
	}
}
