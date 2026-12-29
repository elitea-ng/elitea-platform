package configurations_test

// The web provider key surface (#4199) end to end against a real PostgreSQL,
// with the real vault, the real normalizer and the real toolkit settings
// resolution; only the provider round trip is a fake.
//
// What the unit file cannot show, and this one does:
//
//   - the key lands in the PUBLIC project's schema, shared, sealed in the vault,
//     and never in a response or an audit event;
//   - `resolveWebProviders` (the freeze) then finds it for a project that has no
//     credential of its own, and a project's own credential still wins;
//   - the connection test reads the key server-side and answers a closed
//     vocabulary, whatever the probe's message says.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"fmt"

	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimecomposition"
)

// scriptedToolkitChecker is the provider round trip: it records what the
// probe was handed and answers what the test says.
type scriptedToolkitChecker struct {
	mu      sync.Mutex
	calls   []map[string]any
	types   []string
	outcome handler.ToolkitCheckOutcome
}

func (c *scriptedToolkitChecker) CheckToolkit(_ context.Context, configType string, data map[string]any) handler.ToolkitCheckOutcome {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.types = append(c.types, configType)
	copied := map[string]any{}
	for key, value := range data {
		copied[key] = value
	}
	c.calls = append(c.calls, copied)
	return c.outcome
}

func webProviderRouter(
	t *testing.T, pool *pgxpool.Pool, checker handler.ToolkitConnectionChecker,
) (*chi.Mux, *runtimecomposition.CurrentConfigurationsRuntime) {
	t.Helper()
	runtime, err := runtimecomposition.NewCurrentConfigurationsRuntime(pool, storedCheckProject, nil)
	if err != nil {
		t.Fatalf("compose the Configurations runtime: %v", err)
	}
	t.Cleanup(runtime.Destroy)
	admission, err := runtimecomposition.NewCurrentProviderAdmission(runtime, true)
	if err != nil {
		t.Fatalf("compose the provider admission: %v", err)
	}
	resolver, err := runtimecomposition.NewCurrentStoredConfigurationResolver(runtime)
	if err != nil {
		t.Fatalf("compose the stored configuration resolver: %v", err)
	}
	sealer, err := dbrepos.NewCurrentSecretVaultRepository(pool, nil,
		dbrepos.WithProjectVaultCreator(v2secrets.NewHandler(pool)))
	if err != nil {
		t.Fatalf("compose the secret sealer: %v", err)
	}
	configurations := handler.NewHandler(pool,
		handler.WithPermissionResolver(entitledResolver()),
		handler.WithProviderAdmission(admission),
		handler.WithStoredConfigurationResolver(resolver),
		handler.WithToolkitConnectionChecker(checker),
		handler.WithSecretSealer(sealer),
		handler.WithPublicProjectID(storedCheckProject),
	)
	router := chi.NewRouter()
	router.Use(withTestUser)
	router.Mount("/api/v2/console/web-providers", configurations.WebProviderRoutes(openCatalogueGatesExternal))
	return router, runtime
}

func webProviderDo(t *testing.T, router chi.Router, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(method, "/api/v2/console/web-providers"+target, strings.NewReader(body)))
	return recorder
}

type webProviderItem struct {
	Type           string                    `json:"type"`
	ProviderID     string                    `json:"provider_id"`
	PerProjectOnly bool                      `json:"per_project_only"`
	Keyless        bool                      `json:"keyless"`
	KeySet         bool                      `json:"key_set"`
	Sealed         bool                      `json:"sealed"`
	StatusOK       bool                      `json:"status_ok"`
	ConfigID       objectids.ConfigurationID `json:"config_id"`
}

