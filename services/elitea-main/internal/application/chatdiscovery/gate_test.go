package chatdiscovery

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type settingsStub struct {
	settings platformconfig.ChatDiscoverySettings
	err      error
}

func (s settingsStub) Get(context.Context) (platformconfig.ChatDiscoverySettings, error) {
	return s.settings, s.err
}

// projectStoreStub is the project switch: absent from the map means on.
type projectStoreStub struct {
	off   map[objectids.ProjectID]bool
	err   error
	wrote []bool
}

func (s *projectStoreStub) ProjectEnabled(_ context.Context, id objectids.ProjectID) (bool, error) {
	return !s.off[id], s.err
}

func (s *projectStoreStub) SetProjectEnabled(_ context.Context, id objectids.ProjectID, _ objectids.UserID, enabled bool) error {
	s.wrote = append(s.wrote, enabled)
	if s.err != nil {
		return s.err
	}
	if s.off == nil {
		s.off = map[objectids.ProjectID]bool{}
	}
	s.off[id] = !enabled
	return nil
}

func TestGateWithoutASettingIsTodaysBehaviour(t *testing.T) {
	for name, gate := range map[string]*Gate{"nil gate": nil, "nil reader": NewGate(nil)} {
		if gate.Forbidden(context.Background()) {
			t.Errorf("%s forbids discovery", name)
		}
		if got := gate.DiscoveryMode(context.Background()); got != chatdiscovery.ModeLegacy {
			t.Errorf("%s mode = %q, want legacy", name, got)
		}
	}
}

func TestGateReadsTheSavedSetting(t *testing.T) {
	gate := NewGate(settingsStub{settings: platformconfig.ChatDiscoverySettings{
		Forbidden: true, Mode: chatdiscovery.ModeGoverned,
	}})
	if !gate.Forbidden(context.Background()) {
		t.Error("a forbidden installation was not forbidden")
	}
	if got := gate.DiscoveryMode(context.Background()); got != chatdiscovery.ModeGoverned {
		t.Errorf("mode = %q, want governed", got)
	}
}

func TestGateFailsClosedWhenTheSettingCannotBeRead(t *testing.T) {
	gate := NewGate(settingsStub{err: errors.New("database down")})
	if !gate.Forbidden(context.Background()) {
		t.Error("an unreadable setting did not forbid discovery")
	}
	if got := gate.DiscoveryMode(context.Background()); got != chatdiscovery.ModeLegacy {
		t.Errorf("mode = %q, want legacy", got)
	}
}

func TestTheFloorIsRequiredPastLegacyAndWhenTheSettingCannotBeRead(t *testing.T) {
	for mode, want := range map[chatdiscovery.Mode]bool{
		chatdiscovery.ModeLegacy: false, chatdiscovery.ModeGoverned: true, chatdiscovery.ModeGovernedToolkits: true,
	} {
		gate := NewGate(settingsStub{settings: platformconfig.ChatDiscoverySettings{Mode: mode}})
		if got := gate.FloorRequired(context.Background()); got != want {
			t.Errorf("%s: floor required = %v, want %v", mode, got, want)
		}
	}
	if NewGate(nil).FloorRequired(context.Background()) {
		t.Error("an installation that never saved the setting has the floor")
	}
	if !NewGate(settingsStub{err: errors.New("database down")}).FloorRequired(context.Background()) {
		t.Error("an unreadable setting took the floor away")
	}
}

func TestAProjectWithNoSwitchIsOn(t *testing.T) {
	project := objectids.ProjectIDFromTestNumber(7)
	for name, gate := range map[string]*Gate{
		"no store":        NewGate(nil),
		"nothing stored":  NewGate(nil).WithProjects(&projectStoreStub{}),
		"another project": NewGate(nil).WithProjects(&projectStoreStub{off: map[objectids.ProjectID]bool{objectids.ProjectIDFromTestNumber(8): true}}),
	} {
		if gate.Off(context.Background(), project) {
			t.Errorf("%s: the project is off", name)
		}
	}
}

// The project switch and the installation setting each turn discovery off, in
// every mode.
func TestEitherSwitchTurnsDiscoveryOffInEveryMode(t *testing.T) {
	project := objectids.ProjectIDFromTestNumber(7)
	for _, mode := range chatdiscovery.Modes {
		for _, forbidden := range []bool{false, true} {
			for _, projectOff := range []bool{false, true} {
				store := &projectStoreStub{off: map[objectids.ProjectID]bool{project: projectOff}}
				gate := NewGate(settingsStub{settings: platformconfig.ChatDiscoverySettings{Forbidden: forbidden, Mode: mode}}).WithProjects(store)
				if got, want := gate.Off(context.Background(), project), forbidden || projectOff; got != want {
					t.Errorf("%s forbidden=%v projectOff=%v: off=%v, want %v", mode, forbidden, projectOff, got, want)
				}
			}
		}
	}
}

