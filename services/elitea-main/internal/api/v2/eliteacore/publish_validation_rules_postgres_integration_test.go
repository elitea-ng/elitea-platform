package eliteacore_test

// Real-PostgreSQL coverage for the deterministic publish-validation rules
// added by the X3-agents-publish fix wave (onetest issues #909, #910, #912,
// #914, #936). Each rule is read out of `runPublishValidation`
// (internal/api/v2/eliteacore/handler.go) and driven end to end through
// `POST /publish_validate/prompt_lib/{project}/{version}`, the same route the
// publish wizard's Validation step calls.
//
// The Y2 fix wave added the two rules this file used to record as DEFERRED —
// #908 (llm_settings that names a model but no model_project_id) and #913
// (the legacy runtime's three tag rules, zero tags among them) — with the e2e
// fixtures that had been written against their absence updated in the same
// change (`PUBLISHABLE_TAGS` in e2e/fixtures/api.ts).
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const pubValRulesInstructions = "You are a meeting preparation assistant. Turn the notes, transcripts and " +
	"agendas the user gives you into a short briefing that names the people involved and the decisions still open."

type pubValFixture struct {
	appID     int64
	versionID int64
}

// seedPubValAgent creates one agent + draft version with the given name and
// description, and a passing instructions body (so only the rule under test
// fires).
func seedPubValAgent(t *testing.T, pool *pgxpool.Pool, name, description string) pubValFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var fixture pubValFixture
	if err := pool.QueryRow(ctx, `
INSERT INTO p_1.applications (name, description, owner_id) VALUES ($1, $2, 1) RETURNING id`,
		name, description).Scan(&fixture.appID); err != nil {
		t.Fatalf("seed application: %v", err)
	}
	if err := pool.QueryRow(ctx, `
INSERT INTO p_1.application_versions (application_id, name, status, author_id, instructions, agent_type)
VALUES ($1, 'base', 'draft', 1, $2, 'openai') RETURNING id`,
		fixture.appID, pubValRulesInstructions).Scan(&fixture.versionID); err != nil {
		t.Fatalf("seed application version: %v", err)
	}
	return fixture
}

