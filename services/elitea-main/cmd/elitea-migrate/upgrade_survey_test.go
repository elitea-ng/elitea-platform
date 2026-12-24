package main

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

func newSurveyor(values map[string]string, binary func() (string, error)) *surveyor {
	if binary == nil {
		binary = func() (string, error) { return "/elitea-main", nil }
	}
	return &surveyor{env: &upgradeEnv{Lookup: lookupOf(values), Log: quiet}, binary: binary}
}

func surveyEnv(dbs ...upgrade.Database) upgrade.Env {
	return upgrade.Env{Run: upgrade.Run{Databases: dbs}, Log: slog.New(slog.DiscardHandler)}
}

func TestComponentsAreReadFromTheListOrTheSettings(t *testing.T) {
	s := newSurveyor(map[string]string{envComponents: "runtime, gateway agentstate"}, nil)
	got, err := s.components()
	require.NoError(t, err)
	require.Equal(t, map[string]bool{compRuntime: true, compGateway: true, compAgentState: true}, got)

	_, err = newSurveyor(map[string]string{envComponents: "runtime,gatewya"}, nil).components()
	require.ErrorIs(t, err, upgrade.ErrUsage, "a misspelt word would switch a check off")

	got, err = newSurveyor(map[string]string{switchNATSURLEnv: "nats://n:4222", vectorTargetEnv: "vector:9000"}, nil).components()
	require.NoError(t, err)
	require.True(t, got[compRuntime])
	require.True(t, got[compVector])
	require.False(t, got[compGateway])
	require.False(t, got[compAgentState])
}

func TestAListedComponentWithNoInputIsARefusal(t *testing.T) {
	main := upgrade.Database{Role: upgrade.RoleMain, Name: "app"}
	base := map[string]string{envUpgradeAdminURL: "postgres://root@db/postgres", "ELITEA_ARTIFACTS_ENABLED": "false"}
	with := func(extra map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}

	require.NoError(t, newSurveyor(base, nil).CheckInputs(context.Background(), surveyEnv(main)))

	for name, values := range map[string]map[string]string{
		"agent-state, no URL": with(map[string]string{envComponents: compAgentState}),
		"runtime, no NATS":    with(map[string]string{envComponents: compRuntime}),
		"gateway, no NATS":    with(map[string]string{envComponents: compGateway}),
		"vector, no target":   with(map[string]string{envComponents: compVector}),
	} {
		err := newSurveyor(values, nil).CheckInputs(context.Background(), surveyEnv(main))
		require.ErrorIs(t, err, upgrade.ErrRefused, name)
		require.Equal(t, upgrade.ExitRefused, upgrade.ExitCode(err), name)
	}
}

func TestInputsNeedTheAdminURLTheKeysAndTheServerBinary(t *testing.T) {
	main := upgrade.Database{Role: upgrade.RoleMain, Name: "app"}
	values := map[string]string{"ELITEA_ARTIFACTS_ENABLED": "false"}
	err := newSurveyor(values, nil).CheckInputs(context.Background(), surveyEnv(main))
	require.ErrorIs(t, err, upgrade.ErrRefused)
	require.ErrorContains(t, err, envUpgradeAdminURL)

	// PGURL is accepted, as the dbInit job calls it.
	values = map[string]string{envUpgradeAdminAlt: "postgres://root@db/postgres", "ELITEA_ARTIFACTS_ENABLED": "false"}
	require.NoError(t, newSurveyor(values, nil).CheckInputs(context.Background(), surveyEnv(main)))

	// The server binary is part of the image; without it the check cannot run.
	err = newSurveyor(values, func() (string, error) { return "", errors.New("elitea-main is not beside elitea-migrate") }).
		CheckInputs(context.Background(), surveyEnv(main))
	require.ErrorIs(t, err, upgrade.ErrRefused)
	require.ErrorContains(t, err, "check of the new server")

	// A key file that is named and missing is a stop. The message names the setting, not a path.
	values["ELITEA_KEYS_FILE"] = "/does/not/exist"
	err = newSurveyor(values, nil).CheckInputs(context.Background(), surveyEnv(main))
	require.ErrorContains(t, err, "ELITEA_KEYS_FILE")
	require.NotContains(t, err.Error(), "/does/not/exist")
}

// DeepWiki and Inventory keep their wikis and graphs when they have a database of
// their own: the upgrade converts it with the map of the main database, so the
// survey has nothing to refuse.
func TestADatabaseOfTheProviderIsConvertedAndNotRefused(t *testing.T) {
	values := map[string]string{envUpgradeAdminURL: "postgres://root@db/postgres", "ELITEA_ARTIFACTS_ENABLED": "false"}
	require.NoError(t, newSurveyor(values, nil).CheckInputs(context.Background(), surveyEnv(
		upgrade.Database{Role: upgrade.RoleMain, Name: "app"}, upgrade.Database{Role: upgrade.RoleDeepWiki, Name: "wiki"},
		upgrade.Database{Role: upgrade.RoleInventory, Name: "inv"})))
}

// This build of the server cannot read the public project as a GUID, so a
// converted platform would stop at start. The stop must come here, before the
// window, and not in the self-check inside it.
func TestAPublicProjectSettingIsRefusedBeforeTheWindow(t *testing.T) {
	main := upgrade.Database{Role: upgrade.RoleMain, Name: "app"}
	values := map[string]string{envUpgradeAdminURL: "postgres://root@db/postgres", "ELITEA_ARTIFACTS_ENABLED": "false"}
	require.NoError(t, newSurveyor(values, nil).CheckInputs(context.Background(), surveyEnv(main)))

	values["ELITEA_AI_PROJECT_ID"] = "7"
	values["PUBLIC_PROJECT_ID"] = "7"
	err := newSurveyor(values, nil).CheckInputs(context.Background(), surveyEnv(main))
	require.ErrorIs(t, err, upgrade.ErrRefused)
	require.ErrorContains(t, err, "ELITEA_AI_PROJECT_ID")
	require.ErrorContains(t, err, "PUBLIC_PROJECT_ID")
	require.ErrorContains(t, err, "Nothing was changed")

	// an empty value is not set
	values = map[string]string{envUpgradeAdminURL: "postgres://root@db/postgres", "ELITEA_ARTIFACTS_ENABLED": "false", "ELITEA_AI_PROJECT_ID": " "}
	require.NoError(t, newSurveyor(values, nil).CheckInputs(context.Background(), surveyEnv(main)))
}
