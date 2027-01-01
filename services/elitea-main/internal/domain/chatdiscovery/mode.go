// Package chatdiscovery holds the words of Auto-discovery in chats (ADR-0080):
// the installation's release guard and the key an item uses to opt out. It has
// no behaviour of its own; Main reads the settings and applies them.
package chatdiscovery

import "strings"

// Mode is the release guard of the installation setting `chat_discovery`. The
// project switch and the item switch work in every mode.
type Mode string

const (
	// ModeLegacy is the behaviour before the epic, exactly: the start of a
	// chat, the list and the tools are as they were for every project that
	// switched nothing off. It is the default.
	ModeLegacy Mode = "legacy"
	// ModeGoverned adds the listing rules and limits for agents and
	// pipelines, the questions at the call and the new list.
	ModeGoverned Mode = "governed"
	// ModeGovernedToolkits adds toolkits as the third kind that can be found
	// and launched.
	ModeGovernedToolkits Mode = "governed_toolkits"
)

// Modes are the values of the setting, in the order of the release.
var Modes = []Mode{ModeLegacy, ModeGoverned, ModeGovernedToolkits}

// DefaultMode is a deployment that never saved the setting.
const DefaultMode = ModeLegacy

// ParseMode reads one value of the vocabulary.
func ParseMode(raw string) (Mode, bool) {
	value := Mode(strings.TrimSpace(raw))
	for _, candidate := range Modes {
		if candidate == value {
			return value, true
		}
	}
	return "", false
}

// Governed is true for the modes after legacy.
func (m Mode) Governed() bool {
	return m == ModeGoverned || m == ModeGovernedToolkits
}