func webProviderList(t *testing.T, router chi.Router) map[string]webProviderItem {
	t.Helper()
	recorder := webProviderDo(t, router, http.MethodGet, "/", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Items []webProviderItem `json:"items"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode the listing %s: %v", recorder.Body.String(), err)
	}
	out := map[string]webProviderItem{}
	for _, item := range body.Items {
		out[item.Type] = item
	}
	return out
}

func sharedRows(t *testing.T, pool *pgxpool.Pool, project objectids.ProjectID, configType string) (count int, shared bool, data string) {
	t.Helper()
	rows, err := pool.Query(context.Background(), fmt.Sprintf(
		`SELECT shared, data::text FROM %s.configuration WHERE type = $1 ORDER BY id`, schemaOf(project)), configType)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		count++
		if err := rows.Scan(&shared, &data); err != nil {
			t.Fatal(err)
		}
	}
	return count, shared, data
}

func TestAWebProviderKeyIsPublishedSharedInThePublicProjectAndNeverReturned(t *testing.T) {
	pool := newStoredCheckPool(t)
	router, _ := webProviderRouter(t, pool, &scriptedToolkitChecker{})
	const key = "tvly-integration-key-0001"

	before := webProviderList(t, router)
	if got := before["tavily"]; got.KeySet || got.ConfigID != (objectids.ConfigurationID{}) {
		t.Fatalf("tavily before any write = %+v, want unset", got)
	}
	if got := before["shodan"]; !got.PerProjectOnly || got.KeySet {
		t.Fatalf("shodan = %+v, want the per-project-only row", got)
	}
	if got := before["duckduckgo_instant"]; !got.Keyless || got.KeySet || got.ProviderID != "ddg_instant" {
		t.Fatalf("duckduckgo_instant = %+v, want the keyless row", got)
	}

	created := webProviderDo(t, router, http.MethodPut, "/tavily", `{"api_key":"`+key+`"}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("first PUT = %d, want 201: %s", created.Code, created.Body.String())
	}
	if strings.Contains(created.Body.String(), key) || strings.Contains(created.Body.String(), "{{secret") {
		t.Fatalf("the answer carries the key or its reference: %s", created.Body.String())
	}

	count, shared, data := sharedRows(t, pool, storedCheckProject, "tavily")
	if count != 1 || !shared {
		t.Fatalf("public project tavily rows = %d, shared = %v, want one shared row", count, shared)
	}
	if strings.Contains(data, key) || !strings.Contains(data, "{{secret.") {
		t.Fatalf("the row must hold a vault reference and not the key: %s", data)
	}
	if other, _, _ := sharedRows(t, pool, storedCheckOther, "tavily"); other != 0 {
		t.Fatalf("the other tenant holds %d tavily rows, want none", other)
	}

	listed := webProviderList(t, router)["tavily"]
	if !listed.KeySet || !listed.Sealed || listed.ConfigID == (objectids.ConfigurationID{}) {
		t.Fatalf("tavily after the write = %+v, want set, sealed, with a row", listed)
	}
	// The admission column is the AI providers' and stays false for a web
	// provider row; the listing reads "in order" from the key, so a row written
	// before this fix is right without a new save.
	if _, err := pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.configuration SET status_ok = false WHERE type = 'tavily'`, schemaOf(storedCheckProject))); err != nil {
		t.Fatalf("clear the admission column: %v", err)
	}
	if after := webProviderList(t, router)["tavily"]; !after.StatusOK {
		t.Fatalf("a sealed key with status_ok = false in the row reads %+v, want status_ok", after)
	}
	for _, body := range []string{created.Body.String(), webProviderDo(t, router, http.MethodGet, "/", "").Body.String()} {
		if strings.Contains(body, key) || strings.Contains(body, "{{secret") {
			t.Fatalf("a response carries the key or its reference: %s", body)
		}
	}

	// Replacing is an update of the SAME row, not a second one.
	const replacement = "tvly-integration-key-0002"
	replaced := webProviderDo(t, router, http.MethodPut, "/tavily", `{"api_key":"`+replacement+`"}`)
	if replaced.Code != http.StatusOK {
		t.Fatalf("second PUT = %d, want 200: %s", replaced.Code, replaced.Body.String())
	}
	if count, _, _ := sharedRows(t, pool, storedCheckProject, "tavily"); count != 1 {
		t.Fatalf("after a replace the public project holds %d tavily rows, want 1", count)
	}
	if webProviderList(t, router)["tavily"].ConfigID != listed.ConfigID {
		t.Fatalf("a replace must keep the row the freeze reads")
	}

	// Withdrawing removes the row and the key with it.
	deleted := webProviderDo(t, router, http.MethodDelete, "/tavily", "")
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d: %s", deleted.Code, deleted.Body.String())
	}
	if count, _, _ := sharedRows(t, pool, storedCheckProject, "tavily"); count != 0 {
		t.Fatalf("after DELETE the public project holds %d tavily rows, want 0", count)
	}
	if got := webProviderList(t, router)["tavily"]; got.KeySet {
		t.Fatalf("tavily after DELETE = %+v, want unset", got)
	}
	if again := webProviderDo(t, router, http.MethodDelete, "/tavily", ""); again.Code != http.StatusNotFound {
		t.Fatalf("a second DELETE = %d, want 404", again.Code)
	}
}

func TestAShodanKeyIsNeverWritten(t *testing.T) {
	pool := newStoredCheckPool(t)
	router, _ := webProviderRouter(t, pool, &scriptedToolkitChecker{})
	recorder := webProviderDo(t, router, http.MethodPut, "/shodan", `{"api_key":"shodan-key-0001"}`)
	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PUT shodan = %d, want 422: %s", recorder.Code, recorder.Body.String())
	}
	if count, _, _ := sharedRows(t, pool, storedCheckProject, "shodan"); count != 0 {
		t.Fatalf("a shodan row exists in the public project: %d", count)
	}
}

// The writes append their audit event in the write's transaction, naming the
// field and never its value.
func TestAWebProviderKeyWriteIsAudited(t *testing.T) {
	pool := newStoredCheckPool(t)
	router, _ := webProviderRouter(t, pool, &scriptedToolkitChecker{})
	const key = "tvly-audit-key-0001"
	if recorder := webProviderDo(t, router, http.MethodPut, "/firecrawl", `{"api_key":"`+key+`"}`); recorder.Code != http.StatusCreated {
		t.Fatalf("PUT = %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder := webProviderDo(t, router, http.MethodPut, "/firecrawl", `{"api_key":"`+key+`-b"}`); recorder.Code != http.StatusOK {
		t.Fatalf("second PUT = %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder := webProviderDo(t, router, http.MethodDelete, "/firecrawl", ""); recorder.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d: %s", recorder.Code, recorder.Body.String())
	}
	events := providerEvents(t, pool)
	if len(events) != 3 {
		t.Fatalf("got %d audit events, want 3 (create, replace, delete): %+v", len(events), events)
	}
	want := [][]string{{"created", "data.api_key", "type"}, {"data.api_key"}, {"deleted"}}
	for i, event := range events {
		if strings.Join(event.Fields, ",") != strings.Join(want[i], ",") {
			t.Errorf("event %d fields = %v, want %v", i, event.Fields, want[i])
		}
	}
	var raw string
	if err := pool.QueryRow(context.Background(),
		`SELECT string_agg(event::text, ' ') FROM elitea_runtime.security_audit_outbox`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, key) {
		t.Fatalf("an audit event carries the key: %s", raw)
	}
}

// The connection test reads the key server-side, and answers its own words:
// a probe message that carries the key never reaches the caller.
func TestTheWebProviderTestAnswersAClosedVocabulary(t *testing.T) {
	pool := newStoredCheckPool(t)
	const key = "bsa-test-key-0001"
	checker := &scriptedToolkitChecker{}
	router, _ := webProviderRouter(t, pool, checker)

	if missing := webProviderDo(t, router, http.MethodPost, "/brave_search/test", ""); missing.Code != http.StatusNotFound {
		t.Fatalf("test with no key = %d, want 404: %s", missing.Code, missing.Body.String())
	}
	if recorder := webProviderDo(t, router, http.MethodPut, "/brave_search", `{"api_key":"`+key+`"}`); recorder.Code != http.StatusCreated {
		t.Fatalf("PUT = %d: %s", recorder.Code, recorder.Body.String())
	}

	checker.outcome = handler.ToolkitCheckOutcome{Reason: handler.ToolkitCheckReasonOK, Message: "ok " + key}
	ok := webProviderDo(t, router, http.MethodPost, "/brave_search/test", "")
	if ok.Code != http.StatusOK || strings.Contains(ok.Body.String(), key) {
		t.Fatalf("test = %d %s, want 200 without the key", ok.Code, ok.Body.String())
	}
	if len(checker.calls) != 1 || checker.types[0] != "brave_search" || checker.calls[0]["api_key"] != key {
		t.Fatalf("the probe was handed %v %v, want the resolved key of a brave_search row", checker.types, checker.calls)
	}

	for _, outcome := range []handler.ToolkitCheckOutcome{
		{Reason: handler.ToolkitCheckReasonAuthFailed, Message: "rejected " + key},
		{Reason: handler.ToolkitCheckReasonUnreachable, Message: "dial " + key},
		{Reason: "something_new", Message: "boom " + key},
	} {
		checker.outcome = outcome
		recorder := webProviderDo(t, router, http.MethodPost, "/brave_search/test", "")
		if recorder.Code != http.StatusBadRequest || strings.Contains(recorder.Body.String(), key) {
			t.Errorf("%s: test = %d %s, want 400 without the key", outcome.Reason, recorder.Code, recorder.Body.String())
		}
		var body struct {
			Success bool   `json:"success"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Success || body.Message == "" {
			t.Errorf("%s: answer %s is not a failure with a message", outcome.Reason, recorder.Body.String())
		}
	}
}

