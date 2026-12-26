package eliteacore_test

// The agent file routes on a real database (ADR-0070, issues 4562 to 4565 and
// 4571): the key, the plan that writes nothing, the apply that writes a draft
// and nothing else, every refusal one by one, and the lock that keeps a
// publish, a tag, a webhook or a schedule out of an apply.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

const (
	afProject = "00000000-0000-0000-0000-000000000001"
	afSchema  = "p_00000000000000000000000000000001"
)

// afGrants is the test double of the webhook grants table: the ids of the
// webhooks that hold an active grant. MARKER: it stands in for
// inbound_webhook_grants (tenant 0279, the webhook grants branch) until that
// table is on main; see TestAgentFileApplyRefusesAGrantedWebhookOnTheRealTable.
type afGrants map[string]bool

func (g afGrants) ActiveGrantWebhooks(_ context.Context, _ eliteacore.Querier, _ string, _ objectids.ApplicationVersionID) (map[string]bool, error) {
	return g, nil
}

// afAllPermissions are the permissions the agent file routes ask for by hand.
var afAllPermissions = []string{
	"models.applications.application.details", "models.applications.version.details",
	"models.applications.applications.create", "models.applications.application.update",
	"models.applications.versions.create", "models.applications.version.update",
	"models.applications.tools.create", "models.applications.tool.patch",
}

// afResolver grants the caller every permission the handler asks for by hand,
// or the ones the test names (env.holds).
type afResolver struct{ env *afEnv }

func (r afResolver) ResolvePermissions(_ context.Context, _ auth.User, _, _ string) (auth.PermissionResolution, error) {
	held := afAllPermissions
	if r.env.holds != nil {
		held = r.env.holds
	}
	return auth.PermissionResolution{UserID: importLinkPrincipal, Permissions: held}, nil
}

// without makes the caller hold every permission but the named ones.
func (e *afEnv) without(names ...string) {
	e.holds = []string{}
	for _, permission := range afAllPermissions {
		keep := true
		for _, name := range names {
			if permission == name {
				keep = false
			}
		}
		if keep {
			e.holds = append(e.holds, permission)
		}
	}
}

type afEnv struct {
	t       *testing.T
	pool    *pgxpool.Pool
	router  chi.Router
	user    auth.User
	handler *eliteacore.Handler
	// holds replaces the permissions of the caller when set.
	holds []string
}

func newAFEnv(t *testing.T, options ...eliteacore.Option) *afEnv {
	t.Helper()
	pool := newImportLinkPool(t)
	env := &afEnv{t: t, pool: pool, user: auth.User{ID: importLinkPrincipal.String()}}
	env.handler = eliteacore.NewHandler(pool, append([]eliteacore.Option{eliteacore.WithPermissionResolver(afResolver{env})}, options...)...)
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), env.user)))
		})
	})
	router.Post("/elitea_core/agent_file_plan/prompt_lib/{projectID}", env.handler.PlanAgentFile)
	router.Post("/elitea_core/agent_file_apply/prompt_lib/{projectID}", env.handler.ApplyAgentFile)
	router.Get("/elitea_core/export_import/prompt_lib/{projectID}/{entityID}", env.handler.ExportImportGet)
	router.Post("/elitea_core/import_wizard/prompt_lib/{projectID}", env.handler.ExportImportPost)
	mountVersionSave(router, pool)
	env.router = router
	return env
}

// afFile builds an agent file. extra is more front matter, in YAML.
func afFile(key, name, body, extra string) string {
	head := "---\nschema: elitea.agent/v1\n"
	if key != "" {
		head += "key: " + key + "\n"
	}
	return head + "name: " + name + "\ndescription: a test agent\nmodel: gpt-4o\ntemperature: 0.5\nagent_type: agent\n" + extra + "---\n\n" + body + "\n"
}

func (e *afEnv) send(route string, text string, flags map[string]any) (int, map[string]any) {
	e.t.Helper()
	body := map[string]any{"file": map[string]any{"name": "a.agent.md", "content_base64": base64.StdEncoding.EncodeToString([]byte(text))}}
	for key, value := range flags {
		body[key] = value
	}
	recorder := sendJSON(e.t, e.router, http.MethodPost, "/elitea_core/"+route+"/prompt_lib/"+afProject, body)
	var decoded map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		e.t.Fatalf("%s: the answer is not JSON (%d): %s", route, recorder.Code, recorder.Body)
	}
	return recorder.Code, decoded
}

func (e *afEnv) plan(text string, flags map[string]any) (int, map[string]any) {
	return e.send("agent_file_plan", text, flags)
}

func (e *afEnv) apply(text string, flags map[string]any) (int, map[string]any) {
	return e.send("agent_file_apply", text, flags)
}

func (e *afEnv) exec(sql string, args ...any) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := e.pool.Exec(ctx, sql, args...); err != nil {
		e.t.Fatalf("exec %q: %v", sql, err)
	}
}

