package eliteacore_test

// The central member routes derive access.admin_membership_granted from
// their project_membership events (ADR-0059 R1.6, issue #2510): a write by
// an actor who is not a member of the project raises it, a member's write
// does not, and a request that writes several memberships is a bulk write.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func TestTheCentralMemberRoutesDeriveMembershipSignals(t *testing.T) {
	pool := newUsersWritePostgresPool(t)
	prepareUsersWriteFixture(t, pool)
	signaltest.ApplyLedger(t, pool)
	// The heads of the signal chains take a project GUID and carry closed_to.
	applyFile(t, pool, "shared/0433_ledger_guid_chains.sql")
	applyTable(t, pool, "shared/0432_audit_guid_chains.sql", "CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_chain_closures")
	signaltest.Install(t)
	router := usersWriteRouter(eliteacore.NewHandler(pool, eliteacore.WithPermissionResolver(superAdminCaller{})))
	central := fmt.Sprintf("/admin/users/administration/%s", usersWriteProjectID)

	// The actor (user 1) is a member of the project: its invite raises none.
	if recorder := usersWriteDo(t, router, http.MethodPost, central,
		map[string]any{"emails": []string{"e2e-signal-by-member@autotest.local"}, "roles": []string{"editor"}}); recorder.Code != http.StatusOK {
		t.Fatalf("member invite = %d: %s", recorder.Code, recorder.Body.String())
	}
	if n := len(membershipEvents(t, pool)); n != 1 {
		t.Fatalf("%d events, want 1", n)
	}
	if got := signaltest.Signals(t, pool); len(got) != 0 {
		t.Fatalf("a member's write raised %+v", got)
	}

	// The actor leaves the project; its writes now reach in from outside.
	if _, err := pool.Exec(context.Background(),
		`DELETE FROM public.auth_core__project_user_role WHERE project_id = $1 AND user_id = '00000000-0000-0000-0000-000000000001'`, usersWriteProjectID); err != nil {
		t.Fatal(err)
	}
	if recorder := usersWriteDo(t, router, http.MethodPost, central,
		map[string]any{"emails": []string{"e2e-signal-one@autotest.local"}, "roles": []string{"viewer"}}); recorder.Code != http.StatusOK {
		t.Fatalf("non-member invite = %d: %s", recorder.Code, recorder.Body.String())
	}
	got := signaltest.Signals(t, pool)
	if len(got) != 1 || got[0].Type != securitysignal.TypeAdminMembershipGranted ||
		got[0].Severity != securitysignal.SeverityMedium || got[0].ProjectID != usersWriteProjectID {
		t.Fatalf("signals after a non-member's invite = %+v, want one medium in the project", got)
	}

	// Two memberships in one request: a bulk write, high each.
	if recorder := usersWriteDo(t, router, http.MethodPost, central,
		map[string]any{"emails": []string{"e2e-signal-two@autotest.local", "e2e-signal-three@autotest.local"}, "roles": []string{"viewer"}}); recorder.Code != http.StatusOK {
		t.Fatalf("bulk invite = %d: %s", recorder.Code, recorder.Body.String())
	}
	got = signaltest.Signals(t, pool)
	if len(got) != 3 || got[1].Severity != securitysignal.SeverityHigh || got[2].Severity != securitysignal.SeverityHigh {
		t.Fatalf("signals after a bulk invite = %+v, want two more at high", got)
	}
}
