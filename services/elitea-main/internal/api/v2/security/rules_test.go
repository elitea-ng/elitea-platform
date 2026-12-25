package security

// The rules API (ADR-0058 E5.13a, issue 2415) over a fake service: the
// list needs security.signals.view, the update and the reset need
// security.signals.manage, there is no delete route, out-of-bounds values
// are refused, and a change reaches the service with its author (which
// writes the config.changed event in the change's transaction:
// rules/overrides_postgres_integration_test.go) and names the rule in the
// admin audit row of the request.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// fakeRules validates like the manager and records each change.
type fakeRules struct {
	rule    rules.Rule
	updates []rules.OverrideInput
	authors []objectids.UserID
	resets  []string
	// dryRuns records each dry run; dryRun is its answer.
	dryRuns []rules.DryRunInput
	dryRun  rules.DryRunResult
	// dryRunErr, when set, is every dry run's answer.
	dryRunErr error
}

func (f *fakeRules) state() rules.RuleState {
	d := rules.EffectiveSettings(f.rule, rules.Override{}, nil)
	return rules.RuleState{Listing: rules.Listing{
		ID: f.rule.ID, Title: f.rule.Title, Types: f.rule.Types, Default: d, Effective: d,
		GroupBy: f.rule.GroupBy, Severity: securitysignal.SeverityHigh,
	}}
}

func (f *fakeRules) List(context.Context) ([]rules.RuleState, error) {
	return []rules.RuleState{f.state()}, nil
}

func (f *fakeRules) Update(_ context.Context, id string, in rules.OverrideInput, author objectids.UserID) (rules.RuleState, error) {
	if id != f.rule.ID {
		return rules.RuleState{}, rules.ErrUnknownRule
	}
	o := rules.Override{Threshold: in.Threshold, MinConfidence: in.MinConfidence, Multiple: in.Multiple}
	if in.WindowSeconds != nil {
		w := time.Duration(*in.WindowSeconds) * time.Second
		o.Window = &w
	}
	if err := rules.CheckOverride(f.rule, o); err != nil {
		return rules.RuleState{}, err
	}
	f.updates, f.authors = append(f.updates, in), append(f.authors, author)
	st := f.state()
	st.Effective = rules.EffectiveSettings(f.rule, o, nil)
	return st, nil
}

func (f *fakeRules) Reset(_ context.Context, id string, author objectids.UserID) (rules.RuleState, error) {
	if id != f.rule.ID {
		return rules.RuleState{}, rules.ErrUnknownRule
	}
	f.resets, f.authors = append(f.resets, id), append(f.authors, author)
	return f.state(), nil
}

func (f *fakeRules) DryRun(_ context.Context, id string, in rules.DryRunInput) (rules.DryRunResult, error) {
	if f.dryRunErr != nil {
		return rules.DryRunResult{}, f.dryRunErr
	}
	if id != f.rule.ID {
		return rules.DryRunResult{}, rules.ErrUnknownRule
	}
	if err := rules.CheckOverride(f.rule, rules.Override{Threshold: in.Draft.Threshold, MinConfidence: in.Draft.MinConfidence}); err != nil {
		return rules.DryRunResult{}, err
	}
	if !in.Since.IsZero() && !in.Until.IsZero() && in.Until.Sub(in.Since) > rules.DryRunMaxRange {
		return rules.DryRunResult{}, rules.ErrDryRunRange
	}
	f.dryRuns = append(f.dryRuns, in)
	res := f.dryRun
	res.RuleID = f.rule.ID
	return res, nil
}

// gate admits a request whose X-Test-Permissions header lists permission,
// as the router's central gate does for a caller who holds it.
func gate(permission string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, p := range strings.Split(r.Header.Get("X-Test-Permissions"), ",") {
				if p == permission {
					next.ServeHTTP(w, r)
					return
				}
			}
			http.Error(w, "forbidden", http.StatusForbidden)
		})
	}
}

func rulesRouter(service RuleService) http.Handler {
	r := chi.NewRouter()
	NewRulesHandler(service).MountAdmin(r, gate(PermissionView), gate(PermissionManage))
	return r
}

// The rule registered the way #2578 registers derived.admin_membership_spread.
func newFakeRules() *fakeRules { return &fakeRules{rule: rules.MembershipSpread()} }

type ruleCall struct {
	method, path, body string
	permissions        []string
	user               string
}