func (e *afEnv) count(sql string, args ...any) int {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var n int
	if err := e.pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

func (e *afEnv) text(sql string, args ...any) string {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out *string
	if err := e.pool.QueryRow(ctx, sql, args...).Scan(&out); err != nil {
		e.t.Fatalf("read %q: %v", sql, err)
	}
	if out == nil {
		return ""
	}
	return *out
}

// state is everything an apply must not touch, as one string.
func (e *afEnv) untouched() string {
	return strings.Join([]string{
		e.text(`SELECT string_agg(id::text || status, ',' ORDER BY id) FROM ` + afSchema + `.application_versions WHERE status <> 'draft'`),
		e.text(`SELECT string_agg(id::text || name || type || settings::text, ',' ORDER BY id) FROM ` + afSchema + `.elitea_tools`),
		e.text(`SELECT string_agg(version_id::text || tag_id::text, ',' ORDER BY version_id, tag_id) FROM ` + afSchema + `.application_version_tag_association`),
		e.text(`SELECT string_agg(id::text || owner_id::text, ',' ORDER BY id) FROM ` + afSchema + `.applications`),
		e.text(`SELECT string_agg(application_id::text || risk_tier, ',' ORDER BY application_id) FROM elitea_lifecycle.agent_registry`),
	}, "|")
}

func problemCodes(body map[string]any) []string {
	var codes []string
	items, _ := body["problems"].([]any)
	for _, item := range items {
		problem, _ := item.(map[string]any)
		codes = append(codes, problem["code"].(string))
	}
	return codes
}

func hasCode(body map[string]any, code string) bool {
	for _, got := range problemCodes(body) {
		if got == code {
			return true
		}
	}
	return false
}

func (e *afEnv) mustApply(text string, flags map[string]any) map[string]any {
	e.t.Helper()
	status, body := e.apply(text, flags)
	if status != http.StatusOK {
		e.t.Fatalf("apply: %d %v", status, body)
	}
	return body
}

// currentRevision is the revision a plan names for the file.
func (e *afEnv) currentRevision(text string) int {
	e.t.Helper()
	_, plan := e.plan(text, nil)
	value, _ := plan["current_revision"].(float64)
	return int(value)
}

// seedWebEdit changes the version the way the editor does.
func (e *afEnv) webEdit(versionID, appID, instructions string) {
	e.t.Helper()
	id, _ := objectids.Param[objectids.ApplicationVersionID](versionID)
	if recorder := putVersion(e.t, e.router, appID, id, map[string]any{"instructions": instructions}); recorder.Code != http.StatusCreated {
		e.t.Fatalf("web edit: %d %s", recorder.Code, recorder.Body)
	}
}

func afStr(body map[string]any, key string) string {
	value, _ := body[key].(string)
	return value
}

func TestAgentFileApplyCreatesADraftAndTheRoundTripIsANoop(t *testing.T) {
	env := newAFEnv(t)
	file := afFile("scout", "Scout", "Answer briefly.", "tags: []\n")

	status, plan := env.plan(file, nil)
	if status != 200 || plan["action"] != "create" || len(problemCodes(plan)) != 0 {
		t.Fatalf("plan of a new agent: %d %v", status, plan)
	}
	if env.count(`SELECT count(*) FROM `+afSchema+`.applications WHERE name = 'Scout'`) != 0 {
		t.Fatal("the plan wrote an agent")
	}

	applied := env.mustApply(file, nil)
	if applied["action"] != "created" {
		t.Fatalf("apply: %v", applied)
	}
	appID, versionID := afStr(applied, "application_id"), afStr(applied, "version_id")
	if got := env.text(`SELECT "key" FROM `+afSchema+`.applications WHERE id = $1`, appID); got != "scout" {
		t.Fatalf("the key = %q", got)
	}
	if got := env.text(`SELECT status FROM `+afSchema+`.application_versions WHERE id = $1`, versionID); got != "draft" {
		t.Fatalf("the version is %q, want draft", got)
	}
	if got := env.text(`SELECT origin FROM elitea_lifecycle.version_revisions WHERE application_version_id = $1 ORDER BY revision DESC LIMIT 1`, versionID); got != "apply" {
		t.Fatalf("the revision origin = %q", got)
	}

	// Export, plan, apply: nothing to do.
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/elitea_core/export_import/prompt_lib/"+afProject+"/"+appID+"?format=md&include_nested=false", nil)
	env.router.ServeHTTP(recorder, request)
	if recorder.Code != 200 {
		t.Fatalf("export: %d %s", recorder.Code, recorder.Body)
	}
	exported := recorder.Body.String()
	if !strings.Contains(exported, "key: scout") {
		t.Fatalf("the export has no key:\n%s", exported)
	}
	status, plan = env.plan(exported, nil)
	if status != 200 || plan["action"] != "noop" || len(problemCodes(plan)) != 0 {
		t.Fatalf("plan of the exported file: %d %v", status, plan)
	}
	if changes, _ := plan["changes"].([]any); len(changes) != 0 {
		t.Fatalf("the round trip has changes: %v", changes)
	}
	before := env.count(`SELECT count(*) FROM elitea_lifecycle.version_revisions WHERE application_version_id = $1`, versionID)
	applied = env.mustApply(exported, map[string]any{"expected_revision": plan["current_revision"]})
	if applied["action"] != "noop" {
		t.Fatalf("apply of the exported file: %v", applied)
	}
	if env.count(`SELECT count(*) FROM elitea_lifecycle.version_revisions WHERE application_version_id = $1`, versionID) != before {
		t.Fatal("a noop apply wrote a revision")
	}

	// A change is an update in place, one revision, with the plan recorded.
	changed := afFile("scout", "Scout", "Answer in one line.", "tags: []\n")
	_, plan = env.plan(changed, nil)
	if plan["action"] != "update" || len(plan["changes"].([]any)) == 0 {
		t.Fatalf("plan of a change: %v", plan)
	}
	revision := plan["current_revision"]
	applied = env.mustApply(changed, map[string]any{"expected_revision": revision})
	if applied["action"] != "updated" || afStr(applied, "version_id") != versionID {
		t.Fatalf("apply of a change: %v", applied)
	}
	if got := env.text(`SELECT instructions FROM `+afSchema+`.application_versions WHERE id = $1`, versionID); got != "Answer in one line." {
		t.Fatalf("instructions = %q", got)
	}
	if got := env.text(`SELECT apply_record->>'digest' FROM elitea_lifecycle.version_revisions WHERE application_version_id = $1 AND origin = 'apply' ORDER BY revision DESC LIMIT 1`, versionID); got == "" {
		t.Fatal("the apply recorded no digest")
	}
}

func TestAgentFilePlanWritesNothing(t *testing.T) {
	env := newAFEnv(t)
	env.mustApply(afFile("kept", "Kept", "one", ""), nil)
	tables := []string{
		afSchema + ".applications", afSchema + ".application_versions", afSchema + ".application_variables",
		afSchema + ".elitea_tools", afSchema + ".entity_tool_mapping", "elitea_lifecycle.version_revisions",
	}
	snapshot := func() []int {
		var counts []int
		for _, table := range tables {
			counts = append(counts, env.count(`SELECT count(*) FROM `+table))
		}
		return counts
	}
	before := snapshot()
	for _, file := range []string{
		afFile("kept", "Kept", "two", "variables:\n  - name: topic\n    value: x\n"),
		afFile("another", "Another", "new", "toolkits:\n  - toolkit: made\n    type: github\n"),
		afFile("kept", "Kept", "one", "version: second\n"),
	} {
		if status, body := env.plan(file, nil); status != 200 {
			t.Fatalf("plan: %d %v", status, body)
		}
	}
	after := snapshot()
	for i := range before {
		if before[i] != after[i] {
			t.Fatalf("the plan changed %s: %d -> %d", tables[i], before[i], after[i])
		}
	}
}

func TestAgentFileKeyRefusals(t *testing.T) {
	env := newAFEnv(t)
	for name, tc := range map[string]struct{ file, code string }{
		"no key":       {afFile("", "A", "x", ""), "key_missing"},
		"upper case":   {afFile("Scout", "A", "x", ""), "key_invalid"},
		"a space":      {afFile(`"my key"`, "A", "x", ""), "key_invalid"},
		"too long":     {afFile(strings.Repeat("a", 65), "A", "x", ""), "key_invalid"},
		"no name":      {strings.Replace(afFile("k", "A", "x", ""), "name: A\n", "", 1), "name_missing"},
		"other schema": {strings.Replace(afFile("k", "A", "x", ""), "elitea.agent/v1", "elitea.agent/v9", 1), "schema_unsupported"},
	} {
		t.Run(name, func(t *testing.T) {
			status, body := env.apply(tc.file, nil)
			if status != 422 || body["code"] != tc.code {
				t.Fatalf("%d %v, want 422 %s", status, body, tc.code)
			}
		})
	}
	// A file that is not a file.
	if status, body := env.apply("no front matter", nil); status != 422 || body["code"] != "file_unreadable" {
		t.Fatalf("%d %v", status, body)
	}
	if env.count(`SELECT count(*) FROM `+afSchema+`.applications`) != 0 {
		t.Fatal("a refused file wrote an agent")
	}
}

func TestAgentFileKeyIsUniqueAndACopyHasNone(t *testing.T) {
	env := newAFEnv(t)
	first := env.mustApply(afFile("one", "One", "x", ""), nil)
	// The unique index holds even when nothing else does.
	ctx := context.Background()
	_, err := env.pool.Exec(ctx, `INSERT INTO `+afSchema+`.applications (name, owner_id, "key", created_at, updated_at)
		VALUES ('Twin', $1, 'one', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`, afProject)
	var pgErr *pgconn.PgError
	if err == nil || !errorsAs(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("a second agent took the key: %v", err)
	}
	// Import of the JSON export is a copy: it has no key.
	recorder := httptest.NewRecorder()
	env.router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
		"/elitea_core/export_import/prompt_lib/"+afProject+"/"+afStr(first, "application_id"), nil))
	var document map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &document)
	applications := document["applications"].([]any)
	if applications[0].(map[string]any)["key"] != "one" {
		t.Fatalf("the JSON export has no key: %v", applications[0])
	}
	imported := sendJSON(t, env.router, http.MethodPost, "/elitea_core/import_wizard/prompt_lib/"+afProject, document)
	if imported.Code/100 != 2 {
		t.Fatalf("import: %d %s", imported.Code, imported.Body)
	}
	if env.count(`SELECT count(*) FROM `+afSchema+`.applications WHERE name = 'One'`) != 2 {
		t.Fatalf("the import made no copy: %s", imported.Body)
	}
	if env.count(`SELECT count(*) FROM `+afSchema+`.applications WHERE name = 'One' AND "key" IS NULL`) != 1 {
		t.Fatal("the copy carries the key")
	}
}

