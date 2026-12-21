package agenticadmin_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// A limit above its ceiling is refused, never clamped; at the ceiling and
// below it is accepted.
func TestAValueAboveItsCeilingIsRefused(t *testing.T) {
	for _, c := range []struct {
		key        string
		ceiling    int
		floor      int
		acceptable []float64
	}{
		{agenticadmin.KeyPlansPerHour, 120, 1, []float64{1, 30, 120}},
		{agenticadmin.KeyAppliesPerHour, 40, 1, []float64{1, 10, 40}},
		{agenticadmin.KeyReadsPerHour, 2400, 1, []float64{1, 600, 2400}},
		{agenticadmin.KeyPendingPerPerson, 20, 1, []float64{1, 20}},
		{agenticadmin.KeyPendingPerDeployment, 500, 1, []float64{1, 500}},
	} {
		for _, ok := range c.acceptable {
			if got := agenticadmin.ValidateValues(map[string]any{c.key: ok}); got != "" {
				t.Errorf("%s=%v refused: %s", c.key, ok, got)
			}
		}
		for _, bad := range []any{float64(c.ceiling + 1), float64(c.floor - 1), 1.5, "10", true, nil} {
			if got := agenticadmin.ValidateValues(map[string]any{c.key: bad}); got == "" || !strings.Contains(got, c.key) {
				t.Errorf("%s=%v accepted (%q)", c.key, bad, got)
			}
		}
	}
	if got := agenticadmin.ValidateValues(map[string]any{agenticadmin.KeyAssistantModel: strings.Repeat("m", 201)}); got == "" {
		t.Error("an overlong model name is accepted")
	}
	if got := agenticadmin.ValidateValues(map[string]any{agenticadmin.KeyAssistantModel: "a\nb"}); got == "" {
		t.Error("a model name with a control character is accepted")
	}
	if got := agenticadmin.ValidateValues(map[string]any{agenticadmin.KeyAssistantModel: "gpt-x"}); got != "" {
		t.Errorf("a plain model name is refused: %s", got)
	}
}

func widen(prior platformconfig.Values, saved map[string]any) agenticadmin.Widening {
	return agenticadmin.WideningOfSave(prior, saved)
}

// Each setting on and off, each limit raised and lowered, and the outcome the
// action table's classifier names for it.
func TestTheWideningRulesAndTheirClassifierOutcome(t *testing.T) {
	type step struct {
		name     string
		prior    platformconfig.Values
		saved    map[string]any
		widened  bool
		critical bool
		outcome  string
	}
	var steps []step
	for _, key := range agenticadmin.Switches {
		critical := agenticadmin.IsCriticalSwitch(key)
		want := adminaccess.OutcomeWiden
		if critical {
			want = adminaccess.OutcomeWidenCritical
		}
		steps = append(steps,
			step{key + " on", nil, map[string]any{key: true}, true, critical, want},
			step{key + " on, was off", platformconfig.Values{key: false}, map[string]any{key: true}, true, critical, want},
			step{key + " on again", platformconfig.Values{key: true}, map[string]any{key: true}, false, false, adminaccess.OutcomeNarrow},
			step{key + " off", platformconfig.Values{key: true}, map[string]any{key: false}, false, false, adminaccess.OutcomeNarrow},
			step{key + " off, was absent", nil, map[string]any{key: false}, false, false, adminaccess.OutcomeNarrow},
		)
	}
	for _, l := range agenticadmin.Limits {
		lowered := float64(l.Default - 1)
		steps = append(steps,
			step{l.Key + " lowered", nil, map[string]any{l.Key: lowered}, false, false, adminaccess.OutcomeNarrow},
			step{l.Key + " raised back", platformconfig.Values{l.Key: lowered}, map[string]any{l.Key: float64(l.Default)}, true, false, adminaccess.OutcomeWiden},
			step{l.Key + " default saved", nil, map[string]any{l.Key: float64(l.Default)}, false, false, adminaccess.OutcomeNarrow},
		)
		if l.Ceiling > l.Default {
			steps = append(steps, step{l.Key + " raised to the ceiling", nil, map[string]any{l.Key: float64(l.Ceiling)}, true, false, adminaccess.OutcomeWiden})
		}
	}
	steps = append(steps,
		step{"model renamed", nil, map[string]any{agenticadmin.KeyAssistantModel: "m"}, false, false, adminaccess.OutcomeNarrow},
		step{"enabled on with critical on", nil, map[string]any{agenticadmin.KeyEnabled: true, agenticadmin.KeyCriticalInClient: true}, true, true, adminaccess.OutcomeWidenCritical},
		step{"switch off, limit up", platformconfig.Values{agenticadmin.KeyEnabled: true},
			map[string]any{agenticadmin.KeyEnabled: false, agenticadmin.KeyReadsPerHour: float64(900)}, true, false, adminaccess.OutcomeWiden},
		// A mistyped stored row is off, so a good save over it is a widening.
		step{"on over a mistyped row", platformconfig.Values{agenticadmin.KeyEnabled: "true"}, map[string]any{agenticadmin.KeyEnabled: true}, true, false, adminaccess.OutcomeWiden},
	)
	for _, s := range steps {
		got := widen(s.prior, s.saved)
		if got.Widened() != s.widened || got.Critical != s.critical {
			t.Errorf("%s: widened %v critical %v, want %v %v (%v)", s.name, got.Widened(), got.Critical, s.widened, s.critical, got.Keys)
			continue
		}
		if outcome := adminaccess.AgenticAdministrationAction(got.Widened(), got.Critical); outcome != s.outcome {
			t.Errorf("%s: outcome %q, want %q", s.name, outcome, s.outcome)
		}
	}
	for _, key := range []string{agenticadmin.KeyWritesEnabled, agenticadmin.KeyCriticalInClient} {
		if !agenticadmin.IsCriticalSwitch(key) {
			t.Errorf("%s is not critical", key)
		}
	}
	for _, key := range []string{agenticadmin.KeyEnabled, agenticadmin.KeyAssistantEnabled, agenticadmin.KeyPersonalDataExternal, agenticadmin.KeyAssistantModelInternal} {
		if agenticadmin.IsCriticalSwitch(key) {
			t.Errorf("%s is critical", key)
		}
	}
}

