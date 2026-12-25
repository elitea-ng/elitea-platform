package main

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

func TestPlatformOf(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"a pod", map[string]string{"KUBERNETES_SERVICE_HOST": "10.0.0.1"}, "kubernetes"},
		{"compose", map[string]string{"ELITEA_CONTAINER_SOCKET": "/var/run/docker.sock"}, "engine"},
		{"nothing set: compose is the default", nil, "engine"},
		{"the native script on the CI pool, which is a pod too", map[string]string{upgrade.EnvNativeStateDir: "/state", "KUBERNETES_SERVICE_HOST": "10.0.0.1"}, "process"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, platformOf(func(k string) (string, bool) { v, ok := tc.env[k]; return v, ok }))
		})
	}
}

// The factories read nothing: a converted deployment has no token and no socket.
func TestFenceFactoriesDoNoIO(t *testing.T) {
	missing := t.TempDir() + "/none.sock"
	env := &upgradeEnv{Lookup: func(k string) (string, bool) { return missing, k == "ELITEA_CONTAINER_SOCKET" }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	f, err := factories.Fence(env)
	require.NoError(t, err)
	o, err := factories.Opener(env)
	require.NoError(t, err)
	require.NotNil(t, f)
	require.NotNil(t, o)
	// the first use says what is missing, and it is a refusal that a person can act on
	err = f.Probe(context.Background(), upgrade.Env{Log: env.Log})
	require.ErrorIs(t, err, upgrade.ErrRefused)
}
