package upgrade

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAdminConfigNamesADatabaseThatExists(t *testing.T) {
	for name, tc := range map[string]struct{ dsn, want string }{
		"the superuser Secret of CloudNativePG": {"postgresql://postgres:p@db-rw.ns:5432/*", "postgres"},
		"a named database":                      {"postgresql://admin:p@db:5432/elitea", "elitea"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := AdminConfig(tc.dsn)
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.Database)
		})
	}
}

func TestAdminConfigDoesNotShowTheDSNInItsError(t *testing.T) {
	_, err := AdminConfig("postgresql://admin:s3cret@db:notaport/elitea")
	require.ErrorIs(t, err, ErrUsage)
	require.NotContains(t, err.Error(), "s3cret")
}