// The section's permission is the global administrator's, which no token can
// hold; the section is deny under an elevation, and each outcome is in the
// action table with the danger the ADR names.
func TestThePermissionAndTheActionRows(t *testing.T) {
	if agenticadmin.Permission != "admin.auth.users.super_admin" {
		t.Fatalf("permission %q", agenticadmin.Permission)
	}
	row, ok := adminaccess.Lookup(agenticadmin.Permission)
	if !ok {
		t.Fatal("the permission is not registered")
	}
	if row.Token {
		t.Fatal("the section's permission is a token scope")
	}
	want := map[string]adminaccess.Danger{
		adminaccess.OutcomeWidenCritical: adminaccess.DangerCritical,
		adminaccess.OutcomeWiden:         adminaccess.DangerDangerous,
		adminaccess.OutcomeNarrow:        adminaccess.DangerNone,
	}
	rows := 0
	for _, entry := range adminaccess.ActionTable().Entries() {
		if entry.Selector.Value != agenticadmin.Section {
			continue
		}
		rows++
		if entry.Permission != agenticadmin.Permission {
			t.Errorf("%s: permission %q", entry.Key(), entry.Permission)
		}
		if entry.Elevation != adminaccess.ElevationDeny {
			t.Errorf("%s: elevation %q, want deny", entry.Key(), entry.Elevation)
		}
		if entry.Token != adminaccess.TokenNever {
			t.Errorf("%s: token %q, want never", entry.Key(), entry.Token)
		}
		if entry.Classifier != adminaccess.ClassifyAgenticAdministration {
			t.Errorf("%s: classifier %q", entry.Key(), entry.Classifier)
		}
		outcome := strings.TrimPrefix(entry.Name, agenticadmin.Section+":")
		if entry.Danger != want[outcome] {
			t.Errorf("%s: danger %q, want %q", entry.Key(), entry.Danger, want[outcome])
		}
		if entry.Reason != (entry.Danger != adminaccess.DangerNone) {
			t.Errorf("%s: reason %v for danger %q", entry.Key(), entry.Reason, entry.Danger)
		}
	}
	if rows != len(want) {
		t.Fatalf("%d rows, want %d", rows, len(want))
	}
}

func TestNarrowingNamesTheKillSwitchTurnedOff(t *testing.T) {
	on := platformconfig.Values{agenticadmin.KeyEnabled: true, agenticadmin.KeyAssistantEnabled: true, agenticadmin.KeyWritesEnabled: true}
	for _, c := range []struct {
		name  string
		prior platformconfig.Values
		saved map[string]any
		want  agenticadmin.Narrowing
	}{
		{"endpoint off", on, map[string]any{agenticadmin.KeyEnabled: false}, agenticadmin.Narrowing{EnabledOff: true}},
		{"assistant off", on, map[string]any{agenticadmin.KeyAssistantEnabled: false}, agenticadmin.Narrowing{AssistantOff: true}},
		{"both off", on, map[string]any{agenticadmin.KeyEnabled: false, agenticadmin.KeyAssistantEnabled: false}, agenticadmin.Narrowing{EnabledOff: true}},
		{"nothing", on, map[string]any{agenticadmin.KeyAssistantModel: "m"}, agenticadmin.Narrowing{}},
		{"writes off is no kill switch", on, map[string]any{agenticadmin.KeyWritesEnabled: false}, agenticadmin.Narrowing{}},
		{"already off", nil, map[string]any{agenticadmin.KeyEnabled: false}, agenticadmin.Narrowing{}},
		{"turned on", nil, map[string]any{agenticadmin.KeyEnabled: true}, agenticadmin.Narrowing{}},
	} {
		if got := agenticadmin.NarrowingOfSave(c.prior, c.saved); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestSubscribersRunOnAKillSwitchAndOneFailureStopsNoOther(t *testing.T) {
	agenticadmin.ResetHooks()
	t.Cleanup(agenticadmin.ResetHooks)
	var seen []string
	agenticadmin.OnNarrowed(func(_ context.Context, n agenticadmin.Narrowing) error {
		seen = append(seen, "a")
		return errors.New("a failed")
	})
	agenticadmin.OnNarrowed(nil)
	agenticadmin.OnNarrowed(func(_ context.Context, n agenticadmin.Narrowing) error {
		seen = append(seen, "b")
		return nil
	})
	log := slog.New(slog.DiscardHandler)
	if err := agenticadmin.NotifyNarrowed(t.Context(), agenticadmin.Narrowing{}, log); err != nil || len(seen) != 0 {
		t.Fatalf("a save that narrowed nothing ran subscribers: %v %v", err, seen)
	}
	err := agenticadmin.NotifyNarrowed(t.Context(), agenticadmin.Narrowing{EnabledOff: true}, log)
	if err == nil || !slices.Equal(seen, []string{"a", "b"}) {
		t.Fatalf("err %v seen %v, want both subscribers and the joined error", err, seen)
	}
}
