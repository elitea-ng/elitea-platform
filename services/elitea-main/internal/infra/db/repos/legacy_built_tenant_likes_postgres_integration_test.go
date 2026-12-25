package repos

// The application list with the liked-by-me filter and the like-count sort,
// over the converted tenant of the default project (the tenant migration 0164
// made its social_likes table; the upgrade of a legacy-built shape is tested
// where the upgrade is: internal/guidswitch and internal/infra/db/migrate).
//
// Asserts: the "liked by me" filter and the like-count sort both run, and the
// filter returns the one application the actor liked.

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
)

func TestTheConvertedProjectListsApplicationsLikedByTheActor(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewApplicationsRepo(pool)
	ctx := testContext(t)
	// The list joins the user table for author names; seed the author as the
	// other repository tests do.
	seedUser(t, pool, 1, "first@example.com")
	liked := createTestApplication(t, repo, "Liked", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	createTestApplication(t, repo, "Not liked", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	if _, err := pool.Exec(ctx, `
		INSERT INTO p_00000000000000000000000000000001.social_likes (entity_name, entity_id, user_id, created_at)
		VALUES ('application', $1, '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC')`, liked.ID); err != nil {
		t.Fatalf("insert a like into the upgraded schema: %v", err)
	}

	mine, err := repo.List(ctx, applications.ListRequest{ProjectID: objectids.ProjectIDFromTestNumber(1).String(), MyLiked: true, SortBy: "name", SortOrder: "asc"})
	if err != nil {
		t.Fatalf("list with the liked-by-me filter: %v", err)
	}
	if mine.Total != 1 || len(mine.Rows) != 1 || mine.Rows[0].ID != liked.ID {
		t.Fatalf("liked-by-me list = total %d, rows %+v; want only %q", mine.Total, mine.Rows, "Liked")
	}

	byLikes, err := repo.List(ctx, applications.ListRequest{ProjectID: objectids.ProjectIDFromTestNumber(1).String(), SortBy: "likes", SortOrder: "desc"})
	if err != nil {
		t.Fatalf("list sorted by like count: %v", err)
	}
	if byLikes.Total != 2 || byLikes.Rows[0].ID != liked.ID {
		t.Fatalf("like-count sort = total %d, first %q; want the liked application first", byLikes.Total, byLikes.Rows[0].ID)
	}
}
