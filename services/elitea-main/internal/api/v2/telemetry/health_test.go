package telemetry_test

// The Client health read (ADR-0058 E9.12, issue 2704): the aggregates of a
// seeded window, every kind once with its policy, a dense 24-hour series,
// and no user id, email or message text anywhere in the answer. The
// database half is health_postgres_integration_test.go.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type fixedHealth struct {
	health repos.ClientHealth
	err    error
	asked  time.Time
}

func (f *fixedHealth) Read(_ context.Context, now time.Time) (repos.ClientHealth, error) {
	f.asked = now
	return f.health, f.err
}

var healthNow = time.Date(2026, 12, 13, 10, 25, 0, 0, time.UTC)

func serveHealth(t *testing.T, cfg telemetry.HealthConfig) (int, string) {
	t.Helper()
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return healthNow }
	}
	rec := httptest.NewRecorder()
	telemetry.NewHealth(cfg).Serve(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	return rec.Code, rec.Body.String()
}

func policyOf(policy platformconfig.ClientTelemetryPolicy) telemetry.PolicySource {
	return func(context.Context) (platformconfig.ClientTelemetryPolicy, error) { return policy, nil }
}

func TestClientHealthAnswersTheAggregatesOfTheWindow(t *testing.T) {
	store := &fixedHealth{health: repos.ClientHealth{
		Reports: 5, Users: 2,
		Oldest: healthNow.Add(-30 * time.Hour), Newest: healthNow.Add(-time.Minute),
		Kinds: []repos.ClientHealthKindCount{{Kind: "web", Reports: 4, Users: 2}, {Kind: "mobile", Reports: 1, Users: 1}},
		Groups: []repos.ClientHealthGroupCount{
			{Kind: "web", Platform: "web", AppVersion: "1.2.3", Reports: 4},
			{Kind: "mobile", Platform: "ios", AppVersion: "1.0.0", Reports: 1},
		},
		Hours: []repos.ClientHealthHour{
			{Start: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC), Kind: "web", Reports: 3},
			{Start: time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC), Kind: "mobile", Reports: 1},
			// Outside the 24 hours: dropped, never wrapped into a bucket.
			{Start: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC), Kind: "web", Reports: 9},
		},
		Errors: []repos.ClientHealthError{
			{Kind: "web", ErrorClass: "TypeError", Route: "/agents/:id", Reports: 3, LatestAt: healthNow.Add(-time.Minute), LatestSupportReference: strings.Repeat("ab", 16)},
			{Kind: "mobile", ErrorClass: "NetworkError", Reports: 1, LatestAt: healthNow.Add(-2 * time.Hour)},
		},
	}}
	policy := platformconfig.DefaultClientTelemetryPolicy()
	policy.Desktop = platformconfig.TelemetryForbidden
	code, body := serveHealth(t, telemetry.HealthConfig{Store: store, Policy: policyOf(policy)})
	if code != http.StatusOK {
		t.Fatalf("status %d %s, want 200", code, body)
	}
	if !store.asked.Equal(healthNow) {
		t.Fatalf("the store was asked for %v, want the handler's clock", store.asked)
	}
	var got telemetry.ClientHealthView
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Reports != 5 || got.ReportingUsers != 2 || got.Level != platformconfig.TelemetryLevelErrors {
		t.Fatalf("totals %+v", got)
	}
	if got.OldestAt == nil || !got.OldestAt.Equal(healthNow.Add(-30*time.Hour)) || got.NewestAt == nil {
		t.Fatalf("oldest/newest %v %v", got.OldestAt, got.NewestAt)
	}
	wantKinds := []telemetry.ClientHealthKindView{
		{Kind: "web", Policy: platformconfig.TelemetryDefaultOn, Reports: 4, ReportingUsers: 2},
		{Kind: "desktop", Policy: platformconfig.TelemetryForbidden},
		{Kind: "mobile", Policy: platformconfig.TelemetryDefaultOff, Reports: 1, ReportingUsers: 1},
	}
	if len(got.Kinds) != len(wantKinds) {
		t.Fatalf("kinds %+v", got.Kinds)
	}
	for i, want := range wantKinds {
		if got.Kinds[i] != want {
			t.Fatalf("kind %d = %+v, want %+v", i, got.Kinds[i], want)
		}
	}
	if len(got.Hours) != 24 {
		t.Fatalf("%d hours, want 24", len(got.Hours))
	}
	if first, last := got.Hours[0], got.Hours[23]; !first.Start.Equal(time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC)) ||
		first.Mobile != 1 || !last.Start.Equal(time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)) || last.Web != 3 {
		t.Fatalf("series ends %+v %+v", first, last)
	}
	var total int64
	for _, hour := range got.Hours {
		total += hour.Web + hour.Desktop + hour.Mobile
	}
	if total != 4 {
		t.Fatalf("the series holds %d reports, want 4 (the hour outside the range is dropped)", total)
	}
	if len(got.Versions) != 2 || got.Versions[1].Platform != "ios" {
		t.Fatalf("versions %+v", got.Versions)
	}
	if len(got.TopErrors) != 2 || got.TopErrors[0].RouteTemplate == nil || *got.TopErrors[0].RouteTemplate != "/agents/:id" ||
		got.TopErrors[0].LatestSupportReference == nil || got.TopErrors[1].RouteTemplate != nil || got.TopErrors[1].LatestSupportReference != nil {
		t.Fatalf("top errors %s", body)
	}
	assertNoPersonalField(t, body)
}

