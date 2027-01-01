// Package toolkitaccess is the Access setting of a toolkit: read only, or read
// and write. A toolkit type that has the setting is listed in the shared
// contract libs/proto/contracts/toolkit-access-v1.json with the tools that
// read, the tools that change something and the tools that always ask a person
// first. An unknown value is read only. What a toolkit without a value may do is
// the contract's "absent": read only, but for SharePoint, whose toolkits were
// saved before the setting existed and keep their change tools.
//
// The worker is what holds a toolkit to its access
// (libs/rust/agent-runtime/src/toolkits/toolkit_access.rs). Main checks the
// value when a toolkit is saved, and reads the lists where it says which tools
// of a toolkit would stop an unattended run. This package embeds a copy of the
// contract that TestContractCopyIsCurrent holds equal to it, because a Go
// module cannot embed a file outside its own directory.
package toolkitaccess

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

// SettingKey is the settings key that holds the choice.
const SettingKey = "access"

// The two values of the setting.
const (
	ReadOnly  = "read_only"
	ReadWrite = "read_write"
)

const contractName = "elitea.toolkit-access.v1"

//go:embed toolkit-access-v1.json
var contractJSON []byte

type rules struct {
	Absent      string              `json:"absent"`
	Read        []string            `json:"read"`
	Change      []string            `json:"change"`
	AlwaysAsk   []string            `json:"always_ask"`
	Permissions map[string][]string `json:"permissions"`

	change, alwaysAsk map[string]bool
}

var toolkits = mustLoad(contractJSON)

func mustLoad(raw []byte) map[string]rules {
	loaded, err := load(raw)
	if err != nil {
		panic(err)
	}
	return loaded
}

// load reads and checks one contract: a tool is listed once, only a change tool
// always asks, each value of the setting names the permissions it needs, and
// "absent" is one of the two values.
func load(raw []byte) (map[string]rules, error) {
	var document struct {
		Contract string           `json:"contract"`
		Toolkits map[string]rules `json:"toolkits"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("toolkitaccess: the contract does not decode: %w", err)
	}
	if document.Contract != contractName {
		return nil, fmt.Errorf("toolkitaccess: the contract is %q", document.Contract)
	}
	for toolkitType, entry := range document.Toolkits {
		if entry.Absent != ReadOnly && entry.Absent != ReadWrite {
			return nil, fmt.Errorf("toolkitaccess: %s does not say what an absent value means", toolkitType)
		}
		read := map[string]bool{}
		for _, tool := range entry.Read {
			if read[tool] {
				return nil, fmt.Errorf("toolkitaccess: %s.%s is listed twice", toolkitType, tool)
			}
			read[tool] = true
		}
		entry.change, entry.alwaysAsk = map[string]bool{}, map[string]bool{}
		for _, tool := range entry.Change {
			if read[tool] || entry.change[tool] {
				return nil, fmt.Errorf("toolkitaccess: %s.%s is listed twice", toolkitType, tool)
			}
			entry.change[tool] = true
		}
		for _, tool := range entry.AlwaysAsk {
			if !entry.change[tool] {
				return nil, fmt.Errorf("toolkitaccess: %s.%s always asks and is not a change tool", toolkitType, tool)
			}
			entry.alwaysAsk[tool] = true
		}
		for _, access := range []string{ReadOnly, ReadWrite} {
			if len(entry.Permissions[access]) == 0 {
				return nil, fmt.Errorf("toolkitaccess: %s names no permission for %s", toolkitType, access)
			}
		}
		document.Toolkits[toolkitType] = entry
	}
	return document.Toolkits, nil
}

// Valid reports whether the settings hold a value the setting can have. A type
// without the setting, and a toolkit that does not say (absent or null), are
// valid.
func Valid(toolkitType string, settings map[string]any) bool {
	if _, listed := toolkits[toolkitType]; !listed {
		return true
	}
	value := settings[SettingKey]
	return value == nil || value == ReadOnly || value == ReadWrite
}

// Of is the access a toolkit has: the saved value, what no value means for its
// type, and read only for any other value. It is empty for a type without the
// setting.
func Of(toolkitType string, settings map[string]any) string {
	entry, listed := toolkits[toolkitType]
	switch value := settings[SettingKey]; {
	case !listed:
		return ""
	case value == nil:
		return entry.Absent
	case value == ReadWrite:
		return ReadWrite
	default:
		return ReadOnly
	}
}

// OlderThanTheSetting reports whether toolkits of the type were saved before
// the setting existed, so that no value means read and write.
func OlderThanTheSetting(toolkitType string) bool {
	return toolkits[toolkitType].Absent == ReadWrite
}

// Withholds reports whether the access of a toolkit keeps the tool from it: the
// tool changes something and the toolkit is not read and write.
func Withholds(toolkitType string, settings map[string]any, tool string) bool {
	return toolkits[toolkitType].change[tool] && Of(toolkitType, settings) != ReadWrite
}

// AlwaysAsks reports whether the tool asks a person first whatever the approval
// policy says, because it sends to other people or deletes.
func AlwaysAsks(toolkitType, tool string) bool {
	return toolkits[toolkitType].alwaysAsk[tool]
}
