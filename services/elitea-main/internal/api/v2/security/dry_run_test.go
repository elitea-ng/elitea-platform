package security

// The rule dry run's route (ADR-0058 E5.15, issue 2417) over a fake
// service: it needs security.signals.manage (view alone is 403), a draft
// outside the bounds or a range over 30 days is 400, the draft and the
// range reach the service, and an answer the scan bound cut short says so.
// The replay itself is rules.Manager.DryRun
// (dry_run_postgres_integration_test.go, rules/dry_run_agree_test.go).

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

const dryRunPath = "/security_signal_rules/derived.admin_membership_spread:dry_run"

func TestTheDryRunNeedsManage(t *testing.T) {
	h := rulesRouter(newFakeRules())
	for _, tc := range []struct {
		permissions []string
		want        int
	}{
		{nil, http.StatusForbidden},
		{[]string{PermissionView}, http.StatusForbidden},
		{[]string{PermissionManage}, http.StatusOK},
	} {
		rec, _ := serveRule(t, h, ruleCall{method: http.MethodPost, path: dryRunPath, body: `{"enabled":true}`,
			permissions: tc.permissions, user: "00000000-0000-0000-0000-000000000007"})
		if rec.Code != tc.want {
			t.Errorf("dry run with %v = %d, want %d (%s)", tc.permissions, rec.Code, tc.want, rec.Body)
		}
	}
}

func TestTheDryRunSendsTheDraftAndTheRange(t *testing.T) {
	service := newFakeRules()
	h := rulesRouter(service)
	manage := []string{PermissionManage}
	rec, annotation := serveRule(t, h, ruleCall{method: http.MethodPost, path: dryRunPath, permissions: manage, user: "00000000-0000-0000-0000-000000000007",
		body: `{"enabled":true,"threshold":4,"window_seconds":1800,"min_confidence":"high",` +
			`"since":"2026-12-01T00:00:00Z","until":"2026-12-08T00:00:00Z"}`})
	if rec.Code != http.StatusOK {
		t.Fatalf("dry run = %d (%s)", rec.Code, rec.Body)
	}
	if len(service.dryRuns) != 1 {
		t.Fatalf("dry runs %+v", service.dryRuns)
	}
	in := service.dryRuns[0]
	if !in.Draft.Enabled || *in.Draft.Threshold != 4 || *in.Draft.WindowSeconds != 1800 || string(*in.Draft.MinConfidence) != "high" ||
		!in.Since.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || !in.Until.Equal(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("the service got %+v", in)
	}
	// Nothing is saved: no update, no reset, and no admin audit annotation
	// of a change.
	if len(service.updates) != 0 || len(service.resets) != 0 || annotation.Action != "" {
		t.Fatalf("a dry run changed something: updates %v resets %v annotation %+v", service.updates, service.resets, annotation)
	}

	for _, body := range []string{
		`{}`, `not json`, `{"enabled":true,"unknown":1}`,
		`{"enabled":true,"threshold":0}`,
		`{"enabled":true,"since":"2026-10-01T00:00:00Z","until":"2026-12-01T00:00:00Z"}`,
	} {
		rec, _ := serveRule(t, h, ruleCall{method: http.MethodPost, path: dryRunPath, body: body, permissions: manage, user: "00000000-0000-0000-0000-000000000007"})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("dry run %s = %d, want 400 (%s)", body, rec.Code, rec.Body)
		}
	}
	rec, _ = serveRule(t, h, ruleCall{method: http.MethodPost, path: "/security_signal_rules/derived.not_registered:dry_run",
		body: `{"enabled":true}`, permissions: manage, user: "00000000-0000-0000-0000-000000000007"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown rule = %d, want 404", rec.Code)
	}
}

func TestTheDryRunSaysWhenTheBoundCutItShort(t *testing.T) {
	service := newFakeRules()
	at := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	service.dryRun = rules.DryRunResult{
		Since: at.Add(-7 * 24 * time.Hour), Until: at, Fires: 1, Scanned: 5, MaxRows: 5,
		Truncated: true, TruncatedBy: rules.TruncatedByRows, Coalesced: 7,
		Matches: []rules.Fire{{At: at, WindowStart: at.Truncate(time.Hour), GroupKinds: "subject", Key: "0123456789abcdef",
			Subject: "user:5e0d3c1a-9f2b-4c7e-a1d8-3b6f2e9c0a47", Members: 3, Contributing: []string{"e1", "e2", "e3"}}},
	}
	rec, _ := serveRule(t, rulesRouter(service), ruleCall{method: http.MethodPost, path: dryRunPath, body: `{"enabled":true}`,
		permissions: []string{PermissionManage}, user: "00000000-0000-0000-0000-000000000007"})
	if rec.Code != http.StatusOK {
		t.Fatalf("dry run = %d (%s)", rec.Code, rec.Body)
	}
	var view DryRunView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if !view.Truncated || view.TruncatedBy == nil || *view.TruncatedBy != "rows" || view.Scanned != 5 || view.MaxRows != 5 {
		t.Fatalf("a cut-short scan reads %+v", view)
	}
	if view.Coalesced != 7 || !view.LowerBound {
		t.Fatalf("coalesced signals do not make the count a lower bound: %+v", view)
	}
	if view.Fires != 1 || len(view.Matches) != 1 || view.Matches[0].GroupKey != "0123456789abcdef" ||
		len(view.Matches[0].ContributingSignalIDs) != 3 || view.Matches[0].Target != nil {
		t.Fatalf("matches %+v", view.Matches)
	}
}

func TestTheDryRunAnswers503WhenTooManyRun(t *testing.T) {
	service := newFakeRules()
	service.dryRunErr = rules.ErrDryRunBusy
	rec, _ := serveRule(t, rulesRouter(service), ruleCall{method: http.MethodPost, path: dryRunPath, body: `{"enabled":true}`,
		permissions: []string{PermissionManage}, user: "00000000-0000-0000-0000-000000000007"})
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("a busy dry run = %d, Retry-After %q (%s)", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
}