func errorsAs(err error, target **pgconn.PgError) bool {
	for err != nil {
		if pg, ok := err.(*pgconn.PgError); ok {
			*target = pg
			return true
		}
		unwrapped, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapped.Unwrap()
	}
	return false
}

func TestAgentFileAdopt(t *testing.T) {
	env := newAFEnv(t)
	seeded := dbtest.On(env.pool).SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "Legacy", VersionName: "base", Instructions: "old"})
	file := afFile("legacy", "Legacy", "new", "")

	status, body := env.apply(file, nil)
	if status != 409 || body["code"] != "adopt_needed" {
		t.Fatalf("without adopt: %d %v", status, body)
	}
	if env.count(`SELECT count(*) FROM `+afSchema+`.applications WHERE "key" IS NOT NULL`) != 0 {
		t.Fatal("a refused apply set a key")
	}
	_, plan := env.plan(file, map[string]any{"adopt": true})
	if plan["adopt"] != true || plan["action"] != "update" {
		t.Fatalf("plan with adopt: %v", plan)
	}
	applied := env.mustApply(file, map[string]any{"adopt": true, "force": true})
	if afStr(applied, "application_id") != seeded.ID.String() {
		t.Fatalf("adopt bound another agent: %v", applied)
	}
	if got := env.text(`SELECT "key" FROM `+afSchema+`.applications WHERE id = $1`, seeded.ID); got != "legacy" {
		t.Fatalf("key = %q", got)
	}

	// Two agents of one name cannot be adopted; none cannot either.
	dbtest.On(env.pool).SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "Twin", VersionName: "base"})
	dbtest.On(env.pool).SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "Twin", VersionName: "base"})
	if status, body = env.apply(afFile("twin", "Twin", "x", ""), map[string]any{"adopt": true}); status != 409 || body["code"] != "adopt_ambiguous" {
		t.Fatalf("two of one name: %d %v", status, body)
	}
	if status, body = env.apply(afFile("ghost", "Ghost", "x", ""), map[string]any{"adopt": true}); status != 409 || body["code"] != "adopt_ambiguous" {
		t.Fatalf("none of that name: %d %v", status, body)
	}
	// The key is held by one agent; another of the same name may not take it.
	dbtest.On(env.pool).SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "Legacy", VersionName: "base"})
	if status, body = env.apply(file, map[string]any{"adopt": true}); status != 409 || body["code"] != "key_conflict" {
		t.Fatalf("adopt over a held key: %d %v", status, body)
	}
}

