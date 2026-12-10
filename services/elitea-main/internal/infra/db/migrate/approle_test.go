package migrate

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func lookupOf(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) { v, ok := env[key]; return v, ok }
}

func TestAppRoleFromEnv(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		env     map[string]string
		want    string
		wantErr bool
	}{
		"neither set: one role":     {env: map[string]string{}, want: ""},
		"named":                     {env: map[string]string{AppRoleEnv: "elitea_app"}, want: "elitea_app"},
		"from the app DSN":          {env: map[string]string{AppDatabaseURLEnv: "postgres://elitea_app:pw@db:5432/elitea"}, want: "elitea_app"},
		"both and they agree":       {env: map[string]string{AppRoleEnv: "elitea_app", AppDatabaseURLEnv: "postgres://elitea_app:pw@db/elitea"}, want: "elitea_app"},
		"both and they disagree":    {env: map[string]string{AppRoleEnv: "other", AppDatabaseURLEnv: "postgres://elitea_app:pw@db/elitea"}, wantErr: true},
		"a DSN with no user":        {env: map[string]string{AppDatabaseURLEnv: "postgres://db/elitea"}, wantErr: true},
		"a keyword DSN is not read": {env: map[string]string{AppDatabaseURLEnv: "host=db user=elitea_app"}, wantErr: true},
		"a name that is not a role": {env: map[string]string{AppRoleEnv: "app; DROP"}, wantErr: true},
		"blank values: one role":    {env: map[string]string{AppRoleEnv: "  ", AppDatabaseURLEnv: ""}, want: ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := AppRoleFromEnv(lookupOf(tc.env))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("AppRoleFromEnv = %q; want an error", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("AppRoleFromEnv = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	_, err := AppRoleFromEnv(lookupOf(map[string]string{AppRoleEnv: "a", AppDatabaseURLEnv: "postgres://b:x@h/d"}))
	if !errors.Is(err, ErrAppRoleMismatch) {
		t.Fatalf("mismatch error = %v; want ErrAppRoleMismatch", err)
	}
}

func TestWithAppRoleSettingSetsTheRuntimeParameter(t *testing.T) {
	t.Parallel()
	config, err := pgxpool.ParseConfig("postgres://owner:pw@localhost/elitea")
	if err != nil {
		t.Fatal(err)
	}
	WithAppRoleSetting(config, "")
	if _, ok := config.ConnConfig.RuntimeParams[AppRoleSetting]; ok {
		t.Fatal("an empty role set the parameter")
	}
	WithAppRoleSetting(config, "elitea_app")
	if got := config.ConnConfig.RuntimeParams[AppRoleSetting]; got != "elitea_app" {
		t.Fatalf("%s = %q; want elitea_app", AppRoleSetting, got)
	}
}
