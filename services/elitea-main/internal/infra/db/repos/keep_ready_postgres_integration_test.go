package repos

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/toolrelation"
)

// "Keep ready" of a toolkit link (ADR-0073, issue 4812): the column on
// entity_tool_mapping, how a save states or leaves it, how a copy of a version
// carries it, and how a run reads the toolkits kept ready in the order of the
// agent page.

const keepReadySchema = "p_00000000000000000000000000000001"

func seedKeepReadyToolkit(t *testing.T, ctx context.Context, pool *pgxpool.Pool, name, toolType string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(ctx, `
		INSERT INTO `+keepReadySchema+`.elitea_tools (name, type, owner_id, author_id, created_at)
		VALUES ($1, $2, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC')
		RETURNING id::text`, name, toolType).Scan(&id); err != nil {
		t.Fatalf("seed toolkit %s: %v", name, err)
	}
	return id
}

func keepReadyOf(t *testing.T, ctx context.Context, pool *pgxpool.Pool, version, toolkit string) bool {
	t.Helper()
	var on bool
	if err := pool.QueryRow(ctx, `SELECT keep_ready FROM `+keepReadySchema+`.entity_tool_mapping WHERE entity_version_id = $1::uuid AND tool_id = $2::uuid`,
		version, toolkit).Scan(&on); err != nil {
		t.Fatalf("read keep_ready: %v", err)
	}
	return on
}

