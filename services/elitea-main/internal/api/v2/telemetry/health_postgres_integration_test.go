package telemetry_test

// The Client health read against a real PostgreSQL (ADR-0058 E9.12, issue
// 2704): a window seeded through the window store of E9.1c (shared 0347),
// read through the route. The counts per kind, version and hour, the top
// errors with the support reference of their NEWEST report, the distinct
// reporting people, and no user id, email or message text: the seeded
// messages carry a marker searched for in the whole answer. Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

const healthMessageMarker = "marker-of-the-message-text"

func TestClientHealthReadsTheSeededWindow(t *testing.T) {
	pool := cspPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	now := time.Now().UTC()
	window := repos.NewClientTelemetryRecent(pool)
	older, newer := strings.Repeat("a1", 16), strings.Repeat("b2", 16)
	seed := []repos.ClientTelemetryRecentEntry{
		{ReceivedAt: now.Add(-3 * time.Hour), ClientKind: "web", AppVersion: "1.2.3", Platform: "web", ErrorClass: "TypeError", Route: "/agents/:id", SupportReference: older, UserID: objectids.UserIDFromTestNumber(9100041)},
		{ReceivedAt: now.Add(-2 * time.Hour), ClientKind: "web", AppVersion: "1.2.3", Platform: "web", ErrorClass: "TypeError", Route: "/agents/:id", SupportReference: newer, UserID: objectids.UserIDFromTestNumber(9100042)},
		{ReceivedAt: now.Add(-1 * time.Hour), ClientKind: "web", AppVersion: "1.2.3", Platform: "web", ErrorClass: "TypeError", Route: "/agents/:id", UserID: objectids.UserIDFromTestNumber(9100041)},
		{ReceivedAt: now.Add(-30 * time.Hour), ClientKind: "web", AppVersion: "1.2.2", Platform: "web", ErrorClass: "RangeError", UserID: objectids.UserIDFromTestNumber(9100041)},
		{ReceivedAt: now.Add(-10 * time.Minute), ClientKind: "mobile", AppVersion: "1.0.0", Platform: "ios", ErrorClass: "NetworkError", Route: "/chat", SupportReference: older, UserID: objectids.UserIDFromTestNumber(9100043)},
	}
	for i := range seed {
		seed[i].Message = healthMessageMarker + " sent by user@example.com"
		if _, err := window.Insert(ctx, seed[i]); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}

	code, body := serveHealth(t, telemetry.HealthConfig{
		Store:  repos.NewClientTelemetryHealth(pool),
		Policy: policyOf(platformconfig.DefaultClientTelemetryPolicy()),
		Now:    func() time.Time { return now },
	})
	if code != http.StatusOK {
		t.Fatalf("status %d %s", code, body)
	}
	// The seeded user ids are 7 digits so no timestamp in the answer can carry
	// them: ":43" was in "20:37:43" on a run whose clock read 43 seconds.
	for _, leak := range []string{healthMessageMarker, "user@example.com", "9100041", "9100042", "9100043"} {
		if strings.Contains(body, leak) {
			t.Fatalf("the answer carries %q: %s", leak, body)
		}
	}
	assertNoPersonalField(t, body)
	var got telemetry.ClientHealthView
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Reports != 5 || got.ReportingUsers != 3 {
		t.Fatalf("reports %d users %d, want 5 and 3", got.Reports, got.ReportingUsers)
	}
	if got.OldestAt == nil || got.OldestAt.Sub(now.Add(-30*time.Hour)).Abs() > time.Second {
		t.Fatalf("oldest %v, want 30 hours ago", got.OldestAt)
	}
	if got.Kinds[0].Kind != "web" || got.Kinds[0].Reports != 4 || got.Kinds[0].ReportingUsers != 2 ||
		got.Kinds[1].Kind != "desktop" || got.Kinds[1].Reports != 0 || got.Kinds[1].Policy != platformconfig.TelemetryDefaultOff ||
		got.Kinds[2].Kind != "mobile" || got.Kinds[2].Reports != 1 {
		t.Fatalf("kinds %+v", got.Kinds)
	}
	var web, mobile int64
	for _, hour := range got.Hours {
		web += hour.Web
		mobile += hour.Mobile
	}
	if web != 3 || mobile != 1 {
		t.Fatalf("the 24 hours hold web %d mobile %d, want 3 and 1 (the 30-hour-old report is outside)", web, mobile)
	}
	if len(got.Versions) != 3 || got.Versions[0].AppVersion != "1.2.3" || got.Versions[0].Reports != 3 {
		t.Fatalf("versions %+v", got.Versions)
	}
	if len(got.TopErrors) != 3 {
		t.Fatalf("top errors %+v", got.TopErrors)
	}
	top := got.TopErrors[0]
	if top.ErrorClass != "TypeError" || top.Reports != 3 || top.RouteTemplate == nil || *top.RouteTemplate != "/agents/:id" {
		t.Fatalf("top error %+v", top)
	}
	// The newest report of the group had no reference: the list says none,
	// never an older report's.
	if top.LatestSupportReference != nil {
		t.Fatalf("latest support reference %q, want none (the newest report had none)", *top.LatestSupportReference)
	}
	if mobileErr := got.TopErrors[1]; mobileErr.Kind != "mobile" || mobileErr.LatestSupportReference == nil || *mobileErr.LatestSupportReference != older {
		t.Fatalf("second error %+v", mobileErr)
	}
	if last := got.TopErrors[2]; last.ErrorClass != "RangeError" || last.RouteTemplate != nil {
		t.Fatalf("third error %+v", last)
	}
}

// The platform and app version come from the report, so the version list
// is bounded by the read, not by the window.
func TestClientHealthVersionsAreAtMostTwenty(t *testing.T) {
	pool := cspPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.client_telemetry_recent
    (received_at, client_kind, app_version, platform, error_class, message, user_id)
SELECT now() - (g * interval '1 second'), 'web', '1.0.' || g, 'web', 'Error', 'seeded', '00000000-0000-0000-0000-000000000007'
  FROM generate_series(1, 30) AS g`); err != nil {
		t.Fatal(err)
	}
	health, err := repos.NewClientTelemetryHealth(pool).Read(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(health.Groups) != repos.ClientHealthVersions || health.Reports != 30 {
		t.Fatalf("%d version groups of %d reports, want %d of 30", len(health.Groups), health.Reports, repos.ClientHealthVersions)
	}
}

func TestClientHealthTopErrorsAreAtMostTen(t *testing.T) {
	pool := cspPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.client_telemetry_recent
    (received_at, client_kind, app_version, platform, error_class, message, user_id)
SELECT now() - (g * interval '1 minute'), 'web', '1.0.0', 'web', 'Error' || g, 'seeded', '00000000-0000-0000-0000-000000000007'
  FROM generate_series(1, 15) AS g`); err != nil {
		t.Fatal(err)
	}
	health, err := repos.NewClientTelemetryHealth(pool).Read(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(health.Errors) != repos.ClientHealthTopErrors || health.Errors[0].ErrorClass != "Error1" {
		t.Fatalf("%d errors, first %+v; want 10, newest first among equal counts", len(health.Errors), health.Errors[0])
	}
	if health.Users != 1 || health.Reports != 15 {
		t.Fatalf("totals %+v", health)
	}
}
