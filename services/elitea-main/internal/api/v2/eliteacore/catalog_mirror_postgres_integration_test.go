package eliteacore_test

// Real-PostgreSQL coverage for the catalogue twin (catalog_mirror.go).
//
// The defect these tests pin: Publish cloned the version inside the AUTHOR's
// own schema, and PublicApplications reads the PUBLIC project's schema only.
// Publishing from any project other than the public one therefore produced a
// `status = 'published'` row the catalogue could not see. The Published tab
// listed the agent, ELITEA Catalog stayed empty, and neither side reported a
// problem.
//
// So a 200 from Publish proves nothing here. Every assertion below reads the
// catalogue back through the route the UI calls — GET
// /elitea_core/public_applications/prompt_lib — or reads the public schema
// directly. The publish route answering 200 is exactly what the defect did.
//
// The schema is the production migration chain (db.RunMigrations then
// migrate.Runner.ApplyShared/ApplyTenant), applied to TWO tenants: p_1, which
// is the public project by default (internal/publicproject.Default), and p_2,
// which stands for an ordinary user project.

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
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// catalogMirrorToken mints the approval token that skips the inline validation
// gate, as the publish wizard does after its separate validate call.
//
// It is MINTED rather than written down. The token is a signed grant bound to
// the version it was issued for (publish_validation_token.go, issue 855), so a
// hard-coded hexadecimal string no longer stands in for a check that passed —
// and a test that kept one would be asserting the defect that let any string
// through.
func catalogMirrorToken(t *testing.T, pool *pgxpool.Pool, fixture catalogMirrorFixture) string {
	t.Helper()
	return eliteacore.NewHandler(pool).PublishValidationTokenFor(
		context.Background(), schemaOf(fixture.projectID), fixture.versionID)
}

// catalogMirrorFixture is one agent with one draft version, in the project
// named by projectID.
type catalogMirrorFixture struct {
	projectID int
	appID     objectids.ApplicationID
	versionID objectids.ApplicationVersionID
}

