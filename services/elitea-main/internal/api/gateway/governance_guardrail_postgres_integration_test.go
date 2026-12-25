package gateway_test

// A guardrail row change writes config.changed, and a detection-weakening
// one raises platform.control_disabled, in the write's transaction (ADR-0058
// decision 8, issue 2636), on the real migrated schema:
// gateway.governance_config, the chained security audit outbox and the
// signal ledger, through the production append observer
// (securitysignal.InstallAuditSignals). Runs when ELITEA_TEST_DATABASE_URL
// is set.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/gateway"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authstatetest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

type guardrailFixture struct {
	t        *testing.T
	pool     *pgxpool.Pool
	appender securityaudit.Appender
}

func newGuardrailFixture(t *testing.T) *guardrailFixture {
	t.Helper()
	pool := authstatetest.Pool(t, 4)
	signaltest.Install(t)
	appender, err := securityaudit.NewPostgresAppender("elitea-main/test")
	if err != nil {
		t.Fatal(err)
	}
	return &guardrailFixture{t: t, pool: pool, appender: appender}
}

// guardrailBody is a guardrail row: enabled, its fail mode ("" for none),
// and the action of its one regex detector. The pattern must never reach an
// event or a signal.
func guardrailBody(name string, enabled bool, failMode, action string) string {
	g := map[string]any{"stage": "input", "detectors": []any{map[string]any{
		"type": "regex", "name": "keys", "action": action, "patterns": []any{"sk-[A-Za-z0-9]{20,}"},
	}}}
	if failMode != "" {
		g["fail_mode"] = failMode
	}
	body, _ := json.Marshal(map[string]any{
		"type": "guardrail", "section": "guardrails", "name": name, "enabled": enabled,
		"data": map[string]any{"guardrail": g},
	})
	return string(body)
}

func (f *guardrailFixture) do(appender securityaudit.Appender, method, path, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	pass := func(next http.Handler) http.Handler { return next }
	r := chi.NewRouter()
	gateway.NewGovernanceHandler(f.pool, gateway.WithGovernanceAudit(appender)).Register(r, gateway.GovernanceGates{
		View: pass, Manage: pass, Holds: func(*http.Request, ...string) bool { return true },
	})
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	ctx := auth.ContextWithUser(request.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, request.WithContext(ctx))
	return w
}

