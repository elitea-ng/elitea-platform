package repos

import (
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// TestApplicationsRepoPostgres_ListOriginInstalledAndUpdateAvailable covers the
// Marketplace half of the Workshop facets (ADR-0051 decisions 3 and 7): an
// installed agent is its own origin, a fork with an origin is still a fork, and
// "update available" reads the listing's newest hireable version.
func TestApplicationsRepoPostgres_ListOriginInstalledAndUpdateAvailable(t *testing.T) {
	repo, pool := newApplicationsTestRepo(t)
	ctx := testContext(t)
	// The list reads the Marketplace listings: this test needs shared 0250.
	if err := migrate.New(pool, platformmigrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("apply the shared migrations: %v", err)
	}
	seedUser(t, pool, 1, "first@example.com")
	own := createTestApplication(t, repo, "Own", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	installed := createTestApplication(t, repo, "Installed", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	forked := createTestApplication(t, repo, "Forked", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	_ = own

	var listingID int64
	if err := pool.QueryRow(ctx, `
INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, entity_id, name)
VALUES ('agent', '00000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-000000000005', '00000000-0000-0000-0000-000000000005', 'Listing') RETURNING id`).Scan(&listingID); err != nil {
		t.Fatalf("seed the listing: %v", err)
	}
	for _, v := range []struct {
		id   string
		name string
		at   string
	}{{"00000000-0000-0000-0000-000000000101", "v1", "2026-10-01"}, {"00000000-0000-0000-0000-000000000102", "v2", "2026-10-02"}} {
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition, published_at)
VALUES ($1, $2::uuid, $3, decode(repeat('ab', 32), 'hex'), '{}'::jsonb, $4::timestamptz)`, listingID, v.id, v.name, v.at); err != nil {
			t.Fatalf("seed the listing version: %v", err)
		}
	}
	setMeta := func(id, meta string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.application_versions SET meta = $2::jsonb WHERE application_id = $1`, id, meta); err != nil {
			t.Fatal(err)
		}
	}
	pinned := `"origin_listing_id": "` + strconv.FormatInt(listingID, 10) + `", "origin_version_id": "00000000-0000-0000-0000-000000000101"`
	setMeta(installed.ID, `{"origin_kind": "installed", `+pinned+`, "origin_version_name": "v1", "origin_listing_name": "Listing"}`)
	setMeta(forked.ID, `{"origin_kind": "forked", "parent_entity_id": "00000000-0000-0000-0000-000000000005", "parent_project_id": "00000000-0000-0000-0000-000000000001", `+pinned+`}`)

	names := func(rows []applications.Application) []string {
		out := []string{}
		for _, row := range rows {
			out = append(out, row.Name)
		}
		return out
	}
	list := func(req applications.ListRequest) applications.ListResponse {
		t.Helper()
		req.ProjectID, req.SortBy, req.SortOrder = testProjectID, "name", "asc"
		result, err := repo.List(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if got := names(list(applications.ListRequest{Origin: "installed"}).Rows); !reflect.DeepEqual(got, []string{"Installed"}) {
		t.Errorf("origin=installed = %v", got)
	}
	if got := names(list(applications.ListRequest{Origin: "forked"}).Rows); !reflect.DeepEqual(got, []string{"Forked"}) {
		t.Errorf("origin=forked = %v", got)
	}
	if got := names(list(applications.ListRequest{Origin: "own"}).Rows); !reflect.DeepEqual(got, []string{"Own"}) {
		t.Errorf("origin=own = %v", got)
	}
	all := list(applications.ListRequest{})
	if got := all.Facets.Origins; got["own"] != 1 || got["installed"] != 1 || got["forked"] != 1 {
		t.Errorf("origin facets = %v, want one of each", got)
	}
	if all.Facets.UpdateAvailable != 2 {
		t.Errorf("update_available facet = %d, want 2: v2 is newer than the pinned v1", all.Facets.UpdateAvailable)
	}
	if got := names(list(applications.ListRequest{UpdateAvailable: true}).Rows); !reflect.DeepEqual(got, []string{"Forked", "Installed"}) {
		t.Errorf("update_available = %v", got)
	}
	var markers []string
	for _, row := range list(applications.ListRequest{Origin: "installed"}).Rows {
		markers = append(markers, row.Meta["origin_kind"].(string)+" "+row.Meta["origin_version_name"].(string))
	}
	if !reflect.DeepEqual(markers, []string{"installed v1"}) {
		t.Errorf("the list row carries the origin as %v", markers)
	}
	// A yanked newest version is not an update.
	if _, err := pool.Exec(ctx, `UPDATE elitea_marketplace.listing_versions SET state = 'yanked' WHERE version_id = '00000000-0000-0000-0000-000000000102'`); err != nil {
		t.Fatal(err)
	}
	if n := list(applications.ListRequest{}).Facets.UpdateAvailable; n != 0 {
		t.Errorf("update_available with the newer version yanked = %d, want 0", n)
	}
	// Every caller that makes or deletes a version of an installed agent ends
	// in the repository, which refuses it (ADR-0051 decision 3).
	if _, err := repo.CreateVersion(ctx, "00000000-0000-0000-0000-000000000001", installed.ID, applications.Version{Name: "second", AuthorID: objectids.UserIDFromTestNumber(1), AgentType: "openai"}); apiStatus(err) != 409 {
		t.Errorf("a new version of an installed agent: %v, want 409", err)
	}
	var baseVersion string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM p_00000000000000000000000000000001.application_versions WHERE application_id = $1`, installed.ID).Scan(&baseVersion); err != nil {
		t.Fatal(err)
	}
	if err := repo.DeleteVersion(ctx, "00000000-0000-0000-0000-000000000001", installed.ID, baseVersion); apiStatus(err) != 409 {
		t.Errorf("deleting the version of an installed agent: %v, want 409", err)
	}
	// An origin id that is not a number must not break the list.
	setMeta(installed.ID, `{"origin_kind": "installed", "origin_listing_id": "x", "origin_version_id": "y"}`)
	if n := len(list(applications.ListRequest{}).Rows); n != 3 {
		t.Errorf("rows with a malformed origin = %d, want 3", n)
	}
}

func TestApplicationsRepoPostgres_ListExtendedFiltersAndFolderIsolation(t *testing.T) {
	repo, pool := newApplicationsTestRepo(t)
	ctx := testContext(t)
	seedUser(t, pool, 1, "first@example.com")
	seedUser(t, pool, 2, "second@example.com")
	alpha := tagTestApplication(t, repo, pool, "Alpha", "red")
	beta := tagTestApplication(t, repo, pool, "Beta", "red")
	gamma := createTestApplication(t, repo, "Gamma", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	published, err := repo.CreateVersion(ctx, "00000000-0000-0000-0000-000000000001", alpha.ID, applications.Version{Name: "published", Status: "published", AuthorID: objectids.UserIDFromTestNumber(2), AgentType: "openai"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.CreateVersion(ctx, "00000000-0000-0000-0000-000000000001", gamma.ID, applications.Version{Name: "pipeline", AuthorID: objectids.UserIDFromTestNumber(2), AgentType: "pipeline"}); err != nil {
		t.Fatal(err)
	}
	var blue objectids.ObjectID
	if err = pool.QueryRow(ctx, `INSERT INTO p_00000000000000000000000000000001.tags(name) VALUES('blue') RETURNING id`).Scan(&blue); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.application_version_tag_association(version_id,tag_id) VALUES($1,$2)`, published.ID, blue); err != nil {
		t.Fatal(err)
	}
	for _, like := range []struct {
		id   string
		user int
		date string
	}{{alpha.ID, 1, "2026-01-10"}, {alpha.ID, 2, "2026-01-11"}, {beta.ID, 2, "2026-02-10"}, {gamma.ID, 1, "2026-03-10"}} {
		if _, err = pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.social_likes(entity_name,entity_id,user_id,created_at) VALUES('application',$1,$2,$3::timestamp)`, like.id, objectids.UserIDFromTestNumber(uint64(like.user)), like.date); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	offset := 1
	for _, tc := range []struct {
		name  string
		req   applications.ListRequest
		names []string
		total int
	}{
		{"all types", applications.ListRequest{}, []string{"Alpha", "Beta", "Gamma"}, 3},
		{"classic excludes mixed", applications.ListRequest{AgentsType: "classic"}, []string{"Alpha", "Beta"}, 2},
		{"pipeline includes mixed", applications.ListRequest{AgentsType: "pipeline"}, []string{"Gamma"}, 1},
		{"AND tags across versions", applications.ListRequest{Tags: "red,blue"}, []string{"Alpha"}, 1},
		{"author any version", applications.ListRequest{AuthorID: objectids.UserIDFromTestNumber(2)}, []string{"Alpha", "Gamma"}, 2},
		{"status any version", applications.ListRequest{Statuses: []string{"published"}}, []string{"Alpha"}, 1},
		{"IDs with page", applications.ListRequest{IDs: []objectids.ApplicationID{mustAppID(t, alpha.ID), mustAppID(t, gamma.ID)}, PageSize: 1}, []string{"Alpha"}, 2},
		{"exact offset", applications.ListRequest{PageSize: 2, Offset: &offset}, []string{"Beta", "Gamma"}, 3},
		{"actor likes", applications.ListRequest{MyLiked: true}, []string{"Alpha", "Gamma"}, 2},
		{"trend period", applications.ListRequest{TrendStart: &start, TrendEnd: &end}, []string{"Alpha"}, 1},
		{"without tags", applications.ListRequest{WithoutTags: true}, []string{"Gamma"}, 1},
		{"combined", applications.ListRequest{Tags: "red", AuthorID: objectids.UserIDFromTestNumber(2), Statuses: []string{"published"}, MyLiked: true, TrendStart: &start, TrendEnd: &end}, []string{"Alpha"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.req.ProjectID = testProjectID
			tc.req.SortBy = "name"
			tc.req.SortOrder = "asc"
			result, err := repo.List(ctx, tc.req)
			if err != nil {
				t.Fatal(err)
			}
			names := []string{}
			for _, app := range result.Rows {
				names = append(names, app.Name)
			}
			if result.Total != tc.total || !reflect.DeepEqual(names, tc.names) {
				t.Fatalf("total=%d names=%v want=%d/%v", result.Total, names, tc.total, tc.names)
			}
		})
	}
	likes, err := repo.List(ctx, applications.ListRequest{ProjectID: testProjectID, SortBy: "likes", SortOrder: "desc"})
	if err != nil {
		t.Fatal(err)
	}
	if likes.Rows[0].ID != alpha.ID {
		t.Fatal("likes sort did not place two likes first")
	}
	if _, err = pool.Exec(ctx, `CREATE TABLE p_00000000000000000000000000000001.entity_folders(id integer PRIMARY KEY);
 CREATE TABLE p_00000000000000000000000000000001.social_folder_items(folder_id integer,entity text,entity_id uuid);
 CREATE TABLE p_00000000000000000000000000000001.folder_access_overrides(folder_id integer,user_id uuid,access_level text);
 INSERT INTO p_00000000000000000000000000000001.entity_folders VALUES(1);
 INSERT INTO p_00000000000000000000000000000001.folder_access_overrides VALUES(1,'00000000-0000-0000-0000-000000000001','no_access');`); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.social_folder_items VALUES(1,'agent',$1),(1,'pipeline',$2)`, beta.ID, gamma.ID); err != nil {
		t.Fatal(err)
	}
	hidden, err := repo.List(ctx, applications.ListRequest{ProjectID: testProjectID, PageSize: 1, IDs: []objectids.ApplicationID{mustAppID(t, alpha.ID), mustAppID(t, beta.ID), mustAppID(t, gamma.ID)}})
	if err != nil {
		t.Fatal(err)
	}
	if hidden.Total != 1 || len(hidden.Rows) != 1 || hidden.Rows[0].ID != alpha.ID {
		t.Fatalf("folder exclusion total/page=%+v", hidden)
	}
	otherCtx := auth.ContextWithUser(ctx, auth.User{ID: "00000000-0000-0000-0000-000000000002", UserID: "00000000-0000-0000-0000-000000000002"})
	other, err := repo.List(otherCtx, applications.ListRequest{ProjectID: testProjectID, MyLiked: true, SortBy: "name", SortOrder: "asc"})
	if err != nil {
		t.Fatal(err)
	}
	if other.Total != 2 || other.Rows[0].ID != alpha.ID || other.Rows[1].ID != beta.ID {
		t.Fatalf("other actor visibility or likes=%+v", other)
	}
}