// TestPublishFromAPrivateProjectReachesTheCatalog is the acceptance test.
// Publish an agent that lives in p_00000000000000000000000000000002 and read ELITEA Catalog back.
func TestPublishFromAPrivateProjectReachesTheCatalog(t *testing.T) {
	pool := newCatalogMirrorPool(t)
	handler := eliteacore.NewHandler(pool)
	router := catalogMirrorRouter(handler)
	fixture := seedCatalogMirrorFixture(t, pool, 2, "private project agent")

	recorder := catalogMirrorPublish(t, router, fixture, map[string]any{
		"version_name":     "v-one",
		"validation_token": catalogMirrorToken(t, pool, fixture),
		"category":         "Development",
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("publish status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	var response struct {
		CatalogAgentID   string `json:"catalog_agent_id"`
		CatalogVersionID string `json:"catalog_version_id"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode publish response %q: %v", recorder.Body.String(), err)
	}
	if response.CatalogAgentID == "" || response.CatalogVersionID == "" {
		t.Fatalf("publish from a private project named no catalogue rows: %s", recorder.Body.String())
	}

	rows := catalogMirrorPublicApplications(t, router)
	if len(rows) != 1 {
		t.Fatalf("catalog holds %d rows, want 1: %v", len(rows), rows)
	}
	if rows[0]["name"] != "private project agent" {
		t.Errorf("catalog row name = %v, want %q", rows[0]["name"], "private project agent")
	}
	if rows[0]["version_name"] != "v-one" {
		t.Errorf("catalog row version_name = %v, want %q", rows[0]["version_name"], "v-one")
	}
	meta, _ := rows[0]["meta"].(map[string]any)
	if meta["category"] != "Development" {
		t.Errorf("catalog row category = %v, want %q", meta["category"], "Development")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// The origin key is what unpublish and a re-publish both find the twin by.
	var sharedOwnerID objectids.ProjectID
	var sharedID objectids.ApplicationID
	if err := pool.QueryRow(ctx, `
SELECT shared_owner_id, shared_id FROM p_00000000000000000000000000000001.applications WHERE id = $1`, response.CatalogAgentID).
		Scan(&sharedOwnerID, &sharedID); err != nil {
		t.Fatalf("catalogue application twin carries no origin: %v", err)
	}
	if sharedOwnerID != projectOf(fixture.projectID) || sharedID != fixture.appID {
		t.Errorf("twin origin = (%s, %s), want the source (%s, %s)",
			sharedOwnerID, sharedID, projectOf(fixture.projectID), fixture.appID)
	}

	// The author's own project keeps its published clone — that row is what
	// the Published tab lists, and it must not have moved.
	var ownProjectPublished int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FROM p_00000000000000000000000000000002.application_versions WHERE application_id = $1 AND status = 'published'`,
		fixture.appID).Scan(&ownProjectPublished); err != nil {
		t.Fatal(err)
	}
	if ownProjectPublished != 1 {
		t.Errorf("source project holds %d published versions, want 1", ownProjectPublished)
	}
}

// TestUnpublishRemovesTheCatalogTwin closes the other direction. An agent that
// stayed in the catalogue after its author unpublished it is the failure the
// publish dialog's own terms promise cannot happen.
func TestUnpublishRemovesTheCatalogTwin(t *testing.T) {
	pool := newCatalogMirrorPool(t)
	handler := eliteacore.NewHandler(pool)
	router := catalogMirrorRouter(handler)
	fixture := seedCatalogMirrorFixture(t, pool, 2, "retractable agent")

	publishRecorder := catalogMirrorPublish(t, router, fixture, map[string]any{
		"version_name":     "v-one",
		"validation_token": catalogMirrorToken(t, pool, fixture),
	})
	if publishRecorder.Code != http.StatusOK {
		t.Fatalf("publish status = %d, body = %s", publishRecorder.Code, publishRecorder.Body.String())
	}
	if len(catalogMirrorPublicApplications(t, router)) != 1 {
		t.Fatalf("catalog did not receive the agent, so the unpublish assertion would pass vacuously")
	}

	var published struct {
		PublicVersionID string `json:"public_version_id"`
	}
	if err := json.Unmarshal(publishRecorder.Body.Bytes(), &published); err != nil {
		t.Fatalf("decode publish response: %v", err)
	}

	target := fmt.Sprintf("/elitea_core/unpublish/prompt_lib/00000000-0000-0000-0000-000000000002/%s", published.PublicVersionID)
	request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader([]byte(`{}`)))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("unpublish status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	if rows := catalogMirrorPublicApplications(t, router); len(rows) != 0 {
		t.Fatalf("catalog still holds %d rows after unpublish: %v", len(rows), rows)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// The emptied twin application goes too, so a re-publish reuses the origin
	// key rather than leaving a nameless catalogue entry behind.
	var twinApplications int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FROM p_00000000000000000000000000000001.applications WHERE shared_owner_id = $1`, projectOf(2)).Scan(&twinApplications); err != nil {
		t.Fatal(err)
	}
	if twinApplications != 0 {
		t.Errorf("unpublish left %d empty catalogue application twins", twinApplications)
	}

	// The source version is back to draft, which is what the Published tab
	// reads to stop listing it.
	var status string
	if err := pool.QueryRow(ctx, `
SELECT status FROM p_00000000000000000000000000000002.application_versions WHERE id = $1`, published.PublicVersionID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "draft" {
		t.Errorf("source version status = %q, want %q", status, "draft")
	}
}

// TestRepublishReusesTheSameCatalogTwin proves the origin key is doing its
// work: a second publish of the same agent must add a version to the existing
// catalogue entry, not a second entry for the same agent.
func TestRepublishReusesTheSameCatalogTwin(t *testing.T) {
	pool := newCatalogMirrorPool(t)
	handler := eliteacore.NewHandler(pool)
	router := catalogMirrorRouter(handler)
	fixture := seedCatalogMirrorFixture(t, pool, 2, "twice published agent")

	for _, versionName := range []string{"v-one", "v-two"} {
		recorder := catalogMirrorPublish(t, router, fixture, map[string]any{
			"version_name":     versionName,
			"validation_token": catalogMirrorToken(t, pool, fixture),
		})
		if recorder.Code != http.StatusOK {
			t.Fatalf("publish %q status = %d, body = %s", versionName, recorder.Code, recorder.Body.String())
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var twinApplications, twinVersions int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FROM p_00000000000000000000000000000001.applications WHERE shared_owner_id = $2 AND shared_id = $1`, fixture.appID, projectOf(2)).
		Scan(&twinApplications); err != nil {
		t.Fatal(err)
	}
	if twinApplications != 1 {
		t.Errorf("catalogue holds %d application twins for one agent, want 1", twinApplications)
	}
	if err := pool.QueryRow(ctx, `
SELECT count(*) FROM p_00000000000000000000000000000001.application_versions WHERE shared_owner_id = $1`, projectOf(2)).Scan(&twinVersions); err != nil {
		t.Fatal(err)
	}
	if twinVersions != 2 {
		t.Errorf("catalogue holds %d version twins, want 2", twinVersions)
	}
}

// TestPublishFromThePublicProjectWritesNoTwin keeps the mirror from doubling
// the catalogue for an author who already stands inside the public project —
// their clone IS the catalogue row.
func TestPublishFromThePublicProjectWritesNoTwin(t *testing.T) {
	pool := newCatalogMirrorPool(t)
	handler := eliteacore.NewHandler(pool)
	router := catalogMirrorRouter(handler)
	fixture := seedCatalogMirrorFixture(t, pool, 1, "public project agent")

	recorder := catalogMirrorPublish(t, router, fixture, map[string]any{
		"version_name":     "v-one",
		"validation_token": catalogMirrorToken(t, pool, fixture),
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("publish status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	var response map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode publish response: %v", err)
	}
	// The key is OMITTED rather than zero: a zero would read as "the catalogue
	// holds row 0".
	if _, present := response["catalog_version_id"]; present {
		t.Errorf("publish from the public project named a catalogue twin: %v", response["catalog_version_id"])
	}

	if rows := catalogMirrorPublicApplications(t, router); len(rows) != 1 {
		t.Fatalf("catalog holds %d rows, want exactly 1: %v", len(rows), rows)
	}
}

/* ── helpers ───────────────────────────────────────────────────────────── */

func catalogMirrorRouter(handler *eliteacore.Handler) chi.Router {
	router := chi.NewRouter()
	router.Post("/elitea_core/publish/prompt_lib/{projectID}/{versionID}", handler.Publish)
	router.Post("/elitea_core/unpublish/prompt_lib/{projectID}/{versionID}", handler.Unpublish)
	router.Get("/elitea_core/public_applications/prompt_lib", handler.PublicApplications)
	return router
}

func catalogMirrorPublish(t *testing.T, router chi.Router, fixture catalogMirrorFixture, body any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	target := fmt.Sprintf("/elitea_core/publish/prompt_lib/%s/%s", projectOf(fixture.projectID), fixture.versionID)
	request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

// catalogMirrorPublicApplications reads the catalogue through the same route
// the web app's ELITEA Catalog calls.
func catalogMirrorPublicApplications(t *testing.T, router chi.Router) []map[string]any {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/elitea_core/public_applications/prompt_lib", nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("public_applications status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Rows []map[string]any `json:"rows"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode public_applications %q: %v", recorder.Body.String(), err)
	}
	return body.Rows
}

func seedCatalogMirrorFixture(t *testing.T, pool *pgxpool.Pool, projectID int, name string) catalogMirrorFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	schema := schemaOf(projectID)
	fixture := catalogMirrorFixture{projectID: projectID}
	if err := pool.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.applications (name, description, owner_id, created_at, updated_at) VALUES ($1, 'seeded for the catalogue mirror', $2, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`, schema),
		name, projectOf(projectID)).Scan(&fixture.appID); err != nil {
		t.Fatalf("seed application: %v", err)
	}
	if err := pool.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.application_versions (application_id, name, status, author_id, instructions, agent_type, created_at)
VALUES ($1, 'latest', 'draft', '00000000-0000-0000-0000-000000000001', 'do the thing', 'agent', now() AT TIME ZONE 'UTC') RETURNING id`, schema), fixture.appID).
		Scan(&fixture.versionID); err != nil {
		t.Fatalf("seed application version: %v", err)
	}
	return fixture
}

// newCatalogMirrorPool opens an isolated database on the server named by
// ELITEA_TEST_DATABASE_URL and applies the production migration chain to two
// tenants: 1 (the public project) and 2 (an ordinary user project).
func newCatalogMirrorPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return newConvertedPool(t, 2)
}