func TestAgentFileRefusesPublishedTaggedAndTagDifferences(t *testing.T) {
	env := newAFEnv(t)
	applied := env.mustApply(afFile("gate", "Gate", "one", ""), nil)
	versionID := afStr(applied, "version_id")
	file := afFile("gate", "Gate", "two", "")
	untouched := env.untouched()

	// Published.
	env.exec(`UPDATE `+afSchema+`.application_versions SET status = 'published' WHERE id = $1`, versionID)
	published := env.untouched()
	if status, body := env.apply(file, map[string]any{"force": true}); status != 409 || body["code"] != "published_version" {
		t.Fatalf("published: %d %v", status, body)
	}
	if env.untouched() != published || env.text(`SELECT instructions FROM `+afSchema+`.application_versions WHERE id = $1`, versionID) != "one" {
		t.Fatal("a refused apply changed a published version")
	}
	env.exec(`UPDATE `+afSchema+`.application_versions SET status = 'draft' WHERE id = $1`, versionID)

	// Tagged.
	env.exec(`INSERT INTO ` + afSchema + `.tags (name) VALUES ('release')`)
	env.exec(`INSERT INTO `+afSchema+`.application_version_tag_association (version_id, tag_id) SELECT $1, id FROM `+afSchema+`.tags WHERE name = 'release'`, versionID)
	status, body := env.apply(file, map[string]any{"force": true})
	if status != 422 && status != 409 {
		t.Fatalf("tagged: %d %v", status, body)
	}
	if !hasCode(body, "tagged_version") || !hasCode(body, "tags_differ") {
		t.Fatalf("tagged version, file without the tag: %v", problemCodes(body))
	}
	withTag := afFile("gate", "Gate", "two", "tags:\n  - release\n")
	if status, body = env.apply(withTag, map[string]any{"force": true}); status != 409 || body["code"] != "tagged_version" {
		t.Fatalf("tagged, same tags: %d %v", status, body)
	}
	if env.text(`SELECT instructions FROM `+afSchema+`.application_versions WHERE id = $1`, versionID) != "one" {
		t.Fatal("a refused apply changed a tagged version")
	}
	_ = untouched
}

