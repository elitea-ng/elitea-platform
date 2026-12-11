package migrate

import (
	"context"
	"errors"
	"testing"
)

func TestNarrowRolesFromEnv(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		env     map[string]string
		read    func(func(string) (string, bool)) (string, error)
		want    string
		wantErr error
		anyErr  bool
	}{
		"gateway unset":            {env: map[string]string{}, read: GatewayRoleFromEnv, want: ""},
		"gateway named":            {env: map[string]string{GatewayRoleEnv: "elitea_gateway"}, read: GatewayRoleFromEnv, want: "elitea_gateway"},
		"gateway from its DSN":     {env: map[string]string{GatewayDatabaseURLEnv: "postgres://elitea_gateway:pw@db/elitea"}, read: GatewayRoleFromEnv, want: "elitea_gateway"},
		"gateway disagree":         {env: map[string]string{GatewayRoleEnv: "a", GatewayDatabaseURLEnv: "postgres://b:pw@db/elitea"}, read: GatewayRoleFromEnv, wantErr: ErrNarrowRoleMismatch},
		"gateway keyword DSN":      {env: map[string]string{GatewayDatabaseURLEnv: "host=db user=g"}, read: GatewayRoleFromEnv, anyErr: true},
		"worker from its DSN":      {env: map[string]string{WorkerDatabaseURLEnv: "postgresql://elitea_worker:pw@db/agentstate"}, read: WorkerRoleFromEnv, want: "elitea_worker"},
		"worker not a role":        {env: map[string]string{WorkerRoleEnv: "w; DROP"}, read: WorkerRoleFromEnv, anyErr: true},
		"worker ignores gateway":   {env: map[string]string{GatewayRoleEnv: "elitea_gateway"}, read: WorkerRoleFromEnv, want: ""},
		"gateway ignores app role": {env: map[string]string{AppRoleEnv: "elitea_app"}, read: GatewayRoleFromEnv, want: ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.read(lookupOf(tc.env))
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v; want %v", err, tc.wantErr)
				}
			case tc.anyErr:
				if err == nil {
					t.Fatalf("got %q; want an error", got)
				}
			default:
				if err != nil || got != tc.want {
					t.Fatalf("got %q, %v; want %q", got, err, tc.want)
				}
			}
		})
	}
}

func TestGrantGatewayRoleRefusesTheAppRoleBeforeAnyQuery(t *testing.T) {
	t.Parallel()
	// A nil pool: the refusal must come before the database is touched.
	if _, err := GrantGatewayRole(context.Background(), nil, "elitea_app", "elitea_app"); !errors.Is(err, ErrGatewayRoleIsAppRole) {
		t.Fatalf("err = %v; want ErrGatewayRoleIsAppRole", err)
	}
	if n, err := GrantGatewayRole(context.Background(), nil, "", "elitea_app"); err != nil || n != 0 {
		t.Fatalf("no gateway role: %d, %v; want a no-op", n, err)
	}
	if n, err := GrantWorkerRole(context.Background(), nil, ""); err != nil || n != 0 {
		t.Fatalf("no worker role: %d, %v; want a no-op", n, err)
	}
}
