package eliteacore_test

// The same bodies as fork_create_permissions_test.go, against a real database:
// a caller who holds fork.post and applications.create only (the route gates)
// but not skills.create or tools.create is refused, and the tables of the
// target project hold no new row (#4975).

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

// forkWrittenTables are the tables of the target project that a fork writes.
var forkWrittenTables = []string{"applications", "application_versions", "skills", "elitea_tools"}

func forkRowCounts(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	counts := map[string]int{}
	for _, table := range forkWrittenTables {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.`+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		counts[table] = n
	}
	return counts
}

func TestForkRefusalWritesNothingToTheTables(t *testing.T) {
	for _, tc := range forkRefusalBodies {
		if !tc.writes {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			pool := newImportLinkPool(t)
			handler := eliteacore.NewHandler(pool, eliteacore.WithForkCreatePermissions(
				func(*http.Request, string) (bool, error) { return false, nil }, true))
			before := forkRowCounts(t, pool)

			recorder := forkRefusalDo(t, handler, tc.body)
			if recorder.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403; body=%s", recorder.Code, recorder.Body.String())
			}
			after := forkRowCounts(t, pool)
			for _, table := range forkWrittenTables {
				if after[table] != before[table] {
					t.Errorf("%s has %d rows after the refusal, had %d before", table, after[table], before[table])
				}
			}
		})
	}
}

// A caller who holds every create permission forks the same bodies: the check
// does not take away what the permissions give.
func TestForkWithTheCreatePermissionsWritesTheToolkit(t *testing.T) {
	pool := newImportLinkPool(t)
	handler := eliteacore.NewHandler(pool, eliteacore.WithForkCreatePermissions(
		func(*http.Request, string) (bool, error) { return true, nil }, true))
	body := `{"applications":[{"name":"a"}],"skills":[` + forkSkillEntry + `],"toolkits":[` + forkToolkitEntry + `]}`

	recorder := forkRefusalDo(t, handler, body)
	if recorder.Code == http.StatusForbidden {
		t.Fatalf("status = 403 for a caller who holds the permissions; body=%s", recorder.Body.String())
	}
	after := forkRowCounts(t, pool)
	// The application in the body has no version, so the fork writes no application.
	// The toolkit is the row that only the create permission lets through.
	if after["elitea_tools"] == 0 {
		t.Errorf("rows after the fork = %v, want a toolkit", after)
	}
}
