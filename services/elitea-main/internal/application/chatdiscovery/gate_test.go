package chatdiscovery

import (
	"context"
	"errors"
	"testing"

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