// The acceptance property: a key set through the surface is what the freeze
// resolves for a project with no credential of its own, and a project's own
// credential still wins.
func TestAFacadeKeyIsResolvedForAProjectWithNoCredentialOfItsOwn(t *testing.T) {
	pool := newStoredCheckPool(t)
	router, runtime := webProviderRouter(t, pool, &scriptedToolkitChecker{})
	ctx := context.Background()

	if _, err := pool.Exec(ctx, `INSERT INTO centry.platform_config (section, key, value, updated_at)
		VALUES ('web_search', 'enabled_providers', '["tavily","firecrawl"]'::jsonb, now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatalf("enable the providers: %v", err)
	}
	resolver, err := runtime.NewToolkitSettingsValidator(pool)
	if err != nil {
		t.Fatalf("compose the toolkit settings resolver: %v", err)
	}
	providersOf := func(project objectids.ProjectID) map[string]map[string]any {
		t.Helper()
		settings, err := resolver.Resolve(ctx, configurationapp.CurrentToolkitSettingsRequest{
			ToolkitType: configurationapp.WebToolkitType, Settings: map[string]any{},
			ProjectID: project, UserID: objectids.UserIDFromTestNumber(1), Mode: configurationapp.CurrentToolkitSettingsReferenceMode,
		})
		if err != nil {
			t.Fatalf("resolve the web toolkit of project %v: %v", project, err)
		}
		out := map[string]map[string]any{}
		providers, _ := settings["providers"].(map[string]any)
		for id, value := range providers {
			out[id], _ = value.(map[string]any)
		}
		return out
	}

	if got := providersOf(storedCheckOther); len(got) != 0 {
		t.Fatalf("before any key the project resolves %v, want no provider", got)
	}
	if recorder := webProviderDo(t, router, http.MethodPut, "/tavily", `{"api_key":"tvly-shared-0001"}`); recorder.Code != http.StatusCreated {
		t.Fatalf("PUT tavily = %d: %s", recorder.Code, recorder.Body.String())
	}
	got := providersOf(storedCheckOther)
	tavily, found := got["tavily"]
	if !found || fmt.Sprint(tavily["configuration_project_id"]) != fmt.Sprint(storedCheckProject) {
		t.Fatalf("project %v resolves %v, want tavily from the public project %v", storedCheckOther, got, storedCheckProject)
	}
	if _, found := got["firecrawl"]; found {
		t.Fatalf("firecrawl is enabled and has no key, yet it resolves: %v", got)
	}

	// The project's own credential wins over the platform key.
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s.configuration (project_id, elitea_title, label, type, section, data, meta, shared,
			status_ok, source, created_at, updated_at)
		VALUES ($1, 'own_tavily', 'Own', 'tavily', 'credentials',
			'{"api_key":"literal-own"}'::jsonb, '{}'::jsonb, false, true, 'user',
			(now() AT TIME ZONE 'UTC'), (now() AT TIME ZONE 'UTC'))`, schemaOf(storedCheckOther)), storedCheckOther); err != nil {
		t.Fatalf("seed the project's own credential: %v", err)
	}
	own := providersOf(storedCheckOther)["tavily"]
	if fmt.Sprint(own["configuration_project_id"]) != fmt.Sprint(storedCheckOther) {
		t.Fatalf("with its own credential the project resolves %v, want its own", own)
	}
}

