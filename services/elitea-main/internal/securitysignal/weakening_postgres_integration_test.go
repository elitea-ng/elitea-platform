package securitysignal_test

// Detection-weakening changes whose surface exists (ADR-0058 decision 8,
// E0.15a, issue 2561) against a real migrated PostgreSQL, through the real
// writers: each change gives one config.changed security audit event and
// exactly one platform.control_disabled with the change kind as the label
// change, in the write's transaction; the change in the other direction
// gives the event and no signal. The applied settings are checked at ingest
// too: a switched-off category drops its signals but never a floor type,
// and the section window coalesces. Runs when ELITEA_TEST_DATABASE_URL is
// set.

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// saveSection writes keys of the security_signals section and its
// config.changed event in one transaction, as the admin Configuration save
// does (read the prior values, store, record).
func saveSection(t *testing.T, pool *pgxpool.Pool, values map[string]any) {
	t.Helper()
	ctx := t.Context()
	// The JSON round trip of the HTTP body: numbers are float64.
	raw, _ := json.Marshal(values)
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if reason := signalconfig.ValidateSecuritySignalsValues(securitysignal.Builtin(), saved); reason != "" {
		t.Fatalf("the save is refused: %s", reason)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		prior, err := platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
			return tx.Query(ctx, sql, args...)
		}, signalconfig.SectionSecuritySignals)
		if err != nil {
			return err
		}
		for key, value := range saved {
			encoded, _ := json.Marshal(value)
			if _, err := tx.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
VALUES ($1, $2, $3::jsonb, (now() AT TIME ZONE 'UTC'), 'operator')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value`,
				signalconfig.SectionSecuritySignals, key, string(encoded)); err != nil {
				return err
			}
		}
		return signalconfig.RecordSecuritySignalsConfigChangeTx(ctx, tx, prior, saved, "00000000-0000-0000-0000-000000000007")
	}); err != nil {
		t.Fatalf("save %v: %v", values, err)
	}
}

// configChanged counts the config.changed events whose action starts with prefix.
func configChanged(t *testing.T, pool *pgxpool.Pool, prefix string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `
SELECT count(*) FROM elitea_runtime.security_audit_outbox
WHERE event_type = 'ai.elitea.security.v1.config.changed' AND event->'data'->>'action' LIKE $1 || '%'`, prefix).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// expectStep checks one write: events config.changed events more under the
// action prefix, and the control_disabled changes stored after it.
func expectStep(t *testing.T, pool *pgxpool.Pool, step, prefix string, eventsBefore int, want []string) int {
	t.Helper()
	events := configChanged(t, pool, prefix)
	if events != eventsBefore+1 {
		t.Fatalf("%s: %d config.changed events, want %d", step, events, eventsBefore+1)
	}
	if got := securitysignal.ControlDisabledChangesForTest(t, pool); !slices.Equal(got, want) {
		t.Fatalf("%s: control_disabled changes %q, want %q", step, got, want)
	}
	return events
}

// withoutCategory is every registry category but c.
func withoutCategory(c string) []string {
	return slices.DeleteFunc(securitysignal.Categories(securitysignal.Builtin()), func(x string) bool { return x == c })
}

func TestSectionSaveRaisesOneSignalPerWeakeningKind(t *testing.T) {
	const sectionAction = "config.security_signals.changed"
	for _, c := range []struct {
		kind               string
		weaken, strengthen map[string]any
	}{
		{securitysignal.ChangeCategoryDisabled,
			map[string]any{signalconfig.KeySecuritySignalsEnabledCategories: withoutCategory("content")},
			map[string]any{signalconfig.KeySecuritySignalsEnabledCategories: securitysignal.Categories(securitysignal.Builtin())}},
		// content.secret is high by default and not a floor type.
		{securitysignal.ChangeSeverityLowered,
			map[string]any{signalconfig.KeySecuritySignalsSeverityOverrides: []string{"content.secret=medium"}},
			map[string]any{signalconfig.KeySecuritySignalsSeverityOverrides: []string{"content.secret=critical"}}},
		{securitysignal.ChangeCoalescingWidened,
			map[string]any{signalconfig.KeySecuritySignalsCoalescingWindow: 600},
			map[string]any{signalconfig.KeySecuritySignalsCoalescingWindow: 30}},
	} {
		t.Run(c.kind, func(t *testing.T) {
			pool := securitysignal.LedgerPoolForTest(t)
			securitysignal.InstallAuditSignalsForTest(t, nil)
			saveSection(t, pool, c.weaken)
			n := expectStep(t, pool, "weaken", sectionAction, 0, []string{c.kind})
			saveSection(t, pool, c.strengthen)
			expectStep(t, pool, "strengthen", sectionAction, n, []string{c.kind})
		})
	}
}

// A project override lowered, or removed, lowers that project's effective
// severity: severity_lowered with the project override's config.changed
// event. Raising it, or removing one at the platform value, raises nothing.
func TestProjectOverrideLoweredOrRemovedRaisesSeverityLowered(t *testing.T) {
	const projectAction = "config.security_signals.project_override."
	pool := securitysignal.LedgerPoolForTest(t)
	securitysignal.InstallAuditSignalsForTest(t, nil)
	ctx := t.Context()
	set := func(sev securitysignal.Severity) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return signalconfig.SetSecuritySignalProjectOverrideTx(ctx, tx, nil, objectids.V4FromTestNumber[objectids.ProjectID](uint64(41)),
				signalconfig.SeverityOverride{Type: "access.authz_denied", Severity: sev}, objectids.UserIDFromTestNumber(7))
		}); err != nil {
			t.Fatalf("set %s: %v", sev, err)
		}
	}
	remove := func() {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := signalconfig.DeleteSecuritySignalProjectOverrideTx(ctx, tx, objectids.V4FromTestNumber[objectids.ProjectID](uint64(41)), "access.authz_denied", "", objectids.UserIDFromTestNumber(7))
			return err
		}); err != nil {
			t.Fatalf("delete: %v", err)
		}
	}
	lowered := securitysignal.ChangeSeverityLowered
	set(securitysignal.SeverityCritical) // low -> critical: raised
	n := expectStep(t, pool, "raise", projectAction, 0, nil)
	set(securitysignal.SeverityHigh) // critical -> high
	n = expectStep(t, pool, "lower", projectAction, n, []string{lowered})
	remove() // high -> the registry's low
	n = expectStep(t, pool, "remove", projectAction, n, []string{lowered, lowered})
	set(securitysignal.SeverityLow) // at the registry value: nothing lowered
	n = expectStep(t, pool, "set at the default", projectAction, n, []string{lowered, lowered})
	remove()
	expectStep(t, pool, "remove at the default", projectAction, n, []string{lowered, lowered})
}

func days(n int) *int { return &n }

// A platform retention write that shortens security_signal or
// gateway_request_log raises retention_shortened; a longer maximum or
// keep-forever raises nothing; another class writes no security event.
func TestRetentionShortenedRaisesOneSignal(t *testing.T) {
	const retentionAction = "config.retention.platform.changed"
	pool := securitysignal.LedgerPoolForTest(t)
	securitysignal.InstallAuditSignalsForTest(t, nil)
	repo := repos.NewRetentionPolicyRepo(pool)
	write := func(class retention.DataClass, maxDays *int) {
		t.Helper()
		if _, err := repo.SetPlatformPolicy(t.Context(), retention.Policy{Class: class, MinAgeDays: 1, MaxAgeDays: maxDays}, objectids.UserIDFromTestNumber(7), nil); err != nil {
			t.Fatalf("write %s: %v", class, err)
		}
	}
	shortened := securitysignal.ChangeRetentionShortened
	write(retention.ClassSecuritySignal, days(500))
	n := configChanged(t, pool, retentionAction)
	write(retention.ClassSecuritySignal, days(200))
	n = expectStep(t, pool, "security_signal shortened", retentionAction, n, []string{shortened})
	write(retention.ClassSecuritySignal, days(300))
	n = expectStep(t, pool, "security_signal lengthened", retentionAction, n, []string{shortened})
	write(retention.ClassSecuritySignal, nil)
	expectStep(t, pool, "security_signal kept forever", retentionAction, n, []string{shortened})
	// The first write may itself shorten the class's seeded maximum: the
	// step below counts from the changes stored after it.
	write(retention.ClassGatewayRequestLog, days(30))
	n = configChanged(t, pool, retentionAction)
	before := securitysignal.ControlDisabledChangesForTest(t, pool)
	write(retention.ClassGatewayRequestLog, days(10))
	n = expectStep(t, pool, "gateway_request_log shortened", retentionAction, n, append(before, shortened))
	write(retention.ClassGatewayRequestLog, days(20))
	n = expectStep(t, pool, "gateway_request_log lengthened", retentionAction, n, append(before, shortened))
	write(retention.ClassConversation, days(30))
	if got := configChanged(t, pool, retentionAction); got != n {
		t.Fatalf("a conversation write appended %d security events", got-n)
	}
}

// sectionOverrides is a SeverityOverrides with the section's recording
// settings and no override.
type sectionOverrides struct {
	rec securitysignal.RecordingSettings
}

func (sectionOverrides) SeverityOverride(context.Context, pgx.Tx, objectids.ProjectID, string, securitysignal.Disposition, string) (securitysignal.Severity, bool, error) {
	return "", false, nil
}

func (s sectionOverrides) RecordingSettings() (securitysignal.RecordingSettings, bool) {
	return s.rec, true
}

// A switched-off category drops its signals, counted as refused; a floor
// type of that category is recorded; and the section window coalesces a
// type without a window of its own. The category check is tried for the
// access category, whose break-glass types are floor types.
func TestAppliedSectionDropsCategoryButNeverAFloorType(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{
		Keys: securitysignal.KeysForTest(), Now: func() time.Time { return at },
		Overrides: sectionOverrides{rec: securitysignal.RecordingSettings{DisabledCategories: []string{"access"}, Window: 10 * time.Minute}},
	})
	_, err := ingest(t, pool, ing, authzDenied(41))
	var re *securitysignal.RejectError
	if !errors.As(err, &re) || re.Reason != securitysignal.ReasonCategoryDisabled {
		t.Fatalf("an access signal with access switched off: %v, want refused %s", err, securitysignal.ReasonCategoryDisabled)
	}
	floor := securitysignal.Input{
		EventID: uuid.NewString(), Time: at, Actor: securitysignal.InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(11), Role: "subject"},
		Type: securitysignal.TypeBreakGlassActivated, Disposition: securitysignal.DispositionObserved,
		AttributeValue: securitysignal.RatingDefault,
	}
	if !securitysignal.IsFloor(floor.Type) {
		t.Fatalf("%s is not a floor type", floor.Type)
	}
	if _, err := ingest(t, pool, ing, floor); err != nil {
		t.Fatalf("a floor type with its category off: %v", err)
	}
	if got := securitysignal.SignalTypesForTest(t, pool); !slices.Equal(got, []string{floor.Type}) {
		t.Fatalf("ledger types %q, want only the floor type", got)
	}
}

// The section window applies to a type without a window of its own: two
// signals of one dedup key 5 minutes apart are one row under a 10-minute
// window and two under the registry's 60 seconds.
func TestAppliedSectionWindowCoalesces(t *testing.T) {
	for _, c := range []struct {
		window time.Duration
		rows   int
	}{{0, 2}, {10 * time.Minute, 1}} {
		pool := securitysignal.LedgerPoolForTest(t)
		at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
		ing := securitysignal.NewIngester(securitysignal.IngesterConfig{
			Keys: securitysignal.KeysForTest(), Now: func() time.Time { return at },
			Overrides: sectionOverrides{rec: securitysignal.RecordingSettings{Window: c.window}},
		})
		for i := range 2 {
			in := authzDenied(41)
			in.Time = at
			if _, err := ingest(t, pool, ing, in); err != nil {
				t.Fatalf("window %s, signal %d: %v", c.window, i, err)
			}
			at = at.Add(5 * time.Minute)
		}
		if got := len(securitysignal.SignalTypesForTest(t, pool)); got != c.rows {
			t.Fatalf("window %s: %d rows, want %d", c.window, got, c.rows)
		}
	}
}

// A project override can never set a floor type below its registry
// severity: the project path refuses anything below the platform's value,
// which for a floor type is never below the registry's (E0.15a).
func TestProjectOverrideCannotLowerAFloorType(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	reg := securitysignal.Builtin()
	for _, name := range securitysignal.FloorTypes(reg) {
		entry := name + "=info"
		err := setProjectOverride(t, pool, 51, entry)
		if !errors.Is(err, signalconfig.ErrSecuritySignalProjectOverride) {
			t.Errorf("%s: err = %v, want a refusal", entry, err)
		}
	}
}

// Project export sinks (ADR-0058 E4.13a, issue 2400): turning the platform
// setting project_sinks_enabled off stops delivery to every project sink,
// so it is never silent. Each save writes one config.changed event; the
// save that turns the setting off is marked control_disabled
// (project_sinks_disabled) and raises platform.control_disabled. Turning it
// on, or raising a ceiling, is marked sink_widened and raises
// platform.sink_changed; lowering a ceiling is a config.changed event only.
// (Repeated sink_changed signals of one actor fold in the coalescing
// window, so the marks of each event are what this test reads.)
func TestProjectSinksSettingOffRaisesControlDisabled(t *testing.T) {
	const sectionAction = "config.security_signals.changed"
	pool := securitysignal.LedgerPoolForTest(t)
	securitysignal.InstallAuditSignalsForTest(t, nil)
	n := 0
	step := func(name string, values map[string]any, wantMarks []string, wantDisabled []string) {
		t.Helper()
		saveSection(t, pool, values)
		n = expectStep(t, pool, name, sectionAction, n, wantDisabled)
		if got := lastSectionMarks(t, pool, sectionAction); !slices.Equal(got, wantMarks) {
			t.Fatalf("%s: the config.changed event is marked %q, want %q", name, got, wantMarks)
		}
	}
	step("on", map[string]any{signalconfig.KeySecuritySignalsProjectSinksEnabled: true},
		[]string{"sink_widened:" + securitysignal.SinkChangeProjectSinksEnabled}, nil)
	if got := securitysignal.SinkChangedChangesForTest(t, pool); !slices.Equal(got, []string{securitysignal.SinkChangeProjectSinksEnabled}) {
		t.Fatalf("on: sink_changed changes %q", got)
	}
	step("off", map[string]any{signalconfig.KeySecuritySignalsProjectSinksEnabled: false},
		[]string{"control_disabled:" + securitysignal.ChangeProjectSinksDisabled},
		[]string{securitysignal.ChangeProjectSinksDisabled})
	// The same value again narrows nothing: no second signal.
	step("off again", map[string]any{signalconfig.KeySecuritySignalsProjectSinksEnabled: false},
		nil, []string{securitysignal.ChangeProjectSinksDisabled})
	step("ceilings raised", map[string]any{
		signalconfig.KeySecuritySignalsProjectSinkIdentityCeiling: "identified",
		signalconfig.KeySecuritySignalsProjectSinkContentCeiling:  "reference",
	}, []string{"sink_widened:" + securitysignal.SinkChangeProjectIdentityCeilingRaised,
		"sink_widened:" + securitysignal.SinkChangeProjectContentCeilingRaised},
		[]string{securitysignal.ChangeProjectSinksDisabled})
	step("ceilings lowered", map[string]any{
		signalconfig.KeySecuritySignalsProjectSinkIdentityCeiling: "pseudonymous",
		signalconfig.KeySecuritySignalsProjectSinkContentCeiling:  "metadata",
	}, nil, []string{securitysignal.ChangeProjectSinksDisabled})
}

// lastSectionMarks answers the sink_widened and control_disabled reasons of
// the newest config.changed event under the action prefix.
func lastSectionMarks(t *testing.T, pool *pgxpool.Pool, prefix string) []string {
	t.Helper()
	var reasons []string
	if err := pool.QueryRow(t.Context(), `
SELECT coalesce(array(SELECT jsonb_array_elements_text(event->'data'->'reasons')), '{}')
  FROM elitea_runtime.security_audit_outbox
 WHERE event_type = 'ai.elitea.security.v1.config.changed' AND event->'data'->>'action' LIKE $1 || '%'
 ORDER BY seq DESC LIMIT 1`, prefix).Scan(&reasons); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range reasons {
		if strings.HasPrefix(r, "sink_widened:") || strings.HasPrefix(r, "control_disabled:") {
			out = append(out, r)
		}
	}
	return out
}
