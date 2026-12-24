package adminaccess_test

// A review confirmation derives its signal from its admin.access.changed
// event (ADR-0059 R1.6, issue #2510). The reviewer is not elevated, so the
// change is rated by its other facts, never break_glass; the signal names
// the reviewed elevation in a label.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/provisionalgrants"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func TestAReviewConfirmationDerivesSignalsRatedWithoutTheElevation(t *testing.T) {
	provisionalgrants.EnableForTest(t)
	pool := newElevationDatabase(t)
	signaltest.ApplyLedger(t, pool)
	signaltest.Install(t)
	auditor := seedPerson(t, pool, adminaccess.RoleSecurityAuditor)
	now := time.Now().UTC().Truncate(time.Microsecond)
	elevation := startAt(t, pool, now.Add(-time.Minute), time.Hour)
	grantee := seedPerson(t, pool)
	project, role := seedProject(t, pool)

	if _, err := adminaccess.GiveProvisionalRoles(t.Context(), pool, holderOf(elevation), grantee,
		adminaccess.ModeAdministration, []string{adminaccess.RoleAdmin}, now); err != nil {
		t.Fatalf("give the role: %v", err)
	}
	if err := adminaccess.GiveProvisionalMembership(t.Context(), pool, holderOf(elevation), objectids.ProjectIDFromInt64(project), grantee, []int{role}, now); err != nil {
		t.Fatalf("give the membership: %v", err)
	}
	ended, _ := endElevation(t, pool, adminaccess.ElevationEnd{ID: elevation.ID, Reason: adminaccess.ElevationEndHolder, At: now})
	var confirm []uuid.UUID
	for _, grant := range grantsOf(t, pool, ended.ID) {
		confirm = append(confirm, grant.ID)
	}
	if result, err := review(t, pool, adminaccess.ElevationReview{
		ID: ended.ID, ReviewerUserID: auditor, Outcome: adminaccess.ReviewOutcomeJustified, Confirm: confirm, At: now,
	}); err != nil || result.Confirmed != 2 {
		t.Fatalf("review: %+v %v", result, err)
	}
	if n := len(confirmationEvents(t, pool, grantee)); n != 2 {
		t.Fatalf("%d confirmation events, want 2", n)
	}

	signals := signaltest.Signals(t, pool)
	if len(signals) != 2 {
		t.Fatalf("signals = %+v, want the role and the membership", signals)
	}
	for _, s := range signals {
		switch s.Type {
		case securitysignal.TypeAdminRoleChanged:
			// admin is an administrator role (and locked): raised.
			if s.Severity != securitysignal.SeverityHigh {
				t.Errorf("the role confirmation is %s, want high", s.Severity)
			}
		case securitysignal.TypeAdminMembershipGranted:
			// The reviewer is not a member. Whether the grantee already
			// holds admin depends on the confirmation order: medium or
			// high, never critical.
			if s.Severity != securitysignal.SeverityMedium && s.Severity != securitysignal.SeverityHigh {
				t.Errorf("the membership confirmation is %s", s.Severity)
			}
		default:
			t.Errorf("unexpected signal %s", s.Type)
		}
		if rating, _ := s.Label(securitysignal.LabelRating); rating == securitysignal.RatingBreakGlass {
			t.Errorf("%s is rated break_glass: the reviewer is not elevated", s.Type)
		}
		if reviewed, ok := s.Label(securitysignal.LabelReviewedElevation); !ok || reviewed != ended.ID.String() {
			t.Errorf("%s labels %v do not name the reviewed elevation", s.Type, s.Labels)
		}
		if _, ok := s.Label(securitysignal.LabelElevation); ok {
			t.Errorf("%s labels %v name an elevation it was not made under", s.Type, s.Labels)
		}
	}
}
