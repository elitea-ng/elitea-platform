package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

func lookupMap(m map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) { v, ok := m[name]; return v, ok }
}

// What the conversion refuses from the environment alone is read before the
// window opens (issue 4693). The same functions refuse it again inside the window.
func TestTheConversionRefusesItsEnvironmentBeforeTheWindow(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		env  map[string]string
		ok   bool
	}{
		{"nothing set", nil, true},
		{"a project number", map[string]string{"ELITEA_AI_PROJECT_ID": "7"}, true},
		{"a value that is no project", map[string]string{"ELITEA_AI_PROJECT_ID": "seven"}, false},
		{"two names that disagree", map[string]string{"ELITEA_AI_PROJECT_ID": "7", "AI_PROJECT_ID": "8"}, false},
		{"an app role that the app URL contradicts", map[string]string{
			"ELITEA_APP_ROLE": "one", "ELITEA_APP_DATABASE_URL": "postgres://another@db/app"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &converter{lookup: lookupMap(tc.env)}
			err := c.CheckBeforeWindow(ctx, upgrade.Env{})
			if tc.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, upgrade.ErrRefused)
		})
	}
}

// The settings translator refuses a variable that is no number, and two variables
// that disagree, before the window and without a database.
func TestTheSettingsAreCheckedBeforeTheWindowWithoutADatabase(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		env  map[string]string
		ok   bool
	}{
		{"nothing set", nil, true},
		{"a number", map[string]string{"ELITEA_AI_PROJECT_ID": "7"}, true},
		{"a GUID", map[string]string{"ELITEA_AI_PROJECT_ID": "6f2c1f3e-8a1c-4b53-9c1e-0a6f6b9f2d11"}, true},
		{"no number", map[string]string{"ELITEA_AI_PROJECT_ID": "seven"}, false},
		{"two names that disagree", map[string]string{"ELITEA_AI_PROJECT_ID": "7", "AI_PROJECT_ID": "8"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &upgrade.SettingsTranslatorPg{Lookup: lookupMap(tc.env)}
			err := tr.CheckBeforeWindow(ctx, upgrade.Env{})
			if tc.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, upgrade.ErrRefused)
		})
	}
}
