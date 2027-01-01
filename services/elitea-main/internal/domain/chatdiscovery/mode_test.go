package chatdiscovery

import "testing"

func TestParseModeAcceptsOnlyTheVocabulary(t *testing.T) {
	for _, mode := range Modes {
		got, ok := ParseMode(string(mode))
		if !ok || got != mode {
			t.Errorf("%q: got %q ok=%v", mode, got, ok)
		}
	}
	for _, bad := range []string{"", "Legacy", "toolkits", "governed-toolkits", "on"} {
		if _, ok := ParseMode(bad); ok {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestOnlyTheModesAfterLegacyAreGoverned(t *testing.T) {
	want := map[Mode]bool{ModeLegacy: false, ModeGoverned: true, ModeGovernedToolkits: true}
	for mode, governed := range want {
		if mode.Governed() != governed {
			t.Errorf("%s governed = %v, want %v", mode, mode.Governed(), governed)
		}
	}
	if DefaultMode != ModeLegacy {
		t.Errorf("default mode = %q, want legacy", DefaultMode)
	}
}
