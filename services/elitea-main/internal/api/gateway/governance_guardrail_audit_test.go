package gateway

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func guardrailRow(enabled bool, failMode string, actions ...string) *GovernanceRow {
	detectors := make([]any, 0, len(actions))
	for i, a := range actions {
		detectors = append(detectors, map[string]any{
			"type": "regex", "action": a, "name": "d" + string(rune('a'+i)),
			"patterns": []any{"sk-[A-Za-z0-9]{20,}"},
		})
	}
	g := map[string]any{"stage": "input", "detectors": detectors}
	if failMode != "" {
		g["fail_mode"] = failMode
	}
	return &GovernanceRow{
		ID: "6f1c9a52-3d0e-4b7a-9c41-2b8e0d7f5a10", Type: guardrailType, Section: "governance",
		Name: "no-keys", Enabled: enabled, Data: map[string]any{"guardrail": g},
	}
}

// appended fills what the appender sets, so Validate checks the rest.
func appended(e securityaudit.SecurityEvent) securityaudit.SecurityEvent {
	e.ID, e.Source, e.Time = uuid.NewString(), "elitea-main", time.Now().UTC()
	return e
}

func TestControlDisabledChanges(t *testing.T) {
	disabled, open := securitysignal.ChangeGuardrailRowDisabled, securitysignal.ChangeFailModeOpen
	routing := &GovernanceRow{ID: "x", Type: "routing_rule", Enabled: true, Data: map[string]any{}}
	cases := []struct {
		name          string
		before, after *GovernanceRow
		want          []string
	}{
		{"create enabled", nil, guardrailRow(true, "", "block"), nil},
		{"create disabled", nil, guardrailRow(false, "open", "flag"), nil},
		{"disable", guardrailRow(true, "", "block"), guardrailRow(false, "", "block"), []string{disabled}},
		{"enable", guardrailRow(false, "", "block"), guardrailRow(true, "", "block"), nil},
		{"delete enabled", guardrailRow(true, "", "block"), nil, []string{disabled}},
		{"delete disabled", guardrailRow(false, "", "block"), nil, nil},
		{"type change of an enabled row", guardrailRow(true, "", "block"), routing, []string{disabled}},
		{"type change of a disabled row", guardrailRow(false, "", "flag"), routing, nil},
		{"named closed to open", guardrailRow(true, "closed", "block"), guardrailRow(true, "open", "block"), []string{open}},
		{"effective flip with fail_mode absent", guardrailRow(true, "", "block"), guardrailRow(true, "", "flag"), []string{open}},
		{"closed to open on a disabled row", guardrailRow(false, "closed", "flag"), guardrailRow(false, "open", "flag"), []string{open}},
		{"disable and open at once", guardrailRow(true, "", "mask"), guardrailRow(false, "open", "mask"), []string{disabled, open}},
		{"open to closed", guardrailRow(true, "open", "block"), guardrailRow(true, "", "block"), nil},
		{"repeat", guardrailRow(true, "", "block"), guardrailRow(true, "", "block"), nil},
		{"another kind", routing, routing, nil},
	}
	for _, c := range cases {
		if got := controlDisabledChanges(c.before, c.after); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestGuardrailAuditEventNamesFieldsNotValues(t *testing.T) {
	before := guardrailRow(true, "", "block")
	after := guardrailRow(false, "", "flag")
	after.Data["guardrail"].(map[string]any)["timeout_ms"] = 900.0
	e, ok := guardrailAuditEvent(before, after, "user:00000000-0000-0000-0000-000000000007")
	if !ok {
		t.Fatal("no event")
	}
	if e.Type != securityaudit.TypeConfigChanged || e.Action != ActionGuardrailUpdated || e.ResourceType != "guardrail" ||
		e.ResourceID != before.ID || e.PrincipalRef != "user:00000000-0000-0000-0000-000000000007" {
		t.Fatalf("event = %+v", e)
	}
	for _, want := range []string{"field:enabled", "field:data.guardrail.detectors", "field:data.guardrail.timeout_ms",
		"type:guardrail", "name:no-keys", "enabled:false", "fail_mode:open"} {
		if !slices.Contains(e.Reasons, want) {
			t.Errorf("reasons %v lack %q", e.Reasons, want)
		}
	}
	if got := securityaudit.ControlDisabledChanges(e); !slices.Equal(got, []string{
		securitysignal.ChangeGuardrailRowDisabled, securitysignal.ChangeFailModeOpen,
	}) {
		t.Errorf("marks %v", got)
	}
	for _, reason := range e.Reasons {
		if strings.Contains(reason, "sk-") || strings.Contains(reason, "A-Za-z") {
			t.Fatalf("a reason carries the pattern: %q", reason)
		}
	}
	if err := appended(e).Validate(); err != nil {
		t.Fatalf("the event is not valid: %v", err)
	}
}

func TestGuardrailAuditEventEdges(t *testing.T) {
	row := guardrailRow(true, "", "block")
	if _, ok := guardrailAuditEvent(row, guardrailRow(true, "", "block"), ""); ok {
		t.Fatal("a repeat of the stored row wrote an event")
	}
	routing := &GovernanceRow{ID: "x", Type: "routing_rule", Data: map[string]any{}}
	if _, ok := guardrailAuditEvent(nil, routing, ""); ok {
		t.Fatal("a routing rule wrote a guardrail event")
	}
	created, ok := guardrailAuditEvent(nil, row, "")
	if !ok || created.Action != ActionGuardrailCreated || len(securityaudit.ControlDisabledChanges(created)) != 0 {
		t.Fatalf("create = %+v", created)
	}
	deleted, ok := guardrailAuditEvent(row, nil, "")
	if !ok || deleted.Action != ActionGuardrailDeleted ||
		!slices.Equal(securityaudit.ControlDisabledChanges(deleted), []string{securitysignal.ChangeGuardrailRowDisabled}) {
		t.Fatalf("delete = %+v", deleted)
	}
	// A name outside the reason grammar is not named; the row id is.
	odd := guardrailRow(true, "", "block")
	odd.Name = "No Secrets!"
	e, _ := guardrailAuditEvent(nil, odd, "")
	for _, reason := range e.Reasons {
		if strings.HasPrefix(reason, "name:") {
			t.Fatalf("named %q", reason)
		}
	}
	if err := appended(e).Validate(); err != nil {
		t.Fatal(err)
	}
	moved, _ := guardrailAuditEvent(row, routing, "")
	if !slices.Contains(moved.Reasons, "from_type:guardrail") || !slices.Contains(moved.Reasons, "type:routing_rule") {
		t.Fatalf("type change reasons %v", moved.Reasons)
	}
}

// The event always names who made the change, or says it could not be told.
func TestGovernancePrincipal(t *testing.T) {
	cases := []struct {
		user *auth.User
		want string
	}{
		{&auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}, "user:00000000-0000-0000-0000-000000000007"},
		{&auth.User{ID: "x", UserID: "", TokenID: "00000000-0000-0000-0000-000000000041"}, "token:00000000-0000-0000-0000-000000000041"},
		{&auth.User{ID: "svc"}, "unknown"},
		{nil, "unknown"},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodPut, "/governance/x", nil)
		if c.user != nil {
			r = r.WithContext(auth.ContextWithUser(r.Context(), *c.user))
		}
		got := governancePrincipal(r)
		if got != c.want {
			t.Errorf("principal of %+v = %q, want %q", c.user, got, c.want)
		}
		e, _ := guardrailAuditEvent(nil, guardrailRow(true, "", "block"), got)
		if err := appended(e).Validate(); err != nil {
			t.Errorf("principal %q makes an invalid event: %v", got, err)
		}
	}
}
