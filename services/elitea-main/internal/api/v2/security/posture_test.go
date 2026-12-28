package security_test

// The posture route (ADR-0058 E5.18, issue 2678): each entry appears exactly
// when its condition holds (one row per entry), a source that cannot be read
// gives no entry and a 200, and the recipient entry follows the holders of
// security.signals.view. The rows that read the database run against every
// shared migration and are skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2security "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/posture"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

type fixedRulePosture []rules.PostureEntry

func (f fixedRulePosture) Posture() []rules.PostureEntry { return f }

type fixedKeyPosture []keys.Entry

func (f fixedKeyPosture) KeyPosture() []keys.Entry { return f }

// servePosture serves the route over sources and decodes the answer.
func servePosture(t *testing.T, src func() posture.Sources) (int, v2security.PostureList) {
	t.Helper()
	h := v2security.NewPostureHandler(&posture.Reader{Sources: src})
	rec := httptest.NewRecorder()
	h.AdminPosture(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v2/console/security_signals/posture", nil))
	var out v2security.PostureList
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, out
}

func ids(l v2security.PostureList) []string {
	out := make([]string, 0, len(l.Entries))
	for _, e := range l.Entries {
		out = append(out, e.ID)
	}
	return out
}

func entryOf(l v2security.PostureList, id string) (v2security.PostureEntryView, bool) {
	for _, e := range l.Entries {
		if e.ID == id {
			return e, true
		}
	}
	return v2security.PostureEntryView{}, false
}

// The entries that need no database: one row each, with the entry present
// when the condition holds and absent otherwise.
func TestPostureEntriesWithoutADatabase(t *testing.T) {
	for _, tc := range []struct {
		name     string
		on, off  posture.Sources
		id       string
		severity string
		label    string
	}{
		{"store switched off", posture.Sources{StoreDisabled: true}, posture.Sources{},
			posture.ReasonStoreDisabled, "fail", ""},
		{"trusted proxy CIDRs missing",
			posture.Sources{Rules: fixedRulePosture{{Reason: rules.PostureClientKeyedRulesOff, Rules: []string{"authn_burst"}, Message: "off"}}},
			posture.Sources{Rules: fixedRulePosture{}},
			rules.PostureClientKeyedRulesOff, "warn", "rule:authn_burst"},
		{"a key is missing",
			posture.Sources{Keys: fixedKeyPosture{{Kind: keys.KindSigning, State: keys.StateMissing}}},
			posture.Sources{Keys: fixedKeyPosture{{Kind: keys.KindSigning, State: keys.StatePresent}}},
			posture.ReasonKeyMissing + ":signing", "fail", "key:signing"},
		{"uninspected modalities", posture.Sources{Modalities: posture.UninspectedModalities}, posture.Sources{},
			posture.ReasonUninspectedModalities, "info", "modality:audio"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, got := servePosture(t, func() posture.Sources { return tc.on })
			if code != http.StatusOK {
				t.Fatalf("status %d", code)
			}
			e, ok := entryOf(got, tc.id)
			if !ok || e.Severity != tc.severity || e.MessageKey != posture.MessageKeyPrefix+e.Reason || e.Message == "" {
				t.Fatalf("entries %+v, want %s at %s", got.Entries, tc.id, tc.severity)
			}
			if tc.label != "" && !slices.Contains(e.Labels, tc.label) {
				t.Fatalf("labels %v, want %s", e.Labels, tc.label)
			}
			if _, off := servePosture(t, func() posture.Sources { return tc.off }); len(off.Entries) != 0 {
				t.Fatalf("without the condition: %v", ids(off))
			}
		})
	}
}

