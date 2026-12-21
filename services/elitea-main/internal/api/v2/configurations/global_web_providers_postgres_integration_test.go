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
	router.Mount("/api/v2/admin/web-providers", configurations.WebProviderRoutes(openCatalogueGatesExternal))
	return router, runtime
}

func webProviderDo(t *testing.T, router chi.Router, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(method, "/api/v2/admin/web-providers"+target, strings.NewReader(body)))
	return recorder
}

type webProviderItem struct {
	Type           string `json:"type"`
	ProviderID     string `json:"provider_id"`
	PerProjectOnly bool   `json:"per_project_only"`
	Keyless        bool   `json:"keyless"`
	KeySet         bool   `json:"key_set"`
	Sealed         bool   `json:"sealed"`
	StatusOK       bool   `json:"status_ok"`
	ConfigID       int    `json:"config_id"`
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

func sharedRows(t *testing.T, pool *pgxpool.Pool, project int, configType string) (count int, shared bool, data string) {
	t.Helper()
	rows, err := pool.Query(context.Background(), fmt.Sprintf(
		`SELECT shared, data::text FROM p_%d.configuration WHERE type = $1 ORDER BY id`, project), configType)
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
	if got := before["tavily"]; got.KeySet || got.ConfigID != 0 {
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
	if !listed.KeySet || !listed.Sealed || listed.ConfigID == 0 {
		t.Fatalf("tavily after the write = %+v, want set, sealed, with a row", listed)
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
	providersOf := func(project int32) map[string]map[string]any {
		t.Helper()
		settings, err := resolver.Resolve(ctx, configurationapp.CurrentToolkitSettingsRequest{
			ToolkitType: configurationapp.WebToolkitType, Settings: map[string]any{},
			ProjectID: project, UserID: 1, Mode: configurationapp.CurrentToolkitSettingsReferenceMode,
		})
		if err != nil {
			t.Fatalf("resolve the web toolkit of project %d: %v", project, err)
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
		t.Fatalf("project %d resolves %v, want tavily from the public project %d", storedCheckOther, got, storedCheckProject)
	}
	if _, found := got["firecrawl"]; found {
		t.Fatalf("firecrawl is enabled and has no key, yet it resolves: %v", got)
	}

	// The project's own credential wins over the platform key.
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		INSERT INTO p_%d.configuration (uuid, project_id, elitea_title, label, type, section, data, meta, shared,
			status_ok, source, created_at, updated_at)
		VALUES (gen_random_uuid(), $1, 'own_tavily', 'Own', 'tavily', 'credentials',
			'{"api_key":"literal-own"}'::jsonb, '{}'::jsonb, false, true, 'user',
			(now() AT TIME ZONE 'UTC'), (now() AT TIME ZONE 'UTC'))`, storedCheckOther), storedCheckOther); err != nil {
		t.Fatalf("seed the project's own credential: %v", err)
	}
	own := providersOf(storedCheckOther)["tavily"]
	if fmt.Sprint(own["configuration_project_id"]) != fmt.Sprint(storedCheckOther) {
		t.Fatalf("with its own credential the project resolves %v, want its own", own)
	}
}
