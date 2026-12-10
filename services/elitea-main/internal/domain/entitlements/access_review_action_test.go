package entitlements

import (
	"testing"
	"time"
)

// The text the export's audit row has always carried, and its reading.
func TestAnAccessReviewActionReadsBack(t *testing.T) {
	from := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.FixedZone("CET", 3600))
	action := AccessReviewAction("csv", []string{SetRoleHolders, SetElevations},
		map[string]int{SetRoleHolders: 4, SetElevations: 0}, AccessReviewPeriod{From: from, To: to})
	if want := "export access review csv: role_holders=4 elevations=0; period 2026-11-01T00:00:00Z to 2026-11-30T23:00:00Z"; action != want {
		t.Fatalf("action = %q, want %q", action, want)
	}
	summary, ok := ParseAccessReviewAction(action)
	if !ok || summary.Format != "csv" || len(summary.Sets) != 2 ||
		summary.Sets[0] != (AccessReviewSetCount{Set: SetRoleHolders, Rows: 4}) ||
		summary.Sets[1] != (AccessReviewSetCount{Set: SetElevations, Rows: 0}) ||
		summary.From == nil || !summary.From.Equal(from) || summary.To == nil || !summary.To.Equal(to) {
		t.Fatalf("summary = %+v, %v", summary, ok)
	}

	open, ok := ParseAccessReviewAction(AccessReviewAction("json", AccessReviewSets, map[string]int{}, AccessReviewPeriod{}))
	if !ok || open.Format != "json" || len(open.Sets) != 4 || open.From != nil || open.To != nil {
		t.Fatalf("an open period: %+v, %v", open, ok)
	}
}

func TestAnotherActionIsNotAnAccessReview(t *testing.T) {
	for _, action := range []string{
		"",
		"member.add",
		"export access review csv",
		"export access review : tokens=1; period open to open",
		"export access review csv: tokens=1",
		"export access review csv: tokens=x; period open to open",
		"export access review csv: tokens=-1; period open to open",
		"export access review csv: secrets=1; period open to open",
		"export access review csv: tokens=1; period yesterday to open",
		"export access review csv: tokens=1; period open",
	} {
		if summary, ok := ParseAccessReviewAction(action); ok {
			t.Errorf("%q read as %+v", action, summary)
		}
	}
}