// A nil reader answers 503; an empty posture answers 200 with an empty
// list, never null.
func TestPostureRouteWithoutAReader(t *testing.T) {
	rec := httptest.NewRecorder()
	v2security.NewPostureHandler(nil).AdminPosture(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	v2security.NewPostureHandler(&posture.Reader{Sources: func() posture.Sources { return posture.Sources{} }}).
		AdminPosture(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"entries\":[]}\n" {
		t.Fatalf("empty posture: %d %q", rec.Code, rec.Body.String())
	}
}

// failingDB fails every read.
type failingDB struct{}

func (failingDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("connection refused")
}
func (failingDB) QueryRow(context.Context, string, ...any) pgx.Row { return failingRow{} }

type failingRow struct{}

func (failingRow) Scan(...any) error { return errors.New("connection refused") }

// Every database source fails: none gives an entry, the others still do,
// and the route answers 200.
func TestAPostureSourceThatFailsGivesNoEntryAndA200(t *testing.T) {
	export := auditexport.PostureConfig{SignalsGate: true}
	code, got := servePosture(t, func() posture.Sources {
		return posture.Sources{DB: failingDB{}, Export: &export, Recipients: true, StoreDisabled: true,
			Keys: fixedKeyPosture{{Kind: keys.KindSigning, State: keys.StateMissing}}}
	})
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if want := []string{posture.ReasonStoreDisabled, posture.ReasonKeyMissing + ":signing"}; !slices.Equal(ids(got), want) {
		t.Fatalf("entries %v, want only the sources that need no database %v", ids(got), want)
	}
}

// The entries that read the database, one row each.
func TestPostureEntriesFromTheDatabase(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	reset := func(t *testing.T) {
		exec(t, `DELETE FROM gateway.governance_config WHERE type = 'guardrail'`)
		exec(t, `INSERT INTO gateway.governance_config (type, section, name, data, enabled)
		VALUES ('guardrail', 'governance', 'posture-test-classifier',
		'{"guardrail": {"stage": "input", "detectors": [{"type": "llama_guard", "action": "flag", "slot": "prompt_injection"}]}}'::jsonb, true)`)
		exec(t, `DELETE FROM elitea_runtime.audit_export_cursors`)
		exec(t, `DELETE FROM elitea_runtime.audit_export_dead_letters`)
		exec(t, `DELETE FROM elitea_runtime.audit_export_sinks WHERE type <> 'internal'`)
		exec(t, `INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, enabled, signals_enabled)
		VALUES ('siem', 'webhook', 'operator', true, true)`)
		exec(t, `DELETE FROM elitea_runtime.retention_policy WHERE scope = 'platform' AND data_class = 'gateway_request_log'`)
	}
	export := auditexport.PostureConfig{SignalsGate: true, AdministratorSinks: true}
	// The checkpoint signing key is present unless a case removes it.
	signing := keys.StatePresent
	read := func(t *testing.T, export auditexport.PostureConfig) v2security.PostureList {
		t.Helper()
		code, got := servePosture(t, func() posture.Sources {
			return posture.Sources{DB: pool, Export: &export, Keys: fixedKeyPosture{{Kind: keys.KindSigning, State: signing}}}
		})
		if code != http.StatusOK {
			t.Fatalf("status %d", code)
		}
		return got
	}
	reset(t)
	if got := read(t, export); len(got.Entries) != 0 {
		t.Fatalf("a healthy deployment has entries: %v", ids(got))
	}
	for _, tc := range []struct {
		name   string
		set    func(t *testing.T)
		export *auditexport.PostureConfig
		id     string
		label  string
		// also are the entries the condition brings with it.
		also []string
	}{
		{"inspection off", func(t *testing.T) { exec(t, `DELETE FROM gateway.governance_config WHERE type = 'guardrail'`) }, nil,
			"inspection_disabled", "", []string{"no_prompt_attack_detector_medium"}},
		{"no prompt-attack detector of medium confidence", func(t *testing.T) {
			exec(t, `UPDATE gateway.governance_config SET data = '{"guardrail": {"stage": "input", "detectors": [{"type": "secrets", "action": "flag"}]}}'::jsonb
			WHERE name = 'posture-test-classifier'`)
		}, nil, "no_prompt_attack_detector_medium", "", nil},
		{"reconcile window longer than the retention", func(t *testing.T) {
			exec(t, `INSERT INTO elitea_runtime.retention_policy (scope, data_class, max_age_days) VALUES ('platform', 'gateway_request_log', 3)`)
		}, nil, "reconcile_window_exceeds_retention", "", nil},
		{"a sink with signals off", func(t *testing.T) {
			exec(t, `UPDATE elitea_runtime.audit_export_sinks SET signals_enabled = false WHERE name = 'siem'`)
		}, nil, "sink_signals_off:siem", "switch:sink_setting", nil},
		{"the export gate off", func(*testing.T) {}, &auditexport.PostureConfig{AdministratorSinks: true},
			"sink_signals_off:siem", "switch:export_gate_off", nil},
		{"a paused sink", func(t *testing.T) {
			exec(t, `UPDATE elitea_runtime.audit_export_sinks SET health = 'paused', paused_reason = 'credential_refused',
			paused_since = now(), last_error_class = 'credential_refused', last_error_at = now() WHERE name = 'siem'`)
		}, nil, "sink_paused:siem", "reason:credential_refused", []string{"no_checkpoint_receiver"}},
		{"a failing sink", func(t *testing.T) {
			exec(t, `UPDATE elitea_runtime.audit_export_sinks SET last_error_class = 'transient', last_error_at = now(),
			last_success_at = now() - interval '1 hour' WHERE name = 'siem'`)
		}, nil, "sink_failing:siem", "error_class:transient", []string{"no_checkpoint_receiver"}},
		// One failed delivery a minute after a success is a failing sink,
		// not a lost checkpoint receiver.
		{"a sink that just failed", func(t *testing.T) {
			exec(t, `UPDATE elitea_runtime.audit_export_sinks SET last_error_class = 'transient', last_error_at = now(),
			last_success_at = now() - interval '1 minute' WHERE name = 'siem'`)
		}, nil, "sink_failing:siem", "error_class:transient", nil},
		{"no external checkpoint receiver", func(t *testing.T) {
			exec(t, `UPDATE elitea_runtime.audit_export_sinks SET enabled = false WHERE name = 'siem'`)
		}, nil, "no_checkpoint_receiver", "cause:no_sink", nil},
		{"no checkpoint receiver when the export is off", func(*testing.T) {}, &auditexport.PostureConfig{Off: true},
			"no_checkpoint_receiver", "cause:no_sink", nil},
		// ADR-0058 E4.15b: a sink that is paused is no checkpoint receiver.
		{"no checkpoint receiver while the only sink is paused", func(t *testing.T) {
			exec(t, `UPDATE elitea_runtime.audit_export_sinks SET health = 'paused', paused_reason = 'credential_refused',
			paused_since = now() WHERE name = 'siem'`)
		}, nil, "no_checkpoint_receiver", "cause:sinks_unhealthy", []string{"sink_paused:siem"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reset(t)
			cfg := export
			if tc.export != nil {
				cfg = *tc.export
			}
			if got := read(t, cfg); slices.Contains(ids(got), tc.id) && tc.export == nil {
				t.Fatalf("%s present before its condition: %v", tc.id, ids(got))
			}
			tc.set(t)
			got := read(t, cfg)
			e, ok := entryOf(got, tc.id)
			if !ok {
				t.Fatalf("entries %v, want %s", ids(got), tc.id)
			}
			if tc.label != "" && !slices.Contains(e.Labels, tc.label) {
				t.Fatalf("labels %v, want %s", e.Labels, tc.label)
			}
			if want := append([]string{tc.id}, tc.also...); len(got.Entries) != len(want) {
				t.Fatalf("entries %v, want %v alone", ids(got), want)
			}
		})
	}
	// ADR-0058 E4.15b: without the signing key no checkpoint is signed, so
	// a healthy sink receives none.
	reset(t)
	signing = keys.StateMissing
	if e, ok := entryOf(read(t, export), "no_checkpoint_receiver"); !ok || !slices.Contains(e.Labels, "cause:signing_key_missing") {
		t.Fatalf("a missing signing key: %+v %v", e, ok)
	}
	signing = keys.StatePresent
	// A recovered sink is not failing: the last success is newer.
	reset(t)
	exec(t, `UPDATE elitea_runtime.audit_export_sinks SET last_error_class = 'transient', last_error_at = now() - interval '1 hour',
	last_success_at = now() WHERE name = 'siem'`)
	if got := read(t, export); len(got.Entries) != 0 {
		t.Fatalf("a recovered sink: %v", ids(got))
	}
	// An administrator sink is served only while the switch is on.
	reset(t)
	exec(t, `UPDATE elitea_runtime.audit_export_sinks SET origin = 'administrator' WHERE name = 'siem'`)
	if got := read(t, auditexport.PostureConfig{SignalsGate: true}); !slices.Equal(ids(got), []string{"no_checkpoint_receiver"}) {
		t.Fatalf("an administrator sink with the switch off: %v", ids(got))
	}
}

// "No dedicated security recipient" while only super_admin and admin hold
// security.signals.view; gone once a Security auditor is assigned, and back
// when that person is suspended.
func TestNoDedicatedSecurityRecipientFollowsTheSecurityAuditor(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	recipient := func() bool {
		t.Helper()
		_, got := servePosture(t, func() posture.Sources { return posture.Sources{DB: pool, Recipients: true} })
		_, ok := entryOf(got, posture.ReasonNoDedicatedSecurityRecipient)
		return ok
	}
	admin := createPostureUser(t, pool, "posture-admin@autotest.local")
	assignPostureRole(t, pool, admin, "admin")
	if !recipient() {
		t.Fatal("only admin holds security.signals.view, and the entry is absent")
	}
	auditor := createPostureUser(t, pool, "posture-auditor@autotest.local")
	assignPostureRole(t, pool, auditor, "security_auditor")
	if recipient() {
		t.Fatal("a Security auditor is assigned, and the entry is still present")
	}
	if _, err := pool.Exec(ctx, `UPDATE public.auth_core__user SET suspended = true WHERE id = $1`, auditor); err != nil {
		t.Fatal(err)
	}
	if !recipient() {
		t.Fatal("the only Security auditor is suspended, and the entry is absent")
	}
}

func createPostureUser(t *testing.T, pool *pgxpool.Pool, email string) objectids.UserID {
	t.Helper()
	var id objectids.UserID
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, $1) RETURNING id`, email).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func assignPostureRole(t *testing.T, pool *pgxpool.Pool, user objectids.UserID, role string) {
	t.Helper()
	tag, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = $2 AND mode = 'administration'
ON CONFLICT (user_id, role_id) DO NOTHING`, user, role)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("assign %s to %s: %v", role, user, err)
	}
}
