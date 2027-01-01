package platformconfig

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

func TestChatDiscoverySettingsDefaultsAreToday(t *testing.T) {
	for name, values := range map[string]Values{
		"never saved":   {},
		"garbage chat":  {KeyChatDiscoveryChat: "off"},
		"garbage mode":  {KeyChatDiscoveryMode: "governed-toolkits"},
		"not a string":  {KeyChatDiscoveryChat: 1, KeyChatDiscoveryMode: true},
		"allowed saved": {KeyChatDiscoveryChat: ChatDiscoveryAllowed, KeyChatDiscoveryMode: "legacy"},
	} {
		got := ChatDiscoverySettingsFromValues(values)
		if got.Forbidden || got.Mode != chatdiscovery.ModeLegacy {
			t.Errorf("%s: %+v, want allowed and legacy", name, got)
		}
	}
}

func TestChatDiscoverySettingsReadSavedValues(t *testing.T) {
	got := ChatDiscoverySettingsFromValues(Values{KeyChatDiscoveryChat: "forbidden", KeyChatDiscoveryMode: "governed_toolkits"})
	if !got.Forbidden || got.Mode != chatdiscovery.ModeGovernedToolkits {
		t.Errorf("%+v, want forbidden and governed_toolkits", got)
	}
	got = ChatDiscoverySettingsFromValues(Values{KeyChatDiscoveryMode: "governed"})
	if got.Forbidden || got.Mode != chatdiscovery.ModeGoverned {
		t.Errorf("%+v, want allowed and governed", got)
	}
}
