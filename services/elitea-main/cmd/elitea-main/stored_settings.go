package main

import (
	"os"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

// The settings that the upgrade to GUIDs translated are applied at start by
// upgradesettings.Apply (ADR-0068, Amendment 2, A2.4); this is the setter of the
// process.
func setProcessEnv(name, value string, present bool) error {
	if !present {
		return os.Unsetenv(name)
	}
	return os.Setenv(name, value)
}

// publicProjectVariables are the variables of the public project setting.
func publicProjectVariables() []string {
	return append([]string{publicproject.Canonical}, publicproject.Deprecated...)
}

// snapshotLookup reads the named variables now and answers for them from the
// copy later. The stored settings are put into the environment of the process,
// and the checks of what a person wrote must not see them.
func snapshotLookup(lookup func(string) (string, bool), names []string) func(string) (string, bool) {
	type held struct {
		value   string
		present bool
	}
	seen := map[string]held{}
	for _, n := range names {
		v, p := lookup(n)
		seen[n] = held{v, p}
	}
	return func(name string) (string, bool) {
		if h, ok := seen[name]; ok {
			return h.value, h.present
		}
		return lookup(name)
	}
}