func (f *guardrailFixture) create(body string) string {
	f.t.Helper()
	w := f.do(f.appender, http.MethodPost, "/governance", body)
	if w.Code != http.StatusOK {
		f.t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var row gateway.GovernanceRow
	if err := json.Unmarshal(w.Body.Bytes(), &row); err != nil {
		f.t.Fatal(err)
	}
	return row.ID
}

func (f *guardrailFixture) update(id, body string) {
	f.t.Helper()
	if w := f.do(f.appender, http.MethodPut, "/governance/"+id, body); w.Code != http.StatusOK {
		f.t.Fatalf("update: %d %s", w.Code, w.Body)
	}
}

func (f *guardrailFixture) remove(id string) {
	f.t.Helper()
	if w := f.do(f.appender, http.MethodDelete, "/governance/"+id, ""); w.Code != http.StatusNoContent {
		f.t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
}

type configEvent struct {
	ID      string
	Action  string
	Reasons []string
}

// configEvents answers the config.changed events of the row, in order.
func (f *guardrailFixture) configEvents(id string) []configEvent {
	f.t.Helper()
	rows, err := f.pool.Query(context.Background(), `
SELECT event_id::text, event -> 'data' ->> 'action', event -> 'data' -> 'reasons', event::text
  FROM elitea_runtime.security_audit_outbox
 WHERE event_type = $1 AND event -> 'data' ->> 'resource_id' = $2
 ORDER BY seq`, string(securityaudit.TypeConfigChanged), id)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var out []configEvent
	for rows.Next() {
		var (
			e       configEvent
			reasons []byte
			raw     string
		)
		if err := rows.Scan(&e.ID, &e.Action, &reasons, &raw); err != nil {
			f.t.Fatal(err)
		}
		if strings.Contains(raw, "sk-") {
			f.t.Fatalf("a config.changed event carries the pattern: %s", raw)
		}
		_ = json.Unmarshal(reasons, &e.Reasons)
		out = append(out, e)
	}
	return out
}

// changes answers the change label of every platform.control_disabled that
// names the row, in ledger order.
func (f *guardrailFixture) changes(id string) []string {
	f.t.Helper()
	var out []string
	for _, s := range signaltest.SignalsOf(f.t, f.pool, securitysignal.TypeControlDisabled) {
		if resource, _ := s.Label(securitysignal.LabelResource); resource != "guardrail:"+id {
			continue
		}
		for _, label := range s.Labels {
			if strings.Contains(label, "sk-") {
				f.t.Fatalf("a signal carries the pattern: %v", s.Labels)
			}
		}
		change, _ := s.Label(securitysignal.LabelChange)
		if s.Severity != securitysignal.SeverityHigh || s.Actor.Type != "user" {
			f.t.Fatalf("signal %+v, want a high signal of the user", s)
		}
		out = append(out, change)
	}
	return out
}

func (f *guardrailFixture) expect(id string, events int, changes ...string) {
	f.t.Helper()
	if got := f.configEvents(id); len(got) != events {
		f.t.Fatalf("%d config.changed events, want %d: %+v", len(got), events, got)
	}
	if got := f.changes(id); !slices.Equal(got, changes) {
		f.t.Fatalf("control_disabled changes %v, want %v", got, changes)
	}
}

func TestDisablingAGuardrailRowRaisesControlDisabled(t *testing.T) {
	f := newGuardrailFixture(t)
	id := f.create(guardrailBody("g-disable", true, "", "block"))
	f.expect(id, 1) // a create raises nothing
	f.update(id, guardrailBody("g-disable", false, "", "block"))
	f.expect(id, 2, securitysignal.ChangeGuardrailRowDisabled)
	last := f.configEvents(id)[1]
	if last.Action != gateway.ActionGuardrailUpdated || !slices.Contains(last.Reasons, "field:enabled") ||
		!slices.Contains(last.Reasons, securityaudit.ReasonControlDisabled+securitysignal.ChangeGuardrailRowDisabled) {
		t.Fatalf("event %+v", last)
	}
}

func TestOpeningTheFailModeRaisesFailModeOpen(t *testing.T) {
	f := newGuardrailFixture(t)
	named := f.create(guardrailBody("g-named", true, "closed", "block"))
	f.update(named, guardrailBody("g-named", true, "open", "block"))
	f.expect(named, 2, securitysignal.ChangeFailModeOpen)

	// fail_mode absent: a detector action from block to flag opens it.
	absent := f.create(guardrailBody("g-absent", true, "", "block"))
	f.update(absent, guardrailBody("g-absent", true, "", "flag"))
	f.expect(absent, 2, securitysignal.ChangeFailModeOpen)

	// A disabled row opened now would fail open when enabled again.
	disabled := f.create(guardrailBody("g-disabled", false, "closed", "flag"))
	f.update(disabled, guardrailBody("g-disabled", false, "open", "flag"))
	f.expect(disabled, 2, securitysignal.ChangeFailModeOpen)

	// One update that disables and opens raises both.
	both := f.create(guardrailBody("g-both", true, "", "mask"))
	f.update(both, guardrailBody("g-both", false, "open", "mask"))
	f.expect(both, 2, securitysignal.ChangeGuardrailRowDisabled, securitysignal.ChangeFailModeOpen)
}

func TestARepeatedGuardrailRowRaisesNothing(t *testing.T) {
	f := newGuardrailFixture(t)
	body := guardrailBody("g-repeat", true, "", "block")
	id := f.create(body)
	f.update(id, body)
	f.expect(id, 1)
	// Closing it again is no weakening, and is audited.
	f.update(id, guardrailBody("g-repeat", true, "closed", "block"))
	f.expect(id, 2)
}

func TestDeletingAGuardrailRow(t *testing.T) {
	f := newGuardrailFixture(t)
	enabled := f.create(guardrailBody("g-del-on", true, "", "block"))
	f.remove(enabled)
	f.expect(enabled, 2, securitysignal.ChangeGuardrailRowDisabled)
	if got := f.configEvents(enabled)[1]; got.Action != gateway.ActionGuardrailDeleted {
		t.Fatalf("event %+v", got)
	}
	disabled := f.create(guardrailBody("g-del-off", false, "", "block"))
	f.remove(disabled)
	f.expect(disabled, 2)
}

func TestChangingAGuardrailIntoAnotherKindDisablesIt(t *testing.T) {
	f := newGuardrailFixture(t)
	id := f.create(guardrailBody("g-kind", true, "", "block"))
	f.update(id, `{"type":"rate_limit","section":"limits","name":"g-kind","data":{},"enabled":true}`)
	f.expect(id, 2, securitysignal.ChangeGuardrailRowDisabled)
	if got := f.configEvents(id)[1]; !slices.Contains(got.Reasons, "from_type:guardrail") {
		t.Fatalf("event %+v", got)
	}
	// A row of another kind is not a guardrail event.
	other := f.create(`{"type":"rate_limit","section":"limits","name":"r2","data":{},"enabled":true}`)
	f.update(other, `{"type":"rate_limit","section":"limits","name":"r2","data":{},"enabled":false}`)
	f.expect(other, 0)
}

func TestAFailedGuardrailWriteLeavesNeitherEvent(t *testing.T) {
	f := newGuardrailFixture(t)
	f.create(guardrailBody("g-taken", true, "", "block"))
	id := f.create(guardrailBody("g-fail", true, "", "block"))

	// The write fails (the name is taken): nothing is written.
	if w := f.do(f.appender, http.MethodPut, "/governance/"+id, guardrailBody("g-taken", false, "", "block")); w.Code != http.StatusConflict {
		t.Fatalf("update onto a taken name: %d %s", w.Code, w.Body)
	}
	f.expect(id, 1)

	// The audit append fails: the change rolls back with it.
	failing := securityaudit.FailingAppender{Err: errors.New("outbox unavailable")}
	if w := f.do(failing, http.MethodPut, "/governance/"+id, guardrailBody("g-fail", false, "", "block")); w.Code != http.StatusInternalServerError {
		t.Fatalf("update with a failing audit: %d %s", w.Code, w.Body)
	}
	if w := f.do(failing, http.MethodDelete, "/governance/"+id, ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("delete with a failing audit: %d %s", w.Code, w.Body)
	}
	var enabled bool
	if err := f.pool.QueryRow(context.Background(), `SELECT enabled FROM gateway.governance_config WHERE id::text = $1`, id).Scan(&enabled); err != nil || !enabled {
		t.Fatalf("the row after a failed audit: enabled=%v err=%v, want unchanged", enabled, err)
	}
	f.expect(id, 1)
}
