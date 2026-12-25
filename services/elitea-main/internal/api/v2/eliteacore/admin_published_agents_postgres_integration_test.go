package eliteacore_test

// #255 acceptance for `GET /elitea_core/admin_published_agents/administration`.
//
// The listing's contract is a filter, and a filter is exactly what a status
// code cannot check: a handler that ignored `status = 'published'` would answer
// 200 with a longer list, and one that read the wrong schema would answer 200
// with an empty one. Both are asserted against directly here, on a fixture that
// contains a draft-only agent, a published agent in ANOTHER project's schema,
// and an agent with two published versions and one draft.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

type publishedAgentVersionBody struct {
	VersionID   string  `json:"version_id"`
	VersionName string  `json:"version_name"`
	PublishedAt *string `json:"published_at"`
	PublishedBy any     `json:"published_by"`
}

type publishedAgentBody struct {
	PublicAgentID          string                      `json:"public_agent_id"`
	Name                   string                      `json:"name"`
	Description            string                      `json:"description"`
	AuthorProjectID        *string                     `json:"author_project_id"`
	PublishedVersions      []publishedAgentVersionBody `json:"published_versions"`
	TotalPublishedVersions int                         `json:"total_published_versions"`
	Adoption               struct {
		ConversationCount *int `json:"conversation_count"`
		ProjectCount      *int `json:"project_count"`
	} `json:"adoption"`
	CreatedAt *string `json:"created_at"`
}

type publishedAgentsBody struct {
	Items    []publishedAgentBody `json:"items"`
	Total    int                  `json:"total"`
	Page     int                  `json:"page"`
	PageSize int                  `json:"page_size"`
}

func (b publishedAgentsBody) byName(name string) (publishedAgentBody, bool) {
	for _, item := range b.Items {
		if item.Name == name {
			return item, true
		}
	}
	return publishedAgentBody{}, false
}

func readPublishedAgents(t *testing.T, router chi.Router, query string) publishedAgentsBody {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet,
		"/elitea_core/admin_published_agents/administration"+query, nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET%s status = %d, want 200 (body %s)", query, recorder.Code, recorder.Body.String())
	}
	var body publishedAgentsBody
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body.String(), err)
	}
	return body
}

