package chatdiscovery

import (
	"context"
	"errors"
	"testing"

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