func TestAgentFileLiveBindings(t *testing.T) {
	grants := afGrants{}
	env := newAFEnv(t, eliteacore.WithWebhookGrantReader(grants))
	file := func(body string) string { return afFile("live", "Live", body, "") }
	applied := env.mustApply(file("v0"), nil)
	appID, versionID := afStr(applied, "application_id"), afStr(applied, "version_id")
	n := 0

	webhook := func(state string) string {
		n++
		extra := ""
		switch state {
		case "revoked":
			extra = ", revoked_at = now()"
		case "suspended":
			extra = ", suspended_at = now()"
		}
		var id string
		ctx := context.Background()
		if err := env.pool.QueryRow(ctx, `INSERT INTO `+afSchema+`.inbound_webhooks
			(id, name, application_id, version_id, target_kind, owner_id, secret_name, secret_hash, created_by, state)
			VALUES (gen_random_uuid(), $1, $2, $3, 'agent', $4, 's', decode(repeat('ab', 32), 'hex'), $4, 'active') RETURNING id::text`,
			"hook"+string(rune('a'+n)), appID, versionID, importLinkPrincipal).Scan(&id); err != nil {
			t.Fatalf("webhook: %v", err)
		}
		if state != "active" {
			env.exec(`UPDATE `+afSchema+`.inbound_webhooks SET state = $2`+extra+` WHERE id = $1::uuid`, id, state)
		}
		return id
	}
	reset := func() {
		env.exec(`DELETE FROM ` + afSchema + `.inbound_webhooks`)
		env.exec(`DELETE FROM ` + afSchema + `.pipeline_schedules`)
		env.exec(`DELETE FROM ` + afSchema + `.pipeline_triggers`)
		env.exec(`DELETE FROM elitea_lifecycle.agent_registry`)
		for key := range grants {
			delete(grants, key)
		}
	}
	attempt := 0
	next := func() string { attempt++; return file("v" + string(rune('0'+attempt))) }

	for _, state := range []string{"active", "paused", "pending_acceptance", "suspended"} {
		t.Run("webhook "+state, func(t *testing.T) {
			reset()
			webhook(state)
			before := env.untouched()
			status, body := env.apply(next(), map[string]any{"force": true})
			if status != 409 || body["code"] != "live_binding" {
				t.Fatalf("%d %v", status, body)
			}
			if env.untouched() != before || !strings.HasPrefix(env.text(`SELECT instructions FROM `+afSchema+`.application_versions WHERE id = $1`, versionID), "v") {
				t.Fatal("state changed")
			}
			if env.text(`SELECT instructions FROM `+afSchema+`.application_versions WHERE id = $1`, versionID) == "v"+string(rune('0'+attempt)) {
				t.Fatal("the refused apply wrote the draft")
			}
		})
	}
	t.Run("a revoked webhook is not live", func(t *testing.T) {
		reset()
		webhook("revoked")
		if status, body := env.apply(next(), map[string]any{"force": true}); status != 200 {
			t.Fatalf("%d %v", status, body)
		}
	})
	t.Run("a schedule", func(t *testing.T) {
		reset()
		env.exec(`INSERT INTO `+afSchema+`.pipeline_schedules (application_id, version_id, cron, active, author_id) VALUES ($1, $2, '0 * * * *', false, $3)`, appID, versionID, importLinkPrincipal)
		if status, body := env.apply(next(), map[string]any{"force": true}); status != 409 || body["code"] != "live_binding" {
			t.Fatalf("%d %v", status, body)
		}
	})
	t.Run("a trigger that is not revoked", func(t *testing.T) {
		reset()
		env.exec(`INSERT INTO `+afSchema+`.pipeline_triggers (application_id, version_id, token_id, token_hash, secret_name, created_by) VALUES ($1, $2, 't1', decode(repeat('cd', 32), 'hex'), 's', $3)`, appID, versionID, importLinkPrincipal)
		if status, body := env.apply(next(), map[string]any{"force": true}); status != 409 || body["code"] != "live_binding" {
			t.Fatalf("%d %v", status, body)
		}
		env.exec(`UPDATE ` + afSchema + `.pipeline_triggers SET revoked_at = now() AT TIME ZONE 'UTC'`)
		if status, body := env.apply(next(), map[string]any{"force": true}); status != 200 {
			t.Fatalf("a revoked trigger: %d %v", status, body)
		}
	})
	t.Run("allow_live at the low tier", func(t *testing.T) {
		reset()
		webhook("active")
		_, plan := env.plan(next(), map[string]any{"allow_live": true})
		override, _ := plan["allow_live"].(map[string]any)
		if override["permitted"] != true || len(problemCodes(plan)) != 0 {
			t.Fatalf("plan: %v", plan)
		}
		if status, body := env.apply(file("lifted"), map[string]any{"force": true, "allow_live": true}); status != 200 {
			t.Fatalf("%d %v", status, body)
		}
		if env.text(`SELECT apply_record->>'allow_live' FROM elitea_lifecycle.version_revisions WHERE application_version_id = $1 AND origin = 'apply' ORDER BY revision DESC LIMIT 1`, versionID) != "true" {
			t.Fatal("allow_live was not recorded")
		}
	})
	t.Run("allow_live does not lift a medium tier", func(t *testing.T) {
		reset()
		webhook("active")
		env.exec(`INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, risk_tier) VALUES ($1, $2, 'medium')`, afProject, appID)
		status, body := env.apply(next(), map[string]any{"force": true, "allow_live": true})
		if status != 409 || body["code"] != "live_binding" {
			t.Fatalf("%d %v", status, body)
		}
		if reason := firstProblem(body)["reason"]; reason != "tier_not_low" {
			t.Fatalf("reason = %v", reason)
		}
	})
	t.Run("allow_live does not lift an active grant", func(t *testing.T) {
		reset()
		id := webhook("active")
		grants[id] = true
		status, body := env.apply(next(), map[string]any{"force": true, "allow_live": true})
		if status != 409 || body["code"] != "live_binding" {
			t.Fatalf("%d %v", status, body)
		}
		if reason := firstProblem(body)["reason"]; reason != "active_grant" {
			t.Fatalf("reason = %v", reason)
		}
	})
}

func firstProblem(body map[string]any) map[string]any {
	items, _ := body["problems"].([]any)
	if len(items) == 0 {
		return map[string]any{}
	}
	problem, _ := items[0].(map[string]any)
	return problem
}

func TestAgentFileDriftAfterAWebEdit(t *testing.T) {
	env := newAFEnv(t)
	file := afFile("drift", "Drift", "from git", "")
	applied := env.mustApply(file, nil)
	appID, versionID := afStr(applied, "application_id"), afStr(applied, "version_id")

	_, plan := env.plan(file, nil)
	if plan["changed_outside_git"] != false {
		t.Fatalf("a fresh apply is changed outside git: %v", plan)
	}
	revision := plan["current_revision"]

	env.webEdit(versionID, appID, "edited in the product")
	_, plan = env.plan(file, nil)
	if plan["changed_outside_git"] != true || !hasCode(plan, "drift") {
		t.Fatalf("plan after a web edit: %v", plan)
	}
	if paths := firstProblem(plan)["paths"]; paths == nil {
		t.Fatalf("drift names no paths: %v", firstProblem(plan))
	}
	status, body := env.apply(file, map[string]any{"expected_revision": revision})
	if status != 409 || body["code"] != "drift" {
		t.Fatalf("apply after a web edit: %d %v", status, body)
	}
	if env.text(`SELECT instructions FROM `+afSchema+`.application_versions WHERE id = $1`, versionID) != "edited in the product" {
		t.Fatal("a refused apply overwrote the web edit")
	}
	// A stale expected_revision is drift too, and a missing one is a 400.
	_, current := env.plan(file, nil)
	if status, body = env.apply(file, map[string]any{"expected_revision": 0}); status != 409 || body["code"] != "drift" {
		t.Fatalf("stale revision: %d %v", status, body)
	}
	if status, body = env.apply(afFile("drift", "Drift", "x", ""), map[string]any{"expected_revision": nil}); status != 409 {
		t.Fatalf("a change after a web edit without force: %d %v", status, body)
	}
	if status, body = env.apply(file, map[string]any{"force": true}); status != 200 || body["action"] != "updated" {
		t.Fatalf("force: %d %v", status, body)
	}
	_ = current

	// A version never edited outside git needs expected_revision.
	other := afFile("drift2", "Drift Two", "a", "")
	env.mustApply(other, nil)
	status, body = env.apply(afFile("drift2", "Drift Two", "b", ""), nil)
	if status != 400 || body["code"] != "expected_revision_required" {
		t.Fatalf("no expected_revision: %d %v", status, body)
	}
}