func TestKeepReadyPostgres_AttachStatesOrLeavesTheValue(t *testing.T) {
	repo, pool := newApplicationsTestRepo(t)
	ctx := testContext(t)
	seedUser(t, pool, 1, "one@elitea.ai")
	app := createTestApplication(t, repo, "keep-ready-attach", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base"})
	version := app.Versions[0].ID
	toolkit := seedKeepReadyToolkit(t, ctx, pool, "github-kept", "github")
	on, off := true, false
	attach := func(selected []byte, keep *bool) {
		t.Helper()
		if err := toolrelation.Attach(ctx, pool, keepReadySchema, version, app.ID, toolrelation.EntityType, toolkit, selected, keep); err != nil {
			t.Fatalf("attach: %v", err)
		}
	}

	// A new link with no statement is off: the default.
	attach(nil, nil)
	if keepReadyOf(t, ctx, pool, version, toolkit) {
		t.Fatal("a new link starts with Keep ready on")
	}
	attach([]byte(`["a"]`), &on)
	if !keepReadyOf(t, ctx, pool, version, toolkit) {
		t.Fatal("stating true did not set Keep ready")
	}
	// An older client sends a selection and no value: the stored one stays.
	attach([]byte(`["a","b"]`), nil)
	if !keepReadyOf(t, ctx, pool, version, toolkit) {
		t.Fatal("a save that states no value changed Keep ready")
	}
	// ...and an attach with nothing to say at all leaves it too.
	attach(nil, nil)
	if !keepReadyOf(t, ctx, pool, version, toolkit) {
		t.Fatal("an attach with no statement changed Keep ready")
	}
	attach(nil, &off)
	if keepReadyOf(t, ctx, pool, version, toolkit) {
		t.Fatal("stating false did not clear Keep ready")
	}
}

func TestKeepReadyPostgres_ACopyOfAVersionKeepsIt(t *testing.T) {
	repo, pool := newApplicationsTestRepo(t)
	ctx := testContext(t)
	seedUser(t, pool, 1, "one@elitea.ai")
	app := createTestApplication(t, repo, "keep-ready-copy", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base"})
	kept := seedKeepReadyToolkit(t, ctx, pool, "kept", "github")
	plain := seedKeepReadyToolkit(t, ctx, pool, "plain", "jira")
	on := true
	for _, link := range []struct {
		toolkit string
		keep    *bool
	}{{kept, &on}, {plain, nil}} {
		if err := toolrelation.Attach(ctx, pool, keepReadySchema, app.Versions[0].ID, app.ID, toolrelation.EntityType, link.toolkit, nil, link.keep); err != nil {
			t.Fatalf("attach: %v", err)
		}
	}

	copied, err := repo.CreateVersion(ctx, testProjectID, app.ID, applications.Version{
		Name: "copy", AuthorID: objectids.UserIDFromTestNumber(1), CopyToolsFromVersionID: mustVersionID(t, app.Versions[0].ID),
	})
	if err != nil {
		t.Fatalf("create version: %v", err)
	}
	if !keepReadyOf(t, ctx, pool, copied.ID, kept) {
		t.Error("the copy lost Keep ready of the kept toolkit")
	}
	if keepReadyOf(t, ctx, pool, copied.ID, plain) {
		t.Error("the copy turned Keep ready on for a toolkit that was not kept")
	}
}

func TestKeepReadyPostgres_ARunReadsTheKeptToolkitsInPageOrder(t *testing.T) {
	repo, pool := newApplicationsTestRepo(t)
	ctx := testContext(t)
	seedUser(t, pool, 1, "one@elitea.ai")
	app := createTestApplication(t, repo, "keep-ready-run", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base"})
	version := app.Versions[0].ID
	on, off := true, false
	// Page order is the order of the links: second, first, third.
	second := seedKeepReadyToolkit(t, ctx, pool, "second", "github")
	first := seedKeepReadyToolkit(t, ctx, pool, "first", "jira")
	third := seedKeepReadyToolkit(t, ctx, pool, "third", "confluence")
	notKept := seedKeepReadyToolkit(t, ctx, pool, "not-kept", "slack")
	for _, link := range []struct {
		toolkit string
		keep    *bool
	}{{second, &on}, {notKept, &off}, {first, &on}, {third, &on}} {
		if err := toolrelation.Attach(ctx, pool, keepReadySchema, version, app.ID, toolrelation.EntityType, link.toolkit, nil, link.keep); err != nil {
			t.Fatalf("attach: %v", err)
		}
	}
	// An agent used as a tool is never a kept toolkit, whatever the column says.
	agentTool := seedKeepReadyToolkit(t, ctx, pool, "sub-agent", "application")
	if err := toolrelation.Attach(ctx, pool, keepReadySchema, version, app.ID, toolrelation.EntityType, agentTool, nil, &on); err != nil {
		t.Fatalf("attach: %v", err)
	}

	got, err := readKeepReadyToolkits(ctx, pgxExecutor{queryer: pool}, keepReadySchema, mustVersionID(t, version))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if want := []string{"second", "first", "third"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kept toolkits = %v, want %v", got, want)
	}
}

// The REST save of a version merges its meta key by key, so a client that
// sends a meta without keep_ready_modules does not clear the modules kept
// ready, and an explicit empty list does (ADR-0073).
func TestKeepReadyPostgres_AMetaWithoutTheModulesKeepsThem(t *testing.T) {
	repo, pool := newApplicationsTestRepo(t)
	ctx := testContext(t)
	seedUser(t, pool, 1, "one@elitea.ai")
	app := createTestApplication(t, repo, "keep-ready-meta", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base"})
	version := app.Versions[0].ID
	modulesOf := func() string {
		t.Helper()
		var modules string
		if err := pool.QueryRow(ctx, `SELECT COALESCE(meta -> 'keep_ready_modules', 'null'::jsonb)::text FROM `+keepReadySchema+`.application_versions WHERE id = $1::uuid`, version).Scan(&modules); err != nil {
			t.Fatalf("read meta: %v", err)
		}
		return modules
	}
	save := func(meta map[string]any) {
		t.Helper()
		if _, err := repo.UpdateVersion(ctx, testProjectID, app.ID, version, applications.Version{Meta: meta}); err != nil {
			t.Fatalf("update version: %v", err)
		}
	}

	save(map[string]any{"keep_ready_modules": []any{"planner", "attachments"}})
	if got := modulesOf(); got != `["planner", "attachments"]` {
		t.Fatalf("modules = %s", got)
	}
	save(map[string]any{"notes": "an older client"})
	if got := modulesOf(); got != `["planner", "attachments"]` {
		t.Fatalf("a meta without the key changed the modules: %s", got)
	}
	save(map[string]any{"keep_ready_modules": []any{}})
	if got := modulesOf(); got != `[]` {
		t.Fatalf("an explicit empty list did not clear them: %s", got)
	}
}
