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

// The defaults are the numbers of ADR-0080; a value outside the bounds, which
// only a hand-written row can hold, keeps the default.
func TestChatDiscoveryLimits(t *testing.T) {
	want := chatdiscovery.Limits{
		LaunchesPerTurn: 3, LaunchesPerConversation: 12, SearchesPerTurn: 4, DescribesPerTurn: 6, ChildTokensPerTurn: 300_000,
	}
	if got := ChatDiscoverySettingsFromValues(Values{}).Limits; got != want {
		t.Errorf("defaults = %+v, want %+v", got, want)
	}
	for _, field := range chatdiscovery.LimitFields {
		for _, value := range []any{float64(field.Min - 1), float64(field.Max + 1), float64(field.Min) + 0.5, "1"} {
			if got := ChatDiscoverySettingsFromValues(Values{field.Key: value}).Limits; got != want {
				t.Errorf("%s = %v: %+v, want the defaults", field.Key, value, got)
			}
		}
		for _, value := range []int{field.Min, field.Max} {
			got := ChatDiscoverySettingsFromValues(Values{field.Key: float64(value)}).Limits
			if *field.Of(&got) != value {
				t.Errorf("%s = %d: %+v", field.Key, value, got)
			}
		}
	}
}