// assertNoPersonalField fails when the answer carries a field that names a
// person or the text of a report.
func assertNoPersonalField(t *testing.T, body string) {
	t.Helper()
	var generic any
	if err := json.Unmarshal([]byte(body), &generic); err != nil {
		t.Fatal(err)
	}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch value := v.(type) {
		case map[string]any:
			for key, child := range value {
				switch key {
				case "user_id", "user", "email", "message", "user_name", "stack", "breadcrumbs":
					t.Fatalf("the answer carries %s.%s", path, key)
				}
				walk(path+"."+key, child)
			}
		case []any:
			for _, child := range value {
				walk(path+"[]", child)
			}
		}
	}
	walk("$", generic)
}

func TestClientHealthOfAnEmptyWindowNamesEveryKindAndNoTime(t *testing.T) {
	code, body := serveHealth(t, telemetry.HealthConfig{
		Store:  &fixedHealth{},
		Policy: policyOf(platformconfig.DefaultClientTelemetryPolicy()),
	})
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{`"oldest_at":null`, `"newest_at":null`, `"top_errors":[]`, `"versions":[]`, `"kind":"desktop","policy":"default_off","reports":0`} {
		if !strings.Contains(body, want) {
			t.Fatalf("the empty answer lacks %s: %s", want, body)
		}
	}
}

func TestClientHealthSaysThePolicyIsUnknownWhenTheSectionCannotBeRead(t *testing.T) {
	failing := func(context.Context) (platformconfig.ClientTelemetryPolicy, error) {
		return platformconfig.ClientTelemetryPolicy{}, errors.New("down")
	}
	for name, source := range map[string]telemetry.PolicySource{"failing": failing, "nil": nil} {
		_, body := serveHealth(t, telemetry.HealthConfig{Store: &fixedHealth{}, Policy: source})
		if strings.Contains(body, `"forbidden"`) || strings.Count(body, `"policy":"unknown"`) != 3 || !strings.Contains(body, `"level":"unknown"`) {
			t.Fatalf("%s policy source: %s, want every kind unknown, never a guessed policy", name, body)
		}
	}
}

func TestClientHealthAnswers503WithoutAWindow(t *testing.T) {
	if code, _ := serveHealth(t, telemetry.HealthConfig{}); code != http.StatusServiceUnavailable {
		t.Fatalf("no store: %d, want 503", code)
	}
	code, body := serveHealth(t, telemetry.HealthConfig{Store: &fixedHealth{err: errors.New("pool closed")}})
	if code != http.StatusServiceUnavailable || strings.Contains(body, "pool closed") {
		t.Fatalf("a failed read: %d %s, want 503 without the cause", code, body)
	}
}