func serveRule(t *testing.T, h http.Handler, c ruleCall) (*httptest.ResponseRecorder, audit.Annotation) {
	t.Helper()
	req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
	req.Header.Set("X-Test-Permissions", strings.Join(c.permissions, ","))
	ctx, slot := audit.ContextWithAnnotationSlot(req.Context())
	if c.user != "" {
		ctx = auth.ContextWithUser(ctx, auth.User{ID: c.user, UserID: c.user})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(ctx))
	annotation, _ := slot.Read()
	return rec, annotation
}

var spreadPath = "/security_signal_rules/" + securitysignal.TypeAdminMembershipSpread

func TestRulesAPIGates(t *testing.T) {
	service := newFakeRules()
	h := rulesRouter(service)
	for _, tc := range []struct {
		call ruleCall
		want int
	}{
		{ruleCall{method: http.MethodGet, path: AdminRulesPath}, http.StatusForbidden},
		{ruleCall{method: http.MethodGet, path: AdminRulesPath, permissions: []string{PermissionManage}}, http.StatusForbidden},
		{ruleCall{method: http.MethodGet, path: AdminRulesPath, permissions: []string{PermissionView}}, http.StatusOK},
		{ruleCall{method: http.MethodPut, path: spreadPath, body: `{"enabled":true}`, permissions: []string{PermissionView}, user: "00000000-0000-0000-0000-000000000007"}, http.StatusForbidden},
		{ruleCall{method: http.MethodPut, path: spreadPath, body: `{"enabled":true}`, permissions: []string{PermissionManage}, user: "00000000-0000-0000-0000-000000000007"}, http.StatusOK},
		{ruleCall{method: http.MethodPost, path: spreadPath + "/reset", permissions: []string{PermissionView}, user: "00000000-0000-0000-0000-000000000007"}, http.StatusForbidden},
		{ruleCall{method: http.MethodPost, path: spreadPath + "/reset", permissions: []string{PermissionManage}, user: "00000000-0000-0000-0000-000000000007"}, http.StatusOK},
	} {
		rec, _ := serveRule(t, h, tc.call)
		if rec.Code != tc.want {
			t.Errorf("%s %s with %v = %d, want %d (%s)", tc.call.method, tc.call.path, tc.call.permissions, rec.Code, tc.want, rec.Body)
		}
	}
}

