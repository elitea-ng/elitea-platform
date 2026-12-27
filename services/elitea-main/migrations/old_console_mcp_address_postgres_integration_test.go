package migrations_test

// Shared 0449: the sign-in requests and sessions issued for the console's MCP
// endpoint at its previous path end, with the reason of the setting that
// switches the endpoint off. Sessions of another resource are not touched, and
// a second run changes nothing.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// queryRowWith reads one row with arguments; queryRow takes none.
func queryRowWith(t *testing.T, pool *pgxpool.Pool, sql string, into any, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := pool.QueryRow(ctx, sql, args...).Scan(into); err != nil {
		t.Fatalf("query %q: %v", sql, err)
	}
}

const oldConsoleMCPMigration = "shared/0449_end_sessions_of_the_old_console_mcp_address.sql"

func TestOldConsoleMCPAddressEndsAndNothingElse(t *testing.T) {
	pool := newMigratedPool(t)
	insertSession := func(resource string) string {
		var id string
		queryRowWith(t, pool, `
INSERT INTO elitea_auth.native_sessions
    (user_id, client_id, device_name, platform, idle_timeout_seconds, resource, scopes)
VALUES (7, 'client-one', 'Agent', 'macos', 28800, $1, ARRAY['admin.read'])
RETURNING id::text`, &id, resource)
		return id
	}
	insertAuthorization := func(handle, resource string) int64 {
		var id int64
		queryRowWith(t, pool, `
INSERT INTO elitea_auth.native_authorizations
    (handle_hash, binder_hash, client_id, redirect_uri, code_challenge, state, device_name, platform,
     status, expires_at, resource, scopes)
VALUES (repeat($1, 64), repeat('b', 64), 'client-one', 'http://127.0.0.1/cb', repeat('c', 43), 's', 'Agent', 'macos',
        'pending', now() + interval '10 minutes', $2, ARRAY['admin.read'])
RETURNING id`, &id, handle, resource)
		return id
	}
	oldA := insertSession("https://one.example.test/mcp/admin")
	oldB := insertSession("http://other.example.test:8443/mcp/admin")
	kept := insertSession("https://one.example.test/mcp/console")
	other := insertSession("https://one.example.test/llm")
	oldPending := insertAuthorization("a", "https://one.example.test/mcp/admin")
	keptPending := insertAuthorization("d", "https://one.example.test/mcp/console")

	execMigrationFile(t, pool, oldConsoleMCPMigration)
	execMigrationFile(t, pool, oldConsoleMCPMigration)

	for _, id := range []string{oldA, oldB} {
		var reason string
		queryRowWith(t, pool, `SELECT coalesce(revoke_reason, '') FROM elitea_auth.native_sessions WHERE id = $1::uuid`, &reason, id)
		if reason != "setting_off" {
			t.Errorf("session %s of the old address: revoke_reason = %q, want setting_off", id, reason)
		}
	}
	for _, id := range []string{kept, other} {
		var live bool
		queryRowWith(t, pool, `SELECT revoked_at IS NULL FROM elitea_auth.native_sessions WHERE id = $1::uuid`, &live, id)
		if !live {
			t.Errorf("session %s of another resource was revoked", id)
		}
	}
	var ended, open bool
	queryRowWith(t, pool, `SELECT expires_at <= now() FROM elitea_auth.native_authorizations WHERE id = $1`, &ended, oldPending)
	queryRowWith(t, pool, `SELECT expires_at > now() FROM elitea_auth.native_authorizations WHERE id = $1`, &open, keptPending)
	if !ended || !open {
		t.Errorf("sign-in requests: the old one ended = %v, the new one open = %v; want both true", ended, open)
	}
}