func TestAgentFileToolkitReferences(t *testing.T) {
	env := newAFEnv(t)
	db := dbtest.On(env.pool)
	shared := db.SeedToolkit(t, dbtest.DefaultProject, dbtest.ToolkitSeed{Name: "shared github", Type: "github"})
	env.exec(`UPDATE `+afSchema+`.elitea_tools SET settings = '{"url": "https://example.invalid", "token": "kept-secret"}'::jsonb WHERE id = $1`, shared)

	ref := afFile("refs", "Refs", "x", "toolkits:\n  - ref: shared github\n    tools: [search]\n")
	applied := env.mustApply(ref, nil)
	tools := env.text(`SELECT selected_tools::text FROM `+afSchema+`.entity_tool_mapping WHERE entity_version_id = $1 AND tool_id = $2`, afStr(applied, "version_id"), shared)
	if !strings.Contains(tools, "search") {
		t.Fatalf("the link carries %q", tools)
	}
	if env.text(`SELECT settings::text FROM `+afSchema+`.elitea_tools WHERE id = $1`, shared) != `{"url": "https://example.invalid", "token": "kept-secret"}` {
		t.Fatal("the referenced toolkit was changed")
	}
	if env.count(`SELECT count(*) FROM `+afSchema+`.elitea_tools`) != 1 {
		t.Fatal("a reference made a toolkit")
	}

	// A file that carries settings for a toolkit that exists does not change it.
	same := afFile("refs", "Refs", "x", "toolkits:\n  - toolkit: shared github\n    type: github\n    settings:\n      url: https://other.invalid\n    tools: [search]\n")
	status, plan := env.plan(same, nil)
	if status != 200 {
		t.Fatalf("plan: %d %v", status, plan)
	}
	foundWarning := false
	for _, w := range plan["warnings"].([]any) {
		if w.(map[string]any)["code"] == "toolkit_settings_ignored" {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("no toolkit_settings_ignored warning: %v", plan["warnings"])
	}

	// A name that is missing lists the names that exist.
	status, body := env.plan(afFile("refs", "Refs", "x", "toolkits:\n  - ref: nope\n"), nil)
	if status != 200 || !hasCode(body, "reference_missing") {
		t.Fatalf("missing: %d %v", status, body)
	}
	names := firstProblem(body)["names"].([]any)
	if len(names) != 1 || names[0] != "shared github" {
		t.Fatalf("names = %v", names)
	}
	if status, apply := env.apply(afFile("refs", "Refs", "x", "toolkits:\n  - ref: nope\n"), map[string]any{"force": true}); status != 422 || apply["code"] != "reference_missing" {
		t.Fatalf("apply: %d %v", status, apply)
	}

	// Two toolkits of one name are refused.
	db.SeedToolkit(t, dbtest.DefaultProject, dbtest.ToolkitSeed{Name: "shared github", Type: "github"})
	if _, body = env.plan(ref, nil); !hasCode(body, "reference_ambiguous") {
		t.Fatalf("ambiguous: %v", body)
	}

	// A toolkit that does not exist is made without a credential.
	made := afFile("made", "Made", "x", "toolkits:\n  - toolkit: fresh hook\n    type: github\n    settings:\n      url: https://fresh.invalid\n")
	env.mustApply(made, nil)
	if got := env.text(`SELECT settings::text FROM ` + afSchema + `.elitea_tools WHERE name = 'fresh hook'`); strings.Contains(got, "token") || !strings.Contains(got, "fresh.invalid") {
		t.Fatalf("the made toolkit = %s", got)
	}

	// A typed secret is refused, and not echoed.
	secret := afFile("leak", "Leak", "x", "toolkits:\n  - toolkit: leaky\n    type: github\n    settings:\n      token: ghp_abcdefghijklmnopqrstuvwxyz0123456789\n")
	status, body = env.apply(secret, nil)
	if status != 422 || body["code"] != "secret_in_file" {
		t.Fatalf("secret: %d %v", status, body)
	}
	if strings.Contains(afJSON(body), "ghp_") {
		t.Fatal("the answer echoes the secret")
	}
	status, body = env.apply(afFile("leak2", "Leak2", "x", "variables:\n  - name: api_key\n    value: sk-abcdefghijklmnop\n"), nil)
	if status != 422 || body["code"] != "secret_in_file" {
		t.Fatalf("variable secret: %d %v", status, body)
	}
}

func afJSON(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func TestAgentFileTokenBoundToAnotherProjectIsRefused(t *testing.T) {
	env := newAFEnv(t)
	other := objectids.ProjectIDFromTestNumber(2)
	dbtest.On(env.pool).CreateProject(t, other, "other")
	env.user.TokenProjectID = &other
	for _, route := range []string{"agent_file_plan", "agent_file_apply"} {
		status, body := env.send(route, afFile("tok", "Tok", "x", ""), nil)
		if status != 403 || body["code"] != "token_project_mismatch" {
			t.Fatalf("%s: %d %v", route, status, body)
		}
	}
	if env.count(`SELECT count(*) FROM `+afSchema+`.applications`) != 0 {
		t.Fatal("a refused token wrote an agent")
	}
	// The token of the right project passes.
	mine := objectids.ProjectIDFromTestNumber(1)
	env.user.TokenProjectID = &mine
	if status, body := env.apply(afFile("tok", "Tok", "x", ""), nil); status != 200 {
		t.Fatalf("own project: %d %v", status, body)
	}
}

func TestAgentFileVersionRowLockKeepsAnythingElseOut(t *testing.T) {
	env := newAFEnv(t)
	applied := env.mustApply(afFile("lock", "Lock", "x", ""), nil)
	appID, versionID := afStr(applied, "application_id"), afStr(applied, "version_id")
	ctx := context.Background()

	holder, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `SELECT 1 FROM `+afSchema+`.application_versions WHERE id = $1 FOR UPDATE`, versionID); err != nil {
		t.Fatal(err)
	}
	env.exec(`INSERT INTO ` + afSchema + `.tags (name) VALUES ('late')`)

	blocked := func(name, sql string, args ...any) {
		t.Helper()
		other, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = other.Rollback(ctx) }()
		if _, err := other.Exec(ctx, `SET LOCAL lock_timeout = '400ms'`); err != nil {
			t.Fatal(err)
		}
		_, err = other.Exec(ctx, sql, args...)
		var pgErr *pgconn.PgError
		if err == nil || !errorsAs(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("%s was not held back by the lock: %v", name, err)
		}
	}
	blocked("a webhook", `INSERT INTO `+afSchema+`.inbound_webhooks
		(id, name, application_id, version_id, target_kind, owner_id, secret_name, secret_hash, created_by)
		VALUES (gen_random_uuid(), 'late', $1, $2, 'agent', $3, 's', decode(repeat('ab', 32), 'hex'), $3)`, appID, versionID, importLinkPrincipal)
	blocked("a schedule", `INSERT INTO `+afSchema+`.pipeline_schedules (application_id, version_id, cron, active, author_id) VALUES ($1, $2, '0 * * * *', true, $3)`, appID, versionID, importLinkPrincipal)
	blocked("a tag", `INSERT INTO `+afSchema+`.application_version_tag_association (version_id, tag_id) SELECT $1, id FROM `+afSchema+`.tags WHERE name = 'late'`, versionID)
	blocked("a publish", `UPDATE `+afSchema+`.application_versions SET status = 'published' WHERE id = $1`, versionID)

	// And the lock is taken by the route: an apply waits for a holder, then runs.
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if status, body := env.apply(afFile("lock", "Lock", "y", ""), map[string]any{"force": true}); status != 200 {
		t.Fatalf("%d %v", status, body)
	}
}

