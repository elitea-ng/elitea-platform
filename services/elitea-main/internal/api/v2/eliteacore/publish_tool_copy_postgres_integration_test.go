package eliteacore_test

// Real-PostgreSQL coverage for the tool-mapping copy in the PUBLISH path
// (handler.go, Handler.Publish) — issue #331.
//
// #331 names two copy statements in internal/api/oapiserver. This is the third
// copy, and the only one production serves. It named its columns correctly, so
// it wrote rows, but it ran as `_, _ = h.pool.Exec(...)` on the pool. A failed
// copy therefore published a version and answered 200, and the user got a
// published agent that had lost every toolkit.
//
// So these tests never assert on the status code alone. A 200 from Publish is
// exactly what the defect produced. The assertions read the mapping rows back
// out of the database.
//
// The schema comes from the REAL migration corpus — db.RunMigrations followed by
// migrate.Runner.ApplyShared/ApplyTenant. That is the production chain, and the
// only way migration 0125's `entity_id NOT NULL` is in scope. A hand-built
// fixture that declares the table with no NOT NULL is how this class of defect
// survives.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// publishCopyToken mints the approval token that skips the inline validation
// gate, as the UI does after a separate validate call.
//
// It is MINTED rather than written down, for the reason catalogMirrorToken
// gives: the token is a signed grant bound to the version, so a literal string
// is no longer a token at all (issue 855).
func publishCopyToken(t *testing.T, pool *pgxpool.Pool, versionID objectids.ApplicationVersionID) string {
	t.Helper()
	return eliteacore.NewHandler(pool).PublishValidationTokenFor(
		context.Background(), "p_00000000000000000000000000000001", versionID)
}

// publishCopyFixture is one agent in p_00000000000000000000000000000001 with one toolkit attached to its
// single draft version.
type publishCopyFixture struct {
	appID         objectids.ApplicationID
	versionID     objectids.ApplicationVersionID
	toolID        objectids.ToolkitID
	selectedTools string
}

