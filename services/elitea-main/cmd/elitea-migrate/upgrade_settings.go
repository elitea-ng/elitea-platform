package main

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

func init() {
	// Settings translates the old numbers that the job's environment holds
	// (ELITEA_AI_PROJECT_ID and the other names of the public project, the
	// support project) and stores the GUIDs in the copy (ADR-0068, A2.4). The
	// factory does no I/O: the DSN is read when a number has to be translated.
	factories.Settings = func(e *upgradeEnv) (upgrade.SettingsTranslator, error) {
		return &upgrade.SettingsTranslatorPg{Lookup: e.Lookup}, nil
	}
}