func TestAgentFileApplyLeavesTheRestOfTheProjectAlone(t *testing.T) {
	env := newAFEnv(t)
	db := dbtest.On(env.pool)
	db.SeedToolkit(t, dbtest.DefaultProject, dbtest.ToolkitSeed{Name: "bystander", Type: "github"})
	db.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "Published", VersionName: "v1", Status: "published"})
	applied := env.mustApply(afFile("safe", "Safe", "one", ""), nil)
	env.exec(`INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, risk_tier) VALUES ($1, $2, 'low') ON CONFLICT DO NOTHING`, afProject, afStr(applied, "application_id"))
	env.exec(`UPDATE ` + afSchema + `.applications SET meta = '{"keep":"me"}'::jsonb`)
	before := env.untouched()
	beforeOwner := env.text(`SELECT owner_id::text FROM ` + afSchema + `.applications WHERE "key" = 'safe'`)

	env.mustApply(afFile("safe", "Safe", "two", "version: next\nvariables:\n  - name: v\n    value: '1'\n"), map[string]any{"force": true})
	env.mustApply(afFile("safe", "Safe", "three", ""), map[string]any{"force": true})
	if env.untouched() != before {
		t.Fatalf("an apply changed what it must not touch:\n%s\n%s", before, env.untouched())
	}
	if env.text(`SELECT owner_id::text FROM `+afSchema+`.applications WHERE "key" = 'safe'`) != beforeOwner {
		t.Fatal("the owner changed")
	}
	if env.text(`SELECT meta->>'keep' FROM `+afSchema+`.applications WHERE "key" = 'safe'`) != "me" {
		t.Fatal("the agent meta changed")
	}
	if env.count(`SELECT count(*) FROM `+afSchema+`.application_versions WHERE name = 'next' AND status = 'draft'`) != 1 {
		t.Fatal("a new version name did not make a draft")
	}
	if env.count(`SELECT count(*) FROM `+afSchema+`.application_version_tag_association`) != 0 {
		t.Fatal("an apply wrote a tag")
	}
}

func TestAgentFileExportKeyAndOneFilePerAgent(t *testing.T) {
	env := newAFEnv(t)
	seeded := dbtest.On(env.pool).SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "No Key Yet", VersionName: "base", Instructions: "hello"})
	recorder := httptest.NewRecorder()
	env.router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
		"/elitea_core/export_import/prompt_lib/"+afProject+"/"+seeded.ID.String()+"?format=md&include_nested=false", nil))
	if recorder.Code != 200 {
		t.Fatalf("%d %s", recorder.Code, recorder.Body)
	}
	if !strings.Contains(recorder.Body.String(), "key: no-key-yet # derived from the name") {
		t.Fatalf("a derived key is not marked:\n%s", recorder.Body)
	}
	// The file adopts the agent.
	if status, body := env.apply(recorder.Body.String(), nil); status != 409 || body["code"] != "adopt_needed" {
		t.Fatalf("%d %v", status, body)
	}
	env.mustApply(recorder.Body.String(), map[string]any{"adopt": true, "force": true})
	if got := env.text(`SELECT "key" FROM `+afSchema+`.applications WHERE id = $1`, seeded.ID); got != "no-key-yet" {
		t.Fatalf("key = %q", got)
	}
}