// TestPublishCarriesToolAttachments is the acceptance test #331 asks for on the
// publish half: publish an agent that HAS a tool attachment, then prove the
// copied row survives with the correct entity_type.
func TestPublishCarriesToolAttachments(t *testing.T) {
	pool := newPublishCopyPool(t)
	fixture := seedPublishCopyFixture(t, pool)
	router := publishCopyRouter(eliteacore.NewHandler(pool))

	recorder := publishCopyDo(t, router, fixture.versionID, map[string]any{
		"version_name":     "v-one",
		"validation_token": publishCopyToken(t, pool, fixture.versionID),
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("publish status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	var response struct {
		PublicVersionID string `json:"public_version_id"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode publish response %q: %v", recorder.Body.String(), err)
	}
	publishedVersionID, err := objectids.ParseApplicationVersionID(response.PublicVersionID)
	if err != nil {
		t.Fatalf("publish returned public_version_id %q: %v", response.PublicVersionID, err)
	}
	if publishedVersionID == fixture.versionID {
		t.Fatalf("publish returned the source version %s", publishedVersionID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var status string
	if err := pool.QueryRow(ctx, `
SELECT status FROM p_00000000000000000000000000000001.application_versions WHERE id = $1`, publishedVersionID).Scan(&status); err != nil {
		t.Fatalf("published version %s does not exist: %v", publishedVersionID, err)
	}
	if status != "published" {
		t.Errorf("published version status = %q, want %q", status, "published")
	}

	var toolID objectids.ToolkitID
	var entityID objectids.ApplicationID
	var entityType, selectedTools string
	if err := pool.QueryRow(ctx, `
SELECT tool_id, entity_id, entity_type, COALESCE(selected_tools::text, '')
FROM p_00000000000000000000000000000001.entity_tool_mapping WHERE entity_version_id = $1`, publishedVersionID).
		Scan(&toolID, &entityID, &entityType, &selectedTools); err != nil {
		t.Fatalf("published version carries no tool attachment: %v", err)
	}
	if toolID != fixture.toolID {
		t.Errorf("copied tool_id = %s, want %s", toolID, fixture.toolID)
	}
	// The publish clone keeps the source application_id, so the published
	// version belongs to the same agent and entity_id must still name it. The
	// chat read joins on it (internal/db/queries/agent_chat.sql:107).
	if entityID != fixture.appID {
		t.Errorf("copied entity_id = %s, want the owning application %s", entityID, fixture.appID)
	}
	if entityType != "agent" {
		t.Errorf("copied entity_type = %q, want %q", entityType, "agent")
	}
	// Dropping selected_tools silently re-enables every tool in the toolkit.
	if selectedTools != fixture.selectedTools {
		t.Errorf("copied selected_tools = %q, want %q", selectedTools, fixture.selectedTools)
	}
}

// TestPublishReportsAFailedToolCopy proves the error is no longer discarded.
// The copy ran as `_, _ = h.pool.Exec(...)`, so a permanently failing statement
// was indistinguishable from a working one: the caller got 200 and a published
// agent with no toolkits. The caller must now see the failure, and the publish
// must leave no published version behind to retry around.
func TestPublishReportsAFailedToolCopy(t *testing.T) {
	pool := newPublishCopyPool(t)
	fixture := seedPublishCopyFixture(t, pool)
	router := publishCopyRouter(eliteacore.NewHandler(pool))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Make the tool-mapping copy the statement that fails, and leave the version
	// clone before it untouched. The seeded row satisfies this constraint; every
	// copied row carries another entity_version_id and cannot.
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
ALTER TABLE p_00000000000000000000000000000001.entity_tool_mapping ADD CONSTRAINT copy_must_fail CHECK (entity_version_id = '%s')`,
		fixture.versionID)); err != nil {
		t.Fatalf("install failing constraint: %v", err)
	}

	recorder := publishCopyDo(t, router, fixture.versionID, map[string]any{
		"version_name":     "v-one",
		"validation_token": publishCopyToken(t, pool, fixture.versionID),
	})
	if recorder.Code == http.StatusOK {
		t.Fatalf("publish reported success while the tool copy failed: %s", recorder.Body.String())
	}

	var publishedVersions int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FROM p_00000000000000000000000000000001.application_versions WHERE application_id = $1 AND status = 'published'`,
		fixture.appID).Scan(&publishedVersions); err != nil {
		t.Fatal(err)
	}
	if publishedVersions != 0 {
		t.Fatalf("failed publish left %d published versions behind", publishedVersions)
	}

	// The source version must still hold its own attachment.
	var toolID objectids.ToolkitID
	if err := pool.QueryRow(ctx, `
SELECT tool_id FROM p_00000000000000000000000000000001.entity_tool_mapping WHERE entity_version_id = $1`, fixture.versionID).Scan(&toolID); err != nil {
		t.Fatalf("failed publish detached the source toolkit: %v", err)
	}
	if toolID != fixture.toolID {
		t.Fatalf("source tool_id = %s, want the untouched %s", toolID, fixture.toolID)
	}
}

/* ── helpers ───────────────────────────────────────────────────────────── */

func publishCopyRouter(handler *eliteacore.Handler) chi.Router {
	router := chi.NewRouter()
	router.Post("/elitea_core/publish/prompt_lib/{projectID}/{versionID}", handler.Publish)
	return router
}

func publishCopyDo(t *testing.T, router chi.Router, versionID objectids.ApplicationVersionID, body any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	target := fmt.Sprintf("/elitea_core/publish/prompt_lib/00000000-0000-0000-0000-000000000001/%s", versionID)
	request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

// seedPublishCopyFixture creates the agent, its draft version and one toolkit,
// and attaches the toolkit through the five-column shape the production writers
// use (internal/api/v2/toolkits/handler.go:818).
func seedPublishCopyFixture(t *testing.T, pool *pgxpool.Pool) publishCopyFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	fixture := publishCopyFixture{selectedTools: `["get_issue", "create_issue"]`}
	database := dbtest.On(pool)
	agent := database.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{
		Name: "fixture agent", Description: "seeded", VersionName: "latest", Type: "agent", Instructions: "do the thing"})
	fixture.appID, fixture.versionID = agent.ID, agent.VersionID
	fixture.toolID = database.SeedToolkit(t, dbtest.DefaultProject, dbtest.ToolkitSeed{Name: "fixture toolkit"})
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, selected_tools, created_at)
VALUES ($1, $2, 'agent', $3, $4::jsonb, now() AT TIME ZONE 'UTC')`, fixture.versionID, fixture.appID, fixture.toolID, fixture.selectedTools); err != nil {
		t.Fatalf("seed tool attachment: %v", err)
	}
	// Read selected_tools back in the database's own normalization so the
	// assertion after the publish compares like with like.
	if err := pool.QueryRow(ctx, `
SELECT selected_tools::text FROM p_00000000000000000000000000000001.entity_tool_mapping WHERE entity_version_id = $1`, fixture.versionID).
		Scan(&fixture.selectedTools); err != nil {
		t.Fatalf("read back seeded selected_tools: %v", err)
	}
	return fixture
}

// newPublishCopyPool opens an isolated database on the server named by
// ELITEA_TEST_DATABASE_URL and applies the production migration chain to it.
func newPublishCopyPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := newConvertedPool(t, 2)
	// Guard the point of the exercise: if the corpus stopped delivering the NOT
	// NULL columns, these tests would pass against a schema that cannot
	// reproduce the defect.
	assertPublishCopyNotNullColumns(t, pool)
	return pool
}

func assertPublishCopyNotNullColumns(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, column := range []string{"entity_id", "entity_type"} {
		var notNull bool
		if err := pool.QueryRow(ctx, `
SELECT attnotnull FROM pg_attribute
WHERE attrelid = 'p_00000000000000000000000000000001.entity_tool_mapping'::regclass AND attname = $1 AND NOT attisdropped`,
			column).Scan(&notNull); err != nil {
			t.Fatalf("read p_00000000000000000000000000000001.entity_tool_mapping.%s: %v", column, err)
		}
		if !notNull {
			t.Fatalf("p_00000000000000000000000000000001.entity_tool_mapping.%s is not NOT NULL — the migration corpus no longer reproduces the defect", column)
		}
	}
}