// The list names each rule's group key and severity (ADR-0058 E5.13c), the
// two columns of the Rules tab.
func TestRulesAPIListsGroupKeyAndSeverity(t *testing.T) {
	rec, _ := serveRule(t, rulesRouter(newFakeRules()), ruleCall{method: http.MethodGet, path: AdminRulesPath, permissions: []string{PermissionView}})
	var list struct {
		Rules []map[string]any `json:"rules"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Rules) != 1 {
		t.Fatalf("list %s: %v", rec.Body, err)
	}
	if got := list.Rules[0]["group_key"]; got != "actor" {
		t.Errorf("group_key = %v, want actor", got)
	}
	if got := list.Rules[0]["severity"]; got != "high" {
		t.Errorf("severity = %v, want high", got)
	}
}

// No rule can be deleted: no DELETE route answers, whatever the caller holds.
func TestRulesAPIHasNoDeleteRoute(t *testing.T) {
	h := rulesRouter(newFakeRules())
	all := []string{PermissionView, PermissionManage}
	for _, path := range []string{spreadPath, spreadPath + "/reset", AdminRulesPath} {
		rec, _ := serveRule(t, h, ruleCall{method: http.MethodDelete, path: path, permissions: all, user: "00000000-0000-0000-0000-000000000007"})
		if rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusNotFound {
			t.Errorf("DELETE %s = %d, want no route", path, rec.Code)
		}
	}
	var routes []string
	if err := chi.Walk(h.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes = append(routes, method+" "+route)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, route := range routes {
		if strings.HasPrefix(route, http.MethodDelete) {
			t.Errorf("a DELETE route is mounted: %s", route)
		}
	}
	if len(routes) != 4 {
		t.Errorf("routes %v, want the list, the update, the reset and the dry run", routes)
	}
}

func TestRulesAPIRefusesOutOfBoundsValues(t *testing.T) {
	service := newFakeRules()
	h := rulesRouter(service)
	manage := []string{PermissionManage}
	for _, body := range []string{
		`{"enabled":true,"threshold":0}`,
		`{"enabled":true,"threshold":10001}`,
		`{"enabled":true,"window_seconds":59}`,
		`{"enabled":true,"window_seconds":604801}`,
		`{"enabled":true,"min_confidence":"certain"}`,
		`{"enabled":true,"params":{"multiple":3}}`,
	} {
		rec, _ := serveRule(t, h, ruleCall{method: http.MethodPut, path: spreadPath, body: body, permissions: manage, user: "00000000-0000-0000-0000-000000000007"})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400 (%s)", body, rec.Code, rec.Body)
		}
	}
	for _, body := range []string{`{}`, `{"enabled":"yes"}`, `{"enabled":true,"unknown":1}`, `not json`} {
		rec, _ := serveRule(t, h, ruleCall{method: http.MethodPut, path: spreadPath, body: body, permissions: manage, user: "00000000-0000-0000-0000-000000000007"})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400", body, rec.Code)
		}
	}
	if len(service.updates) != 0 {
		t.Fatalf("a refused body reached the service: %+v", service.updates)
	}
	rec, _ := serveRule(t, h, ruleCall{method: http.MethodPut, path: "/security_signal_rules/derived.not_registered",
		body: `{"enabled":true}`, permissions: manage, user: "00000000-0000-0000-0000-000000000007"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown rule = %d, want 404", rec.Code)
	}
	// A change needs a signed-in person (the author of the audit event).
	rec, _ = serveRule(t, h, ruleCall{method: http.MethodPut, path: spreadPath, body: `{"enabled":true}`, permissions: manage})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("a change with no user = %d, want 401", rec.Code)
	}
}

// A rule change reaches the service with its author and names the rule in
// the admin audit row; the list shows defaults, effective values and bounds.
func TestARuleChangeIsAudited(t *testing.T) {
	service := newFakeRules()
	h := rulesRouter(service)
	rec, annotation := serveRule(t, h, ruleCall{method: http.MethodPut, path: spreadPath,
		body: `{"enabled":true,"threshold":10,"window_seconds":3600}`, permissions: []string{PermissionManage}, user: "00000000-0000-0000-0000-000000000007"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d (%s)", rec.Code, rec.Body)
	}
	if len(service.updates) != 1 || service.authors[0] != objectids.UserIDFromTestNumber(7) || *service.updates[0].Threshold != 10 {
		t.Fatalf("updates %+v authors %v", service.updates, service.authors)
	}
	if annotation.Action != "security_signal_rule.updated" || annotation.EntityType != "security_signal_rule" ||
		annotation.EntityName != securitysignal.TypeAdminMembershipSpread {
		t.Fatalf("audit annotation %+v", annotation)
	}
	var view RuleView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Effective.Threshold != 10 || view.Effective.WindowSeconds != 3600 || view.Defaults.Threshold != rules.MembershipSpreadThreshold || view.Deletable {
		t.Fatalf("view %+v", view)
	}

	_, annotation = serveRule(t, h, ruleCall{method: http.MethodPost, path: spreadPath + "/reset",
		permissions: []string{PermissionManage}, user: "00000000-0000-0000-0000-000000000007"})
	if len(service.resets) != 1 || annotation.Action != "security_signal_rule.reset" {
		t.Fatalf("resets %v annotation %+v", service.resets, annotation)
	}

	rec, _ = serveRule(t, h, ruleCall{method: http.MethodGet, path: AdminRulesPath, permissions: []string{PermissionView}})
	var list RuleList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Rules) != 1 || list.Rules[0].RuleID != securitysignal.TypeAdminMembershipSpread ||
		list.Rules[0].Bounds.MinWindowSeconds != 60 || list.Rules[0].Bounds.MaxThreshold != rules.MaxThreshold ||
		list.Rules[0].Override != nil || list.Rules[0].Effective.Multiple != nil {
		t.Fatalf("list %+v", list)
	}
}

func TestRulesAPIWithoutAServiceAnswers503(t *testing.T) {
	var manager *rules.Manager
	h := rulesRouter(manager)
	rec, _ := serveRule(t, h, ruleCall{method: http.MethodGet, path: AdminRulesPath, permissions: []string{PermissionView}})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET = %d, want 503", rec.Code)
	}
}

func TestRuleErrorsMapToStatus(t *testing.T) {
	for err, want := range map[error]int{
		fmt.Errorf("%w: x", rules.ErrUnknownRule):         http.StatusNotFound,
		fmt.Errorf("%w: x", rules.ErrOverrideOutOfBounds): http.StatusBadRequest,
		fmt.Errorf("%w: 9", rules.ErrNotifyRoute):         http.StatusBadRequest,
		errors.New("database down"):                       http.StatusInternalServerError,
	} {
		rec := httptest.NewRecorder()
		writeRuleError(context.Background(), rec, err)
		if rec.Code != want {
			t.Errorf("%v = %d, want %d", err, rec.Code, want)
		}
	}
}
