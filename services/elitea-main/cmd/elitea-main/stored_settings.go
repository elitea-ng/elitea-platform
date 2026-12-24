package main

import (
	"os"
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