func TestAProjectSwitchThatCannotBeReadCountsAsOff(t *testing.T) {
	gate := NewGate(nil).WithProjects(&projectStoreStub{err: errors.New("database down")})
	if !gate.Off(context.Background(), objectids.ProjectIDFromTestNumber(7)) {
		t.Error("an unreadable project switch left discovery on")
	}
}

func TestSetStoresTheSwitchAndAnswersTheNewState(t *testing.T) {
	project, actor := objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(3)
	store := &projectStoreStub{}
	gate := NewGate(nil).WithProjects(store)
	state, err := gate.Set(context.Background(), project, actor, false)
	if err != nil || state.Enabled || state.ProjectID != project || len(store.wrote) != 1 {
		t.Fatalf("state=%+v err=%v wrote=%v", state, err, store.wrote)
	}
	state, err = gate.Set(context.Background(), project, actor, true)
	if err != nil || !state.Enabled {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if _, err := NewGate(nil).Set(context.Background(), project, actor, false); err == nil {
		t.Error("a gate with no store accepted a write")
	}
}

type findableStub struct {
	findable bool
	err      error
	reads    int
}

func (s *findableStub) ProjectHasFindable(context.Context, objectids.ProjectID, chatdiscovery.Mode) (bool, error) {
	s.reads++
	return s.findable, s.err
}

// "Nothing to find" is a governed-and-above answer: legacy keeps today's
// behaviour for a project with an empty library, and the project and
// installation switches still decide first.
func TestNothingToFindAppliesOnlyPastLegacy(t *testing.T) {
	project := objectids.ProjectIDFromTestNumber(7)
	for _, mode := range chatdiscovery.Modes {
		gate := NewGate(settingsStub{settings: platformconfig.ChatDiscoverySettings{Mode: mode}}).
			WithFindable(&findableStub{findable: false})
		want := ""
		if mode.Governed() {
			want = ReasonNothingToFind
		}
		if got := gate.Reason(context.Background(), project); got != want {
			t.Errorf("%s: reason %q, want %q", mode, got, want)
		}
	}
	for _, mode := range chatdiscovery.Modes {
		gate := NewGate(settingsStub{settings: platformconfig.ChatDiscoverySettings{Mode: mode}}).
			WithFindable(&findableStub{findable: true})
		if got := gate.Reason(context.Background(), project); got != "" {
			t.Errorf("%s: a project with items reads %q", mode, got)
		}
	}
}

func TestReasonsComeInOrderAndAnUnreadableProbeIsFindable(t *testing.T) {
	project := objectids.ProjectIDFromTestNumber(7)
	governed := platformconfig.ChatDiscoverySettings{Mode: chatdiscovery.ModeGoverned}
	off := &projectStoreStub{off: map[objectids.ProjectID]bool{project: true}}
	empty := &findableStub{findable: false}

	forbidden := NewGate(settingsStub{settings: platformconfig.ChatDiscoverySettings{Forbidden: true, Mode: chatdiscovery.ModeGoverned}}).WithProjects(off).WithFindable(empty)
	if got := forbidden.Reason(context.Background(), project); got != ReasonPlatformForbidden {
		t.Errorf("forbidden: %q", got)
	}
	projectOff := NewGate(settingsStub{settings: governed}).WithProjects(off).WithFindable(empty)
	if got := projectOff.Reason(context.Background(), project); got != ReasonProjectOff {
		t.Errorf("project off: %q", got)
	}
	broken := NewGate(settingsStub{settings: governed}).WithFindable(&findableStub{err: errors.New("down")})
	if got := broken.Reason(context.Background(), project); got != "" {
		t.Errorf("an unreadable probe read %q, want on", got)
	}
}

// The answer is cached for FindableTTL, then read again: a project that gains
// its first item is findable within that time.
func TestFindableAnswerIsCachedForAFewSeconds(t *testing.T) {
	project := objectids.ProjectIDFromTestNumber(7)
	probe := &findableStub{findable: false}
	gate := NewGate(settingsStub{settings: platformconfig.ChatDiscoverySettings{Mode: chatdiscovery.ModeGoverned}}).WithFindable(probe)
	now := time.Now()
	gate.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if gate.Reason(context.Background(), project) != ReasonNothingToFind {
			t.Fatal("an empty project was findable")
		}
	}
	if probe.reads != 1 {
		t.Fatalf("probe read %d times, want 1 within the TTL", probe.reads)
	}
	probe.findable = true
	now = now.Add(FindableTTL + time.Millisecond)
	if got := gate.Reason(context.Background(), project); got != "" || probe.reads != 2 {
		t.Fatalf("after the TTL: reason %q, reads %d; want on and a second read", got, probe.reads)
	}
}
