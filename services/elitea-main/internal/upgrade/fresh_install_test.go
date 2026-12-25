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
