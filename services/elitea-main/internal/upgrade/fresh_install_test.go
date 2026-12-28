package upgrade_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/upgradetest"
)

// freshSpy is the settings translator of a fresh installation: it notes how many
// calls the world had seen when each part ran, so that the order against the
// migrations and the conversion can be read.
type freshSpy struct {
	upgradetest.FakeSettings
	w      *upgradetest.World
	checks error
	seen   map[string]int
}

func (s *freshSpy) note(name string) { s.seen[name] = len(s.w.Calls()) }

func (s *freshSpy) CheckFresh(context.Context, upgrade.Env) error {
	s.note("check")
	return s.checks
}

func (s *freshSpy) NameFirstProject(context.Context, upgrade.Env) error {
	s.note("name")
	return nil
}

func (s *freshSpy) SettleFresh(context.Context, upgrade.Env) error {
	s.note("settle")
	return nil
}

func (h *harness) freshWith(checks error) *freshSpy {
	spy := &freshSpy{w: h.w, checks: checks, seen: map[string]int{}}
	spy.FakeSettings = upgradetest.FakeSettings{W: h.w}
	h.mutate = func(d *upgrade.Deps) { d.Settings = spy }
	h.store.NoAdmin = true
	h.w.With(func() { h.w.Fresh = true })
	return spy
}

func TestAFreshInstallNamesTheFirstProjectBetweenTheMigrationsAndTheConversion(t *testing.T) {
	h := newHarness(t)
	spy := h.freshWith(nil)
	require.NoError(t, h.upgrade())
	// Calls: Mode.Detect, Converter.Migrate, Converter.Convert.
	require.Equal(t, []string{"Mode.Detect", "Converter.Migrate:inplace", "Converter.Convert:inplace"}, h.w.Calls())
	require.Equal(t, 1, spy.seen["check"], "the check runs before the migrations write anything")
	require.Equal(t, 2, spy.seen["name"], "the first project is named after the migrations and before the conversion")
	require.Equal(t, 3, spy.seen["settle"], "the settings are settled after the conversion")
}

func TestAFreshInstallWithASettingThatIsNoGUIDWritesNothing(t *testing.T) {
	h := newHarness(t)
	h.freshWith(upgrade.Refusef("ELITEA_AI_PROJECT_ID holds %q, which is no project GUID", "7"))
	err := h.upgrade()
	require.Error(t, err)
	var exit *upgrade.ExitError
	require.True(t, errors.As(err, &exit))
	require.False(t, h.w.Called("Converter.Migrate:inplace"), "nothing was migrated")
	require.False(t, h.w.Called("Converter.Convert:inplace"))
}

// markedMode is the mode detector of a database that keeps a fresh-install
// marker, as the real one does: once the migrations ran, a database with no
// marker is an old one, and a database with the marker is still a fresh one.
type markedMode struct {
	upgradetest.FakeMode
	// useMarker is false for a detector that has no marker (the old behaviour).
	useMarker bool
	marked    bool
	migrated  bool
	converted bool
}

func (m *markedMode) Detect(ctx context.Context) (upgrade.Mode, error) {
	if _, err := m.FakeMode.Detect(ctx); err != nil {
		return "", err
	}
	switch {
	case m.converted:
		return upgrade.ModeConverted, nil
	case m.marked || !m.migrated:
		return upgrade.ModeFresh, nil
	}
	return upgrade.ModeLegacy, nil
}

func (m *markedMode) MarkFresh(context.Context) error {
	if m.useMarker {
		m.marked = true
	}
	return nil
}

func (m *markedMode) ConversionStarted(context.Context) (bool, error) { return false, nil }