func TestAgentFileDependencyCycle(t *testing.T) {
	env := newAFEnv(t)
	a := env.mustApply(afFile("agent-a", "Agent A", "x", ""), nil)
	b := env.mustApply(afFile("agent-b", "Agent B", "x", ""), nil)
	// B attaches A, as the product does: a toolkit of type application.
	var toolID string
	if err := env.pool.QueryRow(context.Background(), `INSERT INTO `+afSchema+`.elitea_tools (name, type, settings, owner_id, author_id, description, created_at)
		VALUES ('Agent A', 'application', jsonb_build_object('application_id', $1::text, 'application_version_id', $2::text), $3, $4, '', now() AT TIME ZONE 'UTC') RETURNING id::text`,
		afStr(a, "application_id"), afStr(a, "version_id"), afProject, importLinkPrincipal).Scan(&toolID); err != nil {
		t.Fatal(err)
	}
	env.exec(`INSERT INTO `+afSchema+`.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, selected_tools, created_at) VALUES ($1, $2, 'agent', $3::uuid, '[]'::jsonb, now() AT TIME ZONE 'UTC')`,
		afStr(b, "version_id"), afStr(b, "application_id"), toolID)

	// A's file attaches B: B already attaches A.
	file := afFile("agent-a", "Agent A", "x", "nested_agents:\n  - name: Agent B\n")
	status, plan := env.plan(file, nil)
	if status != 200 || !hasCode(plan, "dependency_cycle") {
		t.Fatalf("plan: %d %v", status, plan)
	}
	deps, _ := plan["depends_on"].([]any)
	if len(deps) != 1 || deps[0].(map[string]any)["name"] != "Agent B" {
		t.Fatalf("depends_on = %v", deps)
	}
	// B's file attaches A, which is fine, and apply keeps the attachment B has.
	ok := afFile("agent-b", "Agent B", "y", "nested_agents:\n  - name: Agent A\n")
	_, plan = env.plan(ok, nil)
	if hasCode(plan, "dependency_cycle") {
		t.Fatalf("a chain is not a cycle: %v", plan)
	}
	env.mustApply(ok, map[string]any{"force": true})
	if env.count(`SELECT count(*) FROM `+afSchema+`.entity_tool_mapping WHERE entity_version_id = $1`, afStr(b, "version_id")) != 1 {
		t.Fatal("an apply dropped the attachment the agent had")
	}
}

// TestAgentFileApplyRefusesAGrantedWebhookOnTheRealTable runs the DEFAULT
// grant reader (no double) against a table with the columns of
// inbound_webhook_grants (tenant 0279 of the webhook grants work). MARKER: the
// table is made by this test, because 0279 is not on this branch; when it is,
// delete the CREATE TABLE and the test reads the shipped table.
func TestAgentFileApplyRefusesAGrantedWebhookOnTheRealTable(t *testing.T) {
	env := newAFEnv(t)
	applied := env.mustApply(afFile("granted", "Granted", "v0", ""), nil)
	appID, versionID := afStr(applied, "application_id"), afStr(applied, "version_id")
	if env.count(`SELECT count(*) FROM to_regclass('`+afSchema+`.inbound_webhook_grants') t WHERE t IS NOT NULL`) == 0 {
		env.exec(`CREATE TABLE ` + afSchema + `.inbound_webhook_grants (
			id uuid PRIMARY KEY DEFAULT gen_random_uuid(), binding_kind varchar(16) NOT NULL DEFAULT 'webhook',
			binding_id uuid NOT NULL, version_id uuid NOT NULL, state varchar(16) NOT NULL DEFAULT 'active')`)
	}
	var hook string
	if err := env.pool.QueryRow(context.Background(), `INSERT INTO `+afSchema+`.inbound_webhooks
		(id, name, application_id, version_id, target_kind, owner_id, secret_name, secret_hash, created_by)
		VALUES (gen_random_uuid(), 'granted', $1, $2, 'agent', $3, 's', decode(repeat('ab', 32), 'hex'), $3) RETURNING id::text`,
		appID, versionID, importLinkPrincipal).Scan(&hook); err != nil {
		t.Fatal(err)
	}
	env.exec(`INSERT INTO `+afSchema+`.inbound_webhook_grants (binding_id, version_id, state) VALUES ($1::uuid, $2, 'active')`, hook, versionID)
	status, body := env.apply(afFile("granted", "Granted", "v1", ""), map[string]any{"force": true, "allow_live": true})
	if status != 409 || body["code"] != "live_binding" || firstProblem(body)["reason"] != "active_grant" {
		t.Fatalf("%d %v", status, body)
	}
	// A lapsed grant does not count.
	env.exec(`UPDATE ` + afSchema + `.inbound_webhook_grants SET state = 'lapsed'`)
	if status, body = env.apply(afFile("granted", "Granted", "v1", ""), map[string]any{"force": true, "allow_live": true}); status != 200 {
		t.Fatalf("%d %v", status, body)
	}
}

func TestAgentFilePipelineKindAndImportRules(t *testing.T) {
	env := newAFEnv(t)
	pipeline := func(extra string) string {
		return "---\nschema: elitea.agent/v1\nkey: flow\nname: Flow\nagent_type: pipeline\nentry_point: a\nnodes:\n  - id: a\n    type: llm\n" + extra + "---\n"
	}
	applied := env.mustApply(pipeline(""), nil)
	versionID := afStr(applied, "version_id")

	// A file that says agent for a key that is a pipeline is refused.
	status, body := env.apply(afFile("flow", "Flow", "x", ""), map[string]any{"force": true})
	if status != 422 || body["code"] != "agent_type_changed" {
		t.Fatalf("kind change: %d %v", status, body)
	}

	// The same rules as import: a setting the editor would refuse.
	status, body = env.apply(strings.Replace(afFile("rules", "Rules", "x", ""), "temperature: 0.5", "temperature: -3", 1), nil)
	if status != 422 || body["code"] != "import_invalid" || firstProblem(body)["path"] == "" {
		t.Fatalf("import rules: %d %v", status, body)
	}

	// A stored pipeline that holds references a file cannot carry is not
	// overwritten by a file that drops them.
	env.exec(`UPDATE `+afSchema+`.application_versions SET instructions = $2 WHERE id = $1`, versionID,
		"entry_point: a\nnodes:\n- id: a\n  type: llm\n  configuration_uuid: abc\n")
	status, body = env.apply(pipeline("  - id: b\n    type: llm\n"), map[string]any{"force": true})
	if status != 422 || body["code"] != "pipeline_references" {
		t.Fatalf("pipeline references: %d %v", status, body)
	}
	if !strings.Contains(env.text(`SELECT instructions FROM `+afSchema+`.application_versions WHERE id = $1`, versionID), "configuration_uuid") {
		t.Fatal("a refused apply changed the pipeline")
	}
}
