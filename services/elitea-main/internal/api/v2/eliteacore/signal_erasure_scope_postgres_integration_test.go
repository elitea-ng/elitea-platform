package eliteacore_test

// Removing a person from ONE project is not erasure (ADR-0058 E0.7d1, issue
// 2334): the person's security signal mapping row is left untouched. Only
// the admin bulk delete of the account erases (internal/api/v2/admin,
// internal/securitysignal erasure tests).

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

func TestProjectRemovalLeavesTheSignalMappingUntouched(t *testing.T) {
	pool := newUsersWritePostgresPool(t)
	prepareUsersWriteFixture(t, pool)
	ctx := context.Background()
	body, err := fs.ReadFile(platformmigrations.Files, "shared/0295_security_signal_subjects.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatalf("apply the subjects migration: %v", err)
	}
	router := usersWriteRouter(eliteacore.NewHandler(pool, eliteacore.WithPermissionResolver(superAdminCaller{})))
	const leaving = "e2e-member@autotest.local"
	userID := memberUserID(t, readMembers(t, router), leaving)
	const surrogate = "0b6a1f3e-58c2-4d71-9e4a-2f7c3d8b1a60"
	if _, err := pool.Exec(ctx, `INSERT INTO elitea_runtime.security_signal_subjects (user_id, surrogate) VALUES ($1::text::bigint, $2)`,
		userID, surrogate); err != nil {
		t.Fatal(err)
	}

	recorder := usersWriteDo(t, router, http.MethodDelete,
		fmt.Sprintf("/admin/users/default/%d?id%%5B%%5D=%s", usersWriteProjectID, userID), nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("DELETE status = %d (body %s)", recorder.Code, recorder.Body.String())
	}
	if _, still := memberRoles(readMembers(t, router), leaving); still {
		t.Fatalf("%s is still a member: the removal proves nothing", leaving)
	}
	var got string
	var pending bool
	if err := pool.QueryRow(ctx, `
SELECT surrogate::text, erasure_pending FROM elitea_runtime.security_signal_subjects WHERE user_id = $1::text::bigint`, userID).
		Scan(&got, &pending); err != nil {
		t.Fatalf("the mapping row is gone after a project removal: %v", err)
	}
	if got != surrogate || pending {
		t.Fatalf("a project removal changed the mapping: %s pending %v", got, pending)
	}
}