func newPublishedAgentsEnvironment(t *testing.T) chi.Router {
	t.Helper()
	pool := newPublishedAgentsPool(t)
	ctx := context.Background()

	db := dbtest.On(pool)
	app := func(n uint64) objectids.ApplicationID { return objectids.ApplicationIDFromTestNumber(n) }
	version := func(n uint64) objectids.ApplicationVersionID { return objectids.ApplicationVersionIDFromTestNumber(n) }
	// The public project's catalogue: agent 1 has two published versions and a
	// draft, agent 2 one published version, agent 3 a draft only.
	for _, agent := range []struct {
		id          uint64
		name, about string
		status      string
	}{
		{1, "Adopted Agent", "two published versions", "published"},
		{2, "Quiet Agent", "published, unmeasured", "published"},
		{3, "Draft Agent", "never published", "draft"},
	} {
		db.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{
			ID: app(agent.id), VersionID: version(agent.id * 10), Name: agent.name, Description: agent.about,
			VersionName: map[string]string{"published": "v1", "draft": "wip"}[agent.status], Status: agent.status})
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE p_00000000000000000000000000000001.applications SET shared_owner_id = $2,
			meta = '{"adoption":{"conversation_count":12,"project_count":3}}'::jsonb WHERE id = $1`, []any{app(1), objectids.ProjectIDFromTestNumber(7)}},
		{`UPDATE p_00000000000000000000000000000001.applications SET shared_owner_id = $2 WHERE id = $1`, []any{app(2), objectids.ProjectIDFromTestNumber(8)}},
		{`UPDATE p_00000000000000000000000000000001.applications SET shared_owner_id = $2 WHERE id = $1`, []any{app(3), objectids.ProjectIDFromTestNumber(9)}},
		{`UPDATE p_00000000000000000000000000000001.application_versions SET meta = '{"published_by": "00000000-0000-0000-0000-000000000042"}'::jsonb WHERE id = $1`, []any{version(10)}},
		{`INSERT INTO p_00000000000000000000000000000001.application_versions (application_id, name, status, author_id, created_at)
			VALUES ($1, 'v2', 'published', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC'), ($1, 'wip', 'draft', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC')`, []any{app(1)}},
	} {
		if _, err := pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("seed %q: %v", statement.sql, err)
		}
	}
	// Another project, holding a published agent of its own. The listing reads
	// the PUBLIC project; a handler that walked every tenant schema, which the
	// dead code this endpoint replaces did, would include it.
	other := objectids.ProjectIDFromTestNumber(2)
	db.CreateProject(t, other, "other")
	db.SeedAgent(t, other, dbtest.AgentSeed{ID: app(1), VersionID: version(1), Name: "Tenant Agent",
		Description: "not in the public catalogue", VersionName: "v1", Status: "published"})

	router := chi.NewRouter()
	router.Get("/elitea_core/admin_published_agents/administration",
		eliteacore.NewHandler(pool).AdminPublishedAgents)
	return router
}

func TestPublishedAgentsListsOnlyPublishedAgentsInThePublicProject(t *testing.T) {
	router := newPublishedAgentsEnvironment(t)

	body := readPublishedAgents(t, router, "")

	if body.Total != 2 {
		t.Fatalf("total = %d, want 2 (the draft-only agent and the other tenant's are excluded)", body.Total)
	}
	if _, found := body.byName("Draft Agent"); found {
		t.Fatal("an agent with no published version is in the listing")
	}
	if _, found := body.byName("Tenant Agent"); found {
		t.Fatal("another project's published agent is in the PUBLIC catalogue listing")
	}

	adopted, found := body.byName("Adopted Agent")
	if !found {
		t.Fatalf("the published agent is missing; items = %+v", body.Items)
	}
	// Two published versions, and the draft is NOT one of them.
	if adopted.TotalPublishedVersions != 2 || len(adopted.PublishedVersions) != 2 {
		t.Fatalf("published versions = %+v, want exactly v1 and v2", adopted.PublishedVersions)
	}
	for _, version := range adopted.PublishedVersions {
		if version.VersionName == "wip" {
			t.Fatal("a draft version is reported as published")
		}
	}
	if adopted.AuthorProjectID == nil || *adopted.AuthorProjectID != objectids.ProjectIDFromTestNumber(7).String() {
		t.Fatalf("author_project_id = %v, want 7", adopted.AuthorProjectID)
	}
}

// TestPublishedAgentsDistinguishesUnmeasuredAdoptionFromZero is the divergence
// this port exists for: the reference defaults both counters to 0, so an agent
// nobody measured is indistinguishable from one nobody used.
func TestPublishedAgentsDistinguishesUnmeasuredAdoptionFromZero(t *testing.T) {
	router := newPublishedAgentsEnvironment(t)
	body := readPublishedAgents(t, router, "")

	adopted, _ := body.byName("Adopted Agent")
	if adopted.Adoption.ConversationCount == nil || *adopted.Adoption.ConversationCount != 12 {
		t.Fatalf("stored conversation_count = %v, want 12", adopted.Adoption.ConversationCount)
	}
	if adopted.Adoption.ProjectCount == nil || *adopted.Adoption.ProjectCount != 3 {
		t.Fatalf("stored project_count = %v, want 3", adopted.Adoption.ProjectCount)
	}

	quiet, found := body.byName("Quiet Agent")
	if !found {
		t.Fatalf("the second published agent is missing; items = %+v", body.Items)
	}
	if quiet.Adoption.ConversationCount != nil || quiet.Adoption.ProjectCount != nil {
		t.Fatalf("unmeasured adoption = %+v, want nulls rather than zeroes", quiet.Adoption)
	}
}

func TestPublishedAgentsPagesAndSorts(t *testing.T) {
	router := newPublishedAgentsEnvironment(t)

	first := readPublishedAgents(t, router, "?page=1&page_size=1&sort=name")
	if len(first.Items) != 1 || first.Total != 2 {
		t.Fatalf("page 1 = %d items of %d total, want 1 of 2", len(first.Items), first.Total)
	}
	second := readPublishedAgents(t, router, "?page=2&page_size=1&sort=name")
	if len(second.Items) != 1 {
		t.Fatalf("page 2 = %d items, want 1", len(second.Items))
	}
	if first.Items[0].Name == second.Items[0].Name {
		t.Fatalf("both pages returned %q — the offset is not applied", first.Items[0].Name)
	}
	// `sort=name` is DESC, so page 1 is the later name.
	if first.Items[0].Name != "Quiet Agent" {
		t.Fatalf("first page by name = %q, want %q", first.Items[0].Name, "Quiet Agent")
	}

	// A page past the end is an empty page, not an error and not page 1 again.
	beyond := readPublishedAgents(t, router, "?page=9&page_size=1")
	if len(beyond.Items) != 0 || beyond.Total != 2 {
		t.Fatalf("page 9 = %d items of %d total, want 0 of 2", len(beyond.Items), beyond.Total)
	}
}

/* ── database ──────────────────────────────────────────────────────────── */

func newPublishedAgentsPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return newConvertedPool(t, 2)
}