// seedSharedWebRow adds one shared row of a web provider type to the public
// project, the way a hand-made platform credential looked before the facade.
func seedSharedWebRow(t *testing.T, pool *pgxpool.Pool, configType, title string, shared bool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), fmt.Sprintf(`
		INSERT INTO %s.configuration (project_id, elitea_title, label, type, section, data, meta, shared,
			status_ok, source, created_at, updated_at)
		VALUES ($1, $2, $2, $3, 'credentials',
			'{"api_key":"literal-hand-made"}'::jsonb, '{}'::jsonb, $4, true, 'user',
			(now() AT TIME ZONE 'UTC'), (now() AT TIME ZONE 'UTC'))`, schemaOf(storedCheckProject)),
		storedCheckProject, title, configType, shared); err != nil {
		t.Fatalf("seed %s: %v", title, err)
	}
}

func TestRemovingAWebProviderKeyRemovesEveryDuplicateSharedRow(t *testing.T) {
	pool := newStoredCheckPool(t)
	router, _ := webProviderRouter(t, pool, &scriptedToolkitChecker{})

	if recorder := webProviderDo(t, router, http.MethodPut, "/tavily", `{"api_key":"tvly-duplicate-0001"}`); recorder.Code != http.StatusCreated {
		t.Fatalf("PUT = %d: %s", recorder.Code, recorder.Body.String())
	}
	seedSharedWebRow(t, pool, "tavily", "hand_tavily_1", true)
	seedSharedWebRow(t, pool, "tavily", "hand_tavily_2", true)
	// An unshared credential of the public project is a project's own, not the platform's.
	seedSharedWebRow(t, pool, "tavily", "own_in_public", false)
	if count, _, _ := sharedRows(t, pool, storedCheckProject, "tavily"); count != 4 {
		t.Fatalf("seeded %d tavily rows, want 4", count)
	}

	if recorder := webProviderDo(t, router, http.MethodDelete, "/tavily", ""); recorder.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d: %s", recorder.Code, recorder.Body.String())
	}
	var shared, unshared int
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT count(*) FILTER (WHERE shared), count(*) FILTER (WHERE NOT shared)
		   FROM %s.configuration WHERE type = 'tavily'`, schemaOf(storedCheckProject))).Scan(&shared, &unshared); err != nil {
		t.Fatal(err)
	}
	if shared != 0 || unshared != 1 {
		t.Fatalf("after DELETE: %d shared rows and %d unshared, want 0 and 1", shared, unshared)
	}
	if got := webProviderList(t, router)["tavily"]; got.KeySet {
		t.Fatalf("tavily after DELETE = %+v, want no key set", got)
	}
}

func TestRemovingAWebProviderKeyRefusesATypeWithTooManyRowsAndDeletesNothing(t *testing.T) {
	pool := newStoredCheckPool(t)
	router, _ := webProviderRouter(t, pool, &scriptedToolkitChecker{})
	const rows = 21 // one more than the cap
	for i := 0; i < rows; i++ {
		seedSharedWebRow(t, pool, "firecrawl", fmt.Sprintf("hand_firecrawl_%02d", i), true)
	}

	recorder := webProviderDo(t, router, http.MethodDelete, "/firecrawl", "")
	if recorder.Code != http.StatusConflict {
		t.Fatalf("DELETE = %d, want 409: %s", recorder.Code, recorder.Body.String())
	}
	if count, _, _ := sharedRows(t, pool, storedCheckProject, "firecrawl"); count != rows {
		t.Fatalf("after the refusal %d rows remain, want all %d", count, rows)
	}
}

// A failure on one row must not leave the others deleted: the page reports an
// error, so the rows it still shows must be the rows that are still there.
func TestRemovingAWebProviderKeyIsAllOrNothing(t *testing.T) {
	pool := newStoredCheckPool(t)
	router, _ := webProviderRouter(t, pool, &scriptedToolkitChecker{})
	ctx := context.Background()
	if recorder := webProviderDo(t, router, http.MethodPut, "/brave_search", `{"api_key":"brave-atomic-0001"}`); recorder.Code != http.StatusCreated {
		t.Fatalf("PUT = %d: %s", recorder.Code, recorder.Body.String())
	}
	seedSharedWebRow(t, pool, "brave_search", "hand_brave_1", true)
	seedSharedWebRow(t, pool, "brave_search", "hand_brave_fails", true)

	for _, statement := range []string{
		fmt.Sprintf(`CREATE FUNCTION %s.refuse_web_row_delete() RETURNS trigger LANGUAGE plpgsql AS
			$$ BEGIN IF OLD.elitea_title = 'hand_brave_fails' THEN RAISE EXCEPTION 'refused by the test'; END IF; RETURN OLD; END $$`, schemaOf(storedCheckProject)),
		fmt.Sprintf(`CREATE TRIGGER refuse_web_row_delete BEFORE DELETE ON %s.configuration
			FOR EACH ROW EXECUTE FUNCTION %s.refuse_web_row_delete()`, schemaOf(storedCheckProject), schemaOf(storedCheckProject)),
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("install the failing trigger: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, fmt.Sprintf(`DROP TRIGGER IF EXISTS refuse_web_row_delete ON %s.configuration`, schemaOf(storedCheckProject)))
		_, _ = pool.Exec(ctx, fmt.Sprintf(`DROP FUNCTION IF EXISTS %s.refuse_web_row_delete()`, schemaOf(storedCheckProject)))
	})

	recorder := webProviderDo(t, router, http.MethodDelete, "/brave_search", "")
	if recorder.Code < http.StatusInternalServerError {
		t.Fatalf("DELETE = %d, want a server error: %s", recorder.Code, recorder.Body.String())
	}
	if count, _, _ := sharedRows(t, pool, storedCheckProject, "brave_search"); count != 3 {
		t.Fatalf("after the failed DELETE %d rows remain, want all 3", count)
	}
	if got := webProviderList(t, router)["brave_search"]; !got.KeySet {
		t.Fatalf("brave_search after the failed DELETE = %+v, want the key still set", got)
	}
}

// Two administrators saving the first key of a provider together: the table
// keeps the row title UNIQUE, so one create wins and the other becomes a
// replace of the winner's row. Exactly one row remains and nobody gets a 5xx.
func TestTwoFirstKeysSavedTogetherLeaveOneRow(t *testing.T) {
	pool := newStoredCheckPool(t)
	router, _ := webProviderRouter(t, pool, &scriptedToolkitChecker{})
	const writers = 6

	start := make(chan struct{})
	codes := make([]int, writers)
	var group sync.WaitGroup
	for i := 0; i < writers; i++ {
		group.Add(1)
		go func(i int) {
			defer group.Done()
			<-start
			body := fmt.Sprintf(`{"api_key":"tvly-concurrent-%04d"}`, i)
			codes[i] = webProviderDo(t, router, http.MethodPut, "/tavily", body).Code
		}(i)
	}
	close(start)
	group.Wait()

	created := 0
	for i, code := range codes {
		switch code {
		case http.StatusCreated:
			created++
		case http.StatusOK:
		default:
			t.Fatalf("writer %d answered %d, want 201 or 200 (all: %v)", i, code, codes)
		}
	}
	if created != 1 {
		t.Fatalf("%d writers created the row, want exactly one (all: %v)", created, codes)
	}
	if count, shared, _ := sharedRows(t, pool, storedCheckProject, "tavily"); count != 1 || !shared {
		t.Fatalf("public project holds %d tavily rows (shared %v), want one shared row", count, shared)
	}
}