// A fresh installation that is stopped after the migrations and before the
// conversion is taken for a fresh installation again. Without the marker (the
// old behaviour) the same stop makes the next start an upgrade of an old database.
func TestAFreshInstallStoppedBetweenTheMigrationsAndTheConversionIsStillFresh(t *testing.T) {
	for _, tc := range []struct {
		name      string
		useMarker bool
		wantMode  upgrade.Mode
	}{
		{"with the marker", true, upgrade.ModeFresh},
		{"without the marker, as before", false, upgrade.ModeLegacy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			mode := &markedMode{FakeMode: upgradetest.FakeMode{W: h.w}, useMarker: tc.useMarker}
			h.mutate = func(d *upgrade.Deps) { d.Mode = mode }
			h.store.NoAdmin = true
			h.w.OnCall = func(call string) {
				switch call {
				case "Converter.Migrate:inplace":
					mode.migrated = true
				case "Converter.Convert:inplace":
					// The process stops here, after the migrations, before the conversion.
					panic(killed{call})
				}
			}
			wasKilled, err := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
			require.True(t, wasKilled, "the first start stops between the migrations and the conversion: %v", err)
			require.True(t, mode.migrated)
			require.Equal(t, tc.useMarker, mode.marked, "the marker is written before the first migration")

			got, err := mode.Detect(ctxT(t))
			require.NoError(t, err)
			require.Equal(t, tc.wantMode, got)
			if !tc.useMarker {
				return
			}
			// The second start finishes the installation without a window.
			h.w.OnCall = func(call string) {
				if call == "Converter.Convert:inplace" {
					mode.converted = true
				}
			}
			require.NoError(t, h.upgrade())
			require.Equal(t, 1, h.w.Count("Converter.Convert:inplace"), "the first call was stopped before it was noted")
			require.False(t, h.w.Called("DB.Copy"), "no copy and no window for a fresh installation")
		})
	}
}

// The marker is written before the first migration, and after the check that
// can refuse.
func TestTheFreshMarkerIsWrittenBeforeTheFirstMigration(t *testing.T) {
	h := newHarness(t)
	mode := &markedMode{FakeMode: upgradetest.FakeMode{W: h.w}, useMarker: true}
	h.mutate = func(d *upgrade.Deps) { d.Mode = mode }
	h.store.NoAdmin = true
	markedBeforeMigrate := false
	h.w.OnCall = func(call string) {
		if call == "Converter.Migrate:inplace" {
			markedBeforeMigrate = mode.marked
		}
	}
	require.NoError(t, h.upgrade())
	require.True(t, markedBeforeMigrate)
}

// earlySettings and earlyConverter have a check on the environment alone, as the
// real parts do, and count how often it ran.
type earlySettings struct {
	upgradetest.FakeSettings
	err error
	ran int
}

func (s *earlySettings) CheckBeforeWindow(context.Context, upgrade.Env) error {
	s.ran++
	return s.err
}

type earlyConverter struct {
	upgradetest.FakeConverter
	err error
	ran int
}

func (c *earlyConverter) CheckBeforeWindow(context.Context, upgrade.Env) error {
	c.ran++
	return c.err
}

// A refusal that needs no data is read before anything is stopped (issue 4693):
// no maintenance, no stopped writer, no copy.
func TestARefusalOnTheEnvironmentIsReadBeforeTheWindowOpens(t *testing.T) {
	for _, tc := range []struct {
		name  string
		which string
	}{{"settings", "settings"}, {"conversion", "converter"}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			settings := &earlySettings{FakeSettings: upgradetest.FakeSettings{W: h.w}}
			conv := &earlyConverter{FakeConverter: upgradetest.FakeConverter{W: h.w}}
			boom := upgrade.Refusef("ELITEA_AI_PROJECT_ID holds %q, which is not a number", "x")
			if tc.which == "settings" {
				settings.err = boom
			} else {
				conv.err = boom
			}
			h.mutate = func(d *upgrade.Deps) { d.Settings, d.Converter = settings, conv }
			err := h.upgrade()
			exitOf(t, err, upgrade.ExitRefused)
			require.Contains(t, err.Error(), "ELITEA_AI_PROJECT_ID")
			require.Equal(t, 1, settings.ran)
			require.Equal(t, 1, conv.ran, "both checks run, so that one run names every problem")
			for _, call := range []string{"Drain.EnterMaintenance", "Fence.Stop:1", "DB.Copy", "Converter.Migrate:copy"} {
				require.False(t, h.w.Called(call), call)
			}
			require.Equal(t, upgrade.StateFailed, h.latest().State)
			require.True(t, h.latest().Refused)
		})
	}
}

func TestChecksOnTheEnvironmentThatPassDoNotStopTheUpgrade(t *testing.T) {
	h := newHarness(t)
	settings := &earlySettings{FakeSettings: upgradetest.FakeSettings{W: h.w}}
	conv := &earlyConverter{FakeConverter: upgradetest.FakeConverter{W: h.w}}
	h.mutate = func(d *upgrade.Deps) { d.Settings, d.Converter = settings, conv }
	require.NoError(t, h.upgrade())
	require.Equal(t, 1, settings.ran)
	require.True(t, h.w.Called("DB.Swap"))
}