func attachPubValSubAgent(t *testing.T, pool *pgxpool.Pool, parentAppID, parentVersionID, childAppID, childVersionID int64, toolName string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	settings := fmt.Sprintf(`{"application_id":%d,"application_version_id":%d}`, childAppID, childVersionID)
	var toolID int64
	if err := pool.QueryRow(ctx, `
INSERT INTO p_1.elitea_tools (name, type, description, settings, meta, owner_id, author_id)
VALUES ($1, 'application', '', $2::jsonb, '{}'::jsonb, 1, 1) RETURNING id`,
		toolName, settings).Scan(&toolID); err != nil {
		t.Fatalf("seed the sub-agent tool row: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO p_1.entity_tool_mapping (entity_version_id, entity_type, tool_id, entity_id, created_at)
VALUES ($1, 'agent', $2, $3, now() AT TIME ZONE 'UTC')`, parentVersionID, toolID, parentAppID); err != nil {
		t.Fatalf("seed the sub-agent mapping: %v", err)
	}
}

func pubValRouter(handler *eliteacore.Handler) chi.Router {
	router := chi.NewRouter()
	router.Post("/elitea_core/publish_validate/prompt_lib/{projectID}/{versionID}", handler.PublishValidate)
	return router
}

type pubValFinding struct {
	Field   string `json:"field"`
	Issue   string `json:"issue"`
	Context string `json:"context"`
}

type pubValResult struct {
	Status          string          `json:"status"`
	CriticalIssues  []pubValFinding `json:"critical_issues"`
	Warnings        []pubValFinding `json:"warnings"`
	Recommendations []struct {
		Field      string `json:"field"`
		Suggestion string `json:"suggestion"`
	} `json:"recommendations"`
}

func doPubValValidate(t *testing.T, router chi.Router, versionID int64, versionName string) (*httptest.ResponseRecorder, pubValResult) {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{"version_name": versionName, "category": "Development"})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	target := fmt.Sprintf("/elitea_core/publish_validate/prompt_lib/1/%d", versionID)
	request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	var result pubValResult
	_ = json.Unmarshal(recorder.Body.Bytes(), &result)
	return recorder, result
}

// TestPublishValidationFlagsSecretShapedVariable — #909: a variable whose
// value looks like an API key/secret is flagged Critical. The function used
// to never read application_variables at all.
func TestPublishValidationFlagsSecretShapedVariable(t *testing.T) {
	pool := newPubValRulesPool(t)
	fixture := seedPubValAgent(t, pool, "secretvar agent", "a fixture agent long enough to pass the floor")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `
INSERT INTO p_1.application_variables (application_version_id, name, value, created_at) VALUES ($1, 'api_key', 'sk-abcdefghijklmnopqrstuv', now() AT TIME ZONE 'UTC')`,
		fixture.versionID); err != nil {
		t.Fatalf("seed secret variable: %v", err)
	}

	router := pubValRouter(eliteacore.NewHandler(pool))
	_, result := doPubValValidate(t, router, fixture.versionID, "rel-secretvar")

	found := false
	for _, finding := range result.CriticalIssues {
		if containsFold(finding.Issue, "secret") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a secret-in-variable critical issue, got: %+v", result.CriticalIssues)
	}
}

// TestPublishValidationSubAgentNameFloor — #910: a sub-agent name under 3
// characters is flagged.
func TestPublishValidationSubAgentNameFloor(t *testing.T) {
	pool := newPubValRulesPool(t)
	parent := seedPubValAgent(t, pool, "shortname parent", "a fixture agent long enough to pass the floor")
	child := seedPubValAgent(t, pool, "AB", "a fixture agent long enough to pass the floor")
	attachPubValSubAgent(t, pool, parent.appID, parent.versionID, child.appID, child.versionID, "sub-shortname")

	router := pubValRouter(eliteacore.NewHandler(pool))
	_, result := doPubValValidate(t, router, parent.versionID, "rel-shortname")

	found := false
	for _, finding := range result.Warnings {
		if containsFold(finding.Issue, "3 character") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a sub-agent name length warning, got: %+v", result.Warnings)
	}
}

// TestPublishValidationSubAgentPlaceholderDescription — #912: a placeholder
// sub-agent description is a Critical worded "Sub-agent '[name]': ...",
// replacing the undocumented 20-char-only Warning.
func TestPublishValidationSubAgentPlaceholderDescription(t *testing.T) {
	pool := newPubValRulesPool(t)
	parent := seedPubValAgent(t, pool, "descparent", "a fixture agent long enough to pass the floor")
	child := seedPubValAgent(t, pool, "descchild", "TODO: describe")
	attachPubValSubAgent(t, pool, parent.appID, parent.versionID, child.appID, child.versionID, "sub-desc")

	router := pubValRouter(eliteacore.NewHandler(pool))
	_, result := doPubValValidate(t, router, parent.versionID, "rel-descchild")

	found := false
	for _, finding := range result.CriticalIssues {
		if finding.Field == "description" && containsFold(finding.Issue, "Sub-agent '") && containsFold(finding.Issue, "placeholder") {
			found = true
		}
	}
	if !found {
		t.Fatalf(`expected a Critical placeholder-description issue worded "Sub-agent '[name]': ...", got: %+v`, result.CriticalIssues)
	}
}

// TestPublishValidationMainAgentNameAndDescription — #911: the main agent's
// own placeholder Name and too-short Description are validated; previously
// neither column was ever read.
func TestPublishValidationMainAgentNameAndDescription(t *testing.T) {
	pool := newPubValRulesPool(t)
	fixture := seedPubValAgent(t, pool, "TODO: My Agent", "x")

	router := pubValRouter(eliteacore.NewHandler(pool))
	_, result := doPubValValidate(t, router, fixture.versionID, "rel-namedesc")

	nameFound, descFound := false, false
	for _, finding := range result.CriticalIssues {
		if finding.Field == "name" {
			nameFound = true
		}
	}
	for _, finding := range append(append([]pubValFinding{}, result.CriticalIssues...), result.Warnings...) {
		if finding.Field == "description" && strings.HasPrefix(finding.Context, "agent: ") {
			descFound = true
		}
	}
	if !nameFound {
		t.Fatalf("expected a placeholder-name issue, got: %+v", result.CriticalIssues)
	}
	if !descFound {
		t.Fatalf("expected a too-short main-agent description issue, got critical=%+v warnings=%+v", result.CriticalIssues, result.Warnings)
	}
}

// TestPublishValidationSemverSuggestion — #914: a valid, non-generic version
// name that is not semver-shaped gets a Suggestion recommending one.
func TestPublishValidationSemverSuggestion(t *testing.T) {
	pool := newPubValRulesPool(t)
	fixture := seedPubValAgent(t, pool, "semver agent", "a fixture agent long enough to pass the floor")

	router := pubValRouter(eliteacore.NewHandler(pool))
	_, result := doPubValValidate(t, router, fixture.versionID, "release-jan")

	found := false
	for _, rec := range result.Recommendations {
		if rec.Field == "version_name" && containsFold(rec.Suggestion, "semantic version") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a semantic-versioning suggestion, got: %+v", result.Recommendations)
	}

	// A real semver name raises nothing of the kind.
	_, semverResult := doPubValValidate(t, router, fixture.versionID, "1.2.3")
	for _, rec := range semverResult.Recommendations {
		if rec.Field == "version_name" {
			t.Fatalf("a semver-shaped name should not get the suggestion, got: %+v", rec)
		}
	}
}

// TestPublishValidationSubAgentPrivateModel — #936: a sub-agent on a
// project-specific (non-public) model is blocked with the same finding the
// main agent already gets for the identical condition. `validateSubAgents`
// used to never read a sub-agent's own llm_settings at all.
func TestPublishValidationSubAgentPrivateModel(t *testing.T) {
	pool := newPubValRulesPool(t)
	parent := seedPubValAgent(t, pool, "privmodel parent", "a fixture agent long enough to pass the floor")
	child := seedPubValAgent(t, pool, "privmodel child", "a fixture agent long enough to pass the floor")
	attachPubValSubAgent(t, pool, parent.appID, parent.versionID, child.appID, child.versionID, "sub-privmodel")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `
UPDATE p_1.application_versions SET llm_settings = '{"model_name":"private-model","model_project_id":"2"}'::jsonb
WHERE id = $1`, child.versionID); err != nil {
		t.Fatalf("seed sub-agent private model: %v", err)
	}

	router := pubValRouter(eliteacore.NewHandler(pool))
	recorder, result := doPubValValidate(t, router, parent.versionID, "rel-privmodel")

	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 (a sub-agent private model must block publish): body=%s", recorder.Code, recorder.Body.String())
	}
	found := false
	for _, finding := range result.CriticalIssues {
		if finding.Field == "llm_settings" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected an llm_settings critical issue for the sub-agent's private model, got: %+v", result.CriticalIssues)
	}
}

func containsFold(haystack, needle string) bool {
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

// newPubValRulesPool opens an isolated database on the server named by
// ELITEA_TEST_DATABASE_URL and applies the production migration chain to it.
// seedPubValTags associates the named tags with a version, creating the tag
// rows on demand — the same two-table shape `replaceVersionTags` writes.
func seedPubValTags(t *testing.T, pool *pgxpool.Pool, versionID int64, names ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, name := range names {
		var tagID int64
		if err := pool.QueryRow(ctx, `
INSERT INTO p_1.tags (name, data) VALUES ($1, '{}'::jsonb) RETURNING id`, name).Scan(&tagID); err != nil {
			t.Fatalf("seed tag %q: %v", name, err)
		}
		if _, err := pool.Exec(ctx, `
INSERT INTO p_1.application_version_tag_association (version_id, tag_id) VALUES ($1, $2)`,
			versionID, tagID); err != nil {
			t.Fatalf("seed tag association %q: %v", name, err)
		}
	}
}

// setPubValLLMSettings writes a raw llm_settings document onto a version.
func setPubValLLMSettings(t *testing.T, pool *pgxpool.Pool, versionID int64, document string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `
UPDATE p_1.application_versions SET llm_settings = $2::jsonb WHERE id = $1`, versionID, document); err != nil {
		t.Fatalf("seed llm_settings: %v", err)
	}
}

// TestPublishValidationMissingModelProjectID — #908: llm_settings that names a
// model but carries NO model_project_id key is a Critical. The rule read the
// key as `ok && value != nil`, so an absent key skipped the whole check.
func TestPublishValidationMissingModelProjectID(t *testing.T) {
	pool := newPubValRulesPool(t)
	fixture := seedPubValAgent(t, pool, "nomodelproj agent", "a fixture agent long enough to pass the floor")
	seedPubValTags(t, pool, fixture.versionID, "release-notes")
	setPubValLLMSettings(t, pool, fixture.versionID, `{"model_name":"gpt-4o-mini"}`)

	router := pubValRouter(eliteacore.NewHandler(pool))
	_, result := doPubValValidate(t, router, fixture.versionID, "rel-nomodelproj")

	found := false
	for _, finding := range result.CriticalIssues {
		if finding.Field == "llm_settings" && containsFold(finding.Issue, "model_project_id") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a missing-model_project_id critical issue, got: %+v", result.CriticalIssues)
	}
}

// TestPublishValidationNoModelIsNotTheMissingProjectRule — #908's boundary: a
// version that names NO model at all is a different case, and the legacy
// runtime's own differently-worded "No LLM model configured" Critical for it is
// not ported. Asserted so the rule cannot quietly widen into every modelless agent.
func TestPublishValidationNoModelIsNotTheMissingProjectRule(t *testing.T) {
	pool := newPubValRulesPool(t)
	fixture := seedPubValAgent(t, pool, "nomodel agent", "a fixture agent long enough to pass the floor")
	seedPubValTags(t, pool, fixture.versionID, "release-notes")

	router := pubValRouter(eliteacore.NewHandler(pool))
	_, result := doPubValValidate(t, router, fixture.versionID, "rel-nomodel")

	for _, finding := range result.CriticalIssues {
		if finding.Field == "llm_settings" {
			t.Fatalf("a version naming no model raised an llm_settings critical issue: %+v", finding)
		}
	}
}

// TestPublishValidationZeroTagsIsCritical — #913, first rule: no tags at all
// is a Critical ("No tags defined"), not the "add more tags" Recommendation
// this port used to raise for every version under three tags.
func TestPublishValidationZeroTagsIsCritical(t *testing.T) {
	pool := newPubValRulesPool(t)
	fixture := seedPubValAgent(t, pool, "notags agent", "a fixture agent long enough to pass the floor")

	router := pubValRouter(eliteacore.NewHandler(pool))
	recorder, result := doPubValValidate(t, router, fixture.versionID, "rel-notags")

	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for a FAIL, got %d", recorder.Code)
	}
	found := false
	for _, finding := range result.CriticalIssues {
		if finding.Field == "tags" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a no-tags critical issue, got: %+v", result.CriticalIssues)
	}
}

// TestPublishValidationAllGenericTagsIsWarning — #913, second rule: a tag set
// drawn entirely from the legacy GENERIC_TAG_SET is a Warning, not a refusal.
func TestPublishValidationAllGenericTagsIsWarning(t *testing.T) {
	pool := newPubValRulesPool(t)
	fixture := seedPubValAgent(t, pool, "generictags agent", "a fixture agent long enough to pass the floor")
	seedPubValTags(t, pool, fixture.versionID, "agent", "Assistant")

	router := pubValRouter(eliteacore.NewHandler(pool))
	_, result := doPubValValidate(t, router, fixture.versionID, "rel-generictags")

	for _, finding := range result.CriticalIssues {
		if finding.Field == "tags" {
			t.Fatalf("a tagged version raised a no-tags critical issue: %+v", finding)
		}
	}
	found := false
	for _, finding := range result.Warnings {
		if finding.Field == "tags" && containsFold(finding.Issue, "generic") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected an all-generic tags warning, got: %+v", result.Warnings)
	}
}

// TestPublishValidationOneDomainTagIsSilent — #913, the quiet case: one
// non-generic tag raises nothing at all. The Suggestion fires ABOVE two tags
// (the legacy runtime recommends 1-2), which is the opposite of the rule this replaced.
func TestPublishValidationOneDomainTagIsSilent(t *testing.T) {
	pool := newPubValRulesPool(t)
	fixture := seedPubValAgent(t, pool, "onetag agent", "a fixture agent long enough to pass the floor")
	seedPubValTags(t, pool, fixture.versionID, "release-notes")

	router := pubValRouter(eliteacore.NewHandler(pool))
	_, result := doPubValValidate(t, router, fixture.versionID, "rel-onetag")

	for _, finding := range result.CriticalIssues {
		if finding.Field == "tags" {
			t.Fatalf("one tag raised a tags critical issue: %+v", finding)
		}
	}
	for _, finding := range result.Warnings {
		if finding.Field == "tags" {
			t.Fatalf("one tag raised a tags warning: %+v", finding)
		}
	}
	for _, finding := range result.Recommendations {
		if finding.Field == "tags" {
			t.Fatalf("one tag raised a tags suggestion: %+v", finding)
		}
	}
}

// TestPublishValidationThreeTagsSuggestsFewer — #913, third rule.
func TestPublishValidationThreeTagsSuggestsFewer(t *testing.T) {
	pool := newPubValRulesPool(t)
	fixture := seedPubValAgent(t, pool, "manytags agent", "a fixture agent long enough to pass the floor")
	seedPubValTags(t, pool, fixture.versionID, "release-notes", "changelog", "reporting")

	router := pubValRouter(eliteacore.NewHandler(pool))
	_, result := doPubValValidate(t, router, fixture.versionID, "rel-manytags")

	found := false
	for _, finding := range result.Recommendations {
		if finding.Field == "tags" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a tags suggestion above two tags, got: %+v", result.Recommendations)
	}
}

func newPubValRulesPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL publish-validation-rules integration test", environment)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", environment, err)
	}
	adminConfig.MaxConns = 4
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatalf("open PostgreSQL admin pool: %v", err)
	}
	if err := adminPool.Ping(ctx); err != nil {
		adminPool.Close()
		t.Fatalf("ping PostgreSQL: %v", err)
	}

	databaseName := fmt.Sprintf("elitea_pubvalrules_%d_%d", os.Getpid(), time.Now().UnixNano())
	quotedDatabase := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quotedDatabase); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated PostgreSQL integration database: %v", err)
	}

	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	testConfig.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		_, _ = adminPool.Exec(context.Background(), "DROP DATABASE "+quotedDatabase+" WITH (FORCE)")
		adminPool.Close()
		t.Fatalf("open isolated PostgreSQL integration database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quotedDatabase+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated PostgreSQL integration database: %v", err)
		}
		adminPool.Close()
	})

	if err := db.RunMigrations(ctx, pool); err != nil {
		t.Fatalf("apply bootstrap migrations: %v", err)
	}
	runner := migrate.New(pool, platformmigrations.Files)
	if err := runner.ApplyShared(ctx); err != nil {
		t.Fatalf("apply embedded shared migrations: %v", err)
	}
	if err := runner.ApplyTenant(ctx, 1); err != nil {
		t.Fatalf("apply embedded tenant migrations: %v", err)
	}
	return pool
}

// FU-244, PLAN §8.8: publish validation runs the shared composition check. A
// cycle through a saved pipeline (the old walk skipped pipelines) and a seventh
// agent level are refused; six levels publish.
func TestPublishValidationRefusesACycleThroughAPipelineAndAFourthLevel(t *testing.T) {
	pool := newPubValRulesPool(t)
	router := pubValRouter(eliteacore.NewHandler(pool))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	chain := make([]pubValFixture, applicationcomposition.MaxAgentTiers)
	for i := range chain {
		chain[i] = seedPubValAgent(t, pool, fmt.Sprintf("levels tier %d", i+1), "a fixture agent long enough to pass the floor")
	}
	for i := 0; i+1 < len(chain); i++ {
		attachPubValSubAgent(t, pool, chain[i].appID, chain[i].versionID, chain[i+1].appID, chain[i+1].versionID, fmt.Sprintf("levels tier %d", i+2))
	}
	recorder, result := doPubValValidate(t, router, chain[0].versionID, "rel-levels")
	for _, finding := range result.CriticalIssues {
		if finding.Field == "sub_agents" {
			t.Fatalf("six agent levels must pass the composition rule: %d %+v", recorder.Code, finding)
		}
	}

	extra := seedPubValAgent(t, pool, "levels extra", "a fixture agent long enough to pass the floor")
	leaf := chain[len(chain)-1]
	attachPubValSubAgent(t, pool, leaf.appID, leaf.versionID, extra.appID, extra.versionID, "levels extra")
	recorder, result = doPubValValidate(t, router, chain[0].versionID, "rel-levels")
	if recorder.Code != http.StatusUnprocessableEntity || len(result.CriticalIssues) != 1 ||
		!containsFold(result.CriticalIssues[0].Issue, fmt.Sprintf("more than %d levels", applicationcomposition.MaxAgentTiers)) {
		t.Fatalf("a seventh level: %d %+v", recorder.Code, result.CriticalIssues)
	}

	// A cycle through a saved pipeline: agent → pipeline → the agent.
	flow := seedPubValAgent(t, pool, "cycle flow", "a fixture pipeline long enough to pass the floor")
	if _, err := pool.Exec(ctx, `UPDATE p_1.application_versions SET agent_type = 'pipeline' WHERE id = $1`, flow.versionID); err != nil {
		t.Fatal(err)
	}
	planner := seedPubValAgent(t, pool, "cycle planner", "a fixture agent long enough to pass the floor")
	attachPubValSubAgent(t, pool, planner.appID, planner.versionID, flow.appID, flow.versionID, "cycle flow")
	attachPubValSubAgent(t, pool, flow.appID, flow.versionID, planner.appID, planner.versionID, "cycle planner")
	recorder, result = doPubValValidate(t, router, planner.versionID, "rel-cycle")
	if recorder.Code != http.StatusUnprocessableEntity || len(result.CriticalIssues) != 1 ||
		!containsFold(result.CriticalIssues[0].Issue, "circular") {
		t.Fatalf("a cycle through a pipeline: %d %+v", recorder.Code, result.CriticalIssues)
	}
}

// TestPublishValidationModelFindingsNameTheAgentAndTheModel — #3755: the
// finding about the agent's own model and the finding about a sub-agent's
// model each say whose model it is and which one, in `context`.
func TestPublishValidationModelFindingsNameTheAgentAndTheModel(t *testing.T) {
	pool := newPubValRulesPool(t)
	parent := seedPubValAgent(t, pool, "ctx parent", "a fixture agent long enough to pass the floor")
	child := seedPubValAgent(t, pool, "ctx child", "a fixture agent long enough to pass the floor")
	attachPubValSubAgent(t, pool, parent.appID, parent.versionID, child.appID, child.versionID, "sub-ctx")
	setPubValLLMSettings(t, pool, parent.versionID, `{"model_name":"parent-model"}`)
	setPubValLLMSettings(t, pool, child.versionID, `{"model_name":"child-model","model_project_id":"2"}`)

	_, result := doPubValValidate(t, pubValRouter(eliteacore.NewHandler(pool)), parent.versionID, "rel-ctx")

	contexts := map[string]bool{}
	for _, finding := range result.CriticalIssues {
		if finding.Field == "llm_settings" {
			contexts[finding.Context] = true
		}
	}
	for _, want := range []string{
		"agent: ctx parent (base), model: parent-model",
		"sub-agent: ctx child (base), model: child-model",
	} {
		if !contexts[want] {
			t.Errorf("no llm_settings finding with context %q; got %v", want, contexts)
		}
	}
}
