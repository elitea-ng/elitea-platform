package browsersession

// Issue 2962 against the migrated table: the session is stored by the hash
// of its identifier (shared 0368).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// rowHolds reports whether any column of any browser_sessions row, as text,
// contains value. It reads the whole row (row_to_json), so a column added
// later is covered too.
func rowHolds(ctx context.Context, t *testing.T, pool *pgxpool.Pool, value string) bool {
	t.Helper()
	var found bool
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM elitea_auth.browser_sessions AS s
		               WHERE strpos(row_to_json(s)::text, $1) > 0
		                  OR strpos(encode(s.id_hash, 'escape'), $1) > 0)`, value).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

// After a create the table holds no column equal to (or containing) the
// cookie value or the identifier; lookup, touch, revoke and revoke-by-user
// work against the hashed column.
func TestPostgresSessionIsStoredByHash(t *testing.T) {
	dial := &clock{now: time.Date(2026, time.December, 9, 9, 0, 0, 0, time.UTC)}
	pool := newBrowserSessionPool(t)
	store, err := NewPostgresStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(store, Policy{IdleTimeout: time.Hour, AbsoluteLifetime: 8 * time.Hour}, WithClock(dial.Now))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	value, err := manager.Create(ctx, NewSession{UserID: objectids.UserIDFromTestNumber(42), Email: "owner@example.test", Provider: ProviderOIDC})
	if err != nil {
		t.Fatal(err)
	}
	id, err := ParseCookieValue(value)
	if err != nil {
		t.Fatal(err)
	}
	if rowHolds(ctx, t, pool, id) || rowHolds(ctx, t, pool, value) {
		t.Fatal("the table holds the session identifier")
	}
	var stored []byte
	if err := pool.QueryRow(ctx, `SELECT id_hash FROM elitea_auth.browser_sessions WHERE user_id = '00000000-0000-0000-0000-000000000042'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, IDHash(id)) {
		t.Fatal("id_hash is not the SHA-256 of the identifier")
	}

	// Lookup and touch.
	session, err := manager.Validate(ctx, value)
	if err != nil || session.UserID != objectids.UserIDFromTestNumber(42) || session.ID != id {
		t.Fatalf("Validate = %+v, %v", session, err)
	}
	dial.advance(2 * TouchInterval)
	if _, err := manager.Validate(ctx, value); err != nil {
		t.Fatalf("Validate after a while: %v", err)
	}
	var lastSeen time.Time
	if err := pool.QueryRow(ctx, `SELECT last_seen_at FROM elitea_auth.browser_sessions WHERE id_hash = $1`, IDHash(id)).Scan(&lastSeen); err != nil {
		t.Fatal(err)
	}
	if !lastSeen.Equal(dial.Now()) {
		t.Fatalf("last_seen_at = %s, want the touch at %s", lastSeen, dial.Now())
	}
	// Another identifier, even one that differs in one character, finds nothing.
	other := CookieValue(strings.Repeat("A", len(id)))
	if _, err := manager.Validate(ctx, other); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown identifier = %v, want ErrNotFound", err)
	}

	// Revoke one session.
	if err := manager.Revoke(ctx, value); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Validate(ctx, value); !errors.Is(err, ErrRevoked) {
		t.Fatalf("after logout = %v, want ErrRevoked", err)
	}

	// Revoke every session of a person (logout-everywhere, admin revocation).
	first, err := manager.Create(ctx, NewSession{UserID: objectids.UserIDFromTestNumber(43), Provider: ProviderSAML})
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.Create(ctx, NewSession{UserID: objectids.UserIDFromTestNumber(43), Provider: ProviderOIDC})
	if err != nil {
		t.Fatal(err)
	}
	survivor, err := manager.Create(ctx, NewSession{UserID: objectids.UserIDFromTestNumber(44), Provider: ProviderOIDC})
	if err != nil {
		t.Fatal(err)
	}
	if revoked, err := manager.RevokeUser(ctx, objectids.UserIDFromTestNumber(43)); err != nil || revoked != 2 {
		t.Fatalf("RevokeUser = %d, %v; want 2", revoked, err)
	}
	for _, gone := range []string{first, second} {
		if _, err := manager.Validate(ctx, gone); !errors.Is(err, ErrRevoked) {
			t.Fatalf("a session of the revoked person = %v, want ErrRevoked", err)
		}
	}
	if _, err := manager.Validate(ctx, survivor); err != nil {
		t.Fatalf("another person's session = %v, want it live", err)
	}
}

// A replica of the previous release writes the plaintext identifier into id
// during a rolling upgrade. The trigger stores its hash instead, so the
// current release finds the session and the table still holds no identifier.
func TestPostgresAPreviousReleaseInsertIsHashed(t *testing.T) {
	pool := newBrowserSessionPool(t)
	store, err := NewPostgresStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id := mustID(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, expires_at, idle_timeout_seconds)
		VALUES ($1, '00000000-0000-0000-0000-000000000007', 'oidc', now() + interval '1 hour', 0)`, id); err != nil {
		t.Fatal(err)
	}
	if rowHolds(ctx, t, pool, id) {
		t.Fatal("the previous release's insert stored the identifier")
	}
	if session, err := store.Get(ctx, id); err != nil || session.UserID != objectids.UserIDFromTestNumber(7) {
		t.Fatalf("Get = %+v, %v", session, err)
	}
	// The previous release reads, touches, steps up and revokes by the
	// plaintext id. After 0368 no row has it, so each of those statements
	// finds nothing: an old pod cannot read back the session it just wrote
	// (the upgrade note's "sign-in through an old pod fails until the
	// rollout completes").
	for _, statement := range []string{
		`UPDATE elitea_auth.browser_sessions SET id = $1 || 'x' WHERE id = $1`,
		`UPDATE elitea_auth.browser_sessions SET last_seen_at = now() WHERE id = $1`,
		`UPDATE elitea_auth.browser_sessions SET revoked_at = now() WHERE id = $1`,
	} {
		tag, err := pool.Exec(ctx, statement, id)
		if err != nil {
			t.Fatal(err)
		}
		if tag.RowsAffected() != 0 {
			t.Fatalf("%s: %d rows, want 0: the plaintext id is stored", statement, tag.RowsAffected())
		}
	}
	// A write that does reach the row and changes id (the trigger's UPDATE
	// branch) is hashed, not stored.
	renewed := mustID(t)
	if _, err := pool.Exec(ctx, `UPDATE elitea_auth.browser_sessions SET id = $2 WHERE id_hash = $1`, IDHash(id), renewed); err != nil {
		t.Fatal(err)
	}
	if rowHolds(ctx, t, pool, renewed) {
		t.Fatal("an update of id stored the identifier")
	}
	if _, err := store.Get(ctx, renewed); err != nil {
		t.Fatalf("the renewed identifier = %v, want the session", err)
	}
	if _, err := store.Get(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the replaced identifier = %v, want ErrNotFound", err)
	}
}

// Rows created before shared 0368 remain valid after it: the backfill hashes
// each identifier, so the cookie a person already holds still signs them in,
// and the plaintext is gone from the table.
func TestPostgresSessionsFromBeforeTheMigrationStayValid(t *testing.T) {
	pool := newBrowserSessionPoolBefore(t, "0368_browser_session_id_hash.sql")
	ctx := context.Background()
	live, revoked := mustID(t), mustID(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, expires_at, idle_timeout_seconds, revoked_at)
		VALUES ($1, '00000000-0000-0000-0000-000000000007', 'oidc', now() + interval '1 day', 0, NULL),
		       ($2, '00000000-0000-0000-0000-000000000008', 'saml', now() + interval '1 day', 0, now())`, live, revoked); err != nil {
		t.Fatal(err)
	}
	var refBefore int64
	if err := pool.QueryRow(ctx, `SELECT ref FROM elitea_auth.browser_sessions WHERE id = $1`, live).Scan(&refBefore); err != nil {
		t.Fatal(err)
	}

	if err := migrate.New(pool, migrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if rowHolds(ctx, t, pool, live) || rowHolds(ctx, t, pool, revoked) {
		t.Fatal("the backfill left an identifier in the table")
	}
	store, err := NewPostgresStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(store, Policy{AbsoluteLifetime: 48 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	session, err := manager.Validate(ctx, CookieValue(live))
	if err != nil || session.UserID != objectids.UserIDFromTestNumber(7) || session.Ref != refBefore {
		t.Fatalf("a pre-upgrade cookie = %+v, %v; want the same session (ref %d)", session, err, refBefore)
	}
	if _, err := manager.Validate(ctx, CookieValue(revoked)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("a pre-upgrade revoked session = %v, want ErrRevoked", err)
	}
	// The migration is idempotent: a second run changes no row.
	statements, err := fs.ReadFile(migrations.Files, "shared/0368_browser_session_id_hash.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(statements)); err != nil {
		t.Fatalf("re-run 0368: %v", err)
	}
	if _, err := manager.Validate(ctx, CookieValue(live)); err != nil {
		t.Fatalf("after a re-run: %v", err)
	}
}

// newBrowserSessionPoolBefore is newBrowserSessionPool with the shared
// corpus stopped just before the file first.
func newBrowserSessionPoolBefore(t *testing.T, first string) *pgxpool.Pool {
	t.Helper()
	return newBrowserSessionPoolWith(t, corpusBefore{FS: migrations.Files, first: first})
}

// corpusBefore hides one shared migration and every shared file after it.
type corpusBefore struct {
	fs.FS
	first string
}

func (c corpusBefore) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(c.FS, name)
	if err != nil || name != "shared" {
		return entries, err
	}
	kept := entries[:0:0]
	for _, entry := range entries {
		if entry.Name() < c.first {
			kept = append(kept, entry)
		}
	}
	if len(kept) == len(entries) {
		return nil, fmt.Errorf("corpusBefore: %s is not in the corpus", c.first)
	}
	return kept, nil
}

// rollbackSQL is the rollback the upgrade note for issue 2962 prints
// (docs/upgrading/2026-12-10-2962-hashed-browser-sessions.md). It returns the
// table to what the previous release writes: no trigger, no id default, and
// an id_hash the previous release can leave NULL.
const rollbackSQL = `
DROP TRIGGER IF EXISTS browser_session_hash_id ON elitea_auth.browser_sessions;
ALTER TABLE elitea_auth.browser_sessions ALTER COLUMN id DROP DEFAULT;
ALTER TABLE elitea_auth.browser_sessions ALTER COLUMN id_hash DROP NOT NULL;`

// After the rollback SQL, the previous release works on its own terms: its
// insert keeps the plaintext id and reads it back, and a session from before
// the rollback matches no cookie it reads (everyone signs in again).
func TestTheRollbackSQLGivesThePreviousReleaseItsTable(t *testing.T) {
	pool := newBrowserSessionPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, expires_at, idle_timeout_seconds)
		VALUES ($1, '00000000-0000-0000-0000-000000000007', 'oidc', now() + interval '1 hour', 0)`, mustID(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, rollbackSQL); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	id := mustID(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, expires_at, idle_timeout_seconds)
		VALUES ($1, '00000000-0000-0000-0000-000000000008', 'oidc', now() + interval '1 hour', 0)`, id); err != nil {
		t.Fatalf("a previous-release insert after the rollback: %v", err)
	}
	var userID objectids.UserID
	if err := pool.QueryRow(ctx, `SELECT user_id FROM elitea_auth.browser_sessions WHERE id = $1`, id).Scan(&userID); err != nil || userID != objectids.UserIDFromTestNumber(8) {
		t.Fatalf("the previous release reads its own row = %s, %v", userID, err)
	}
	var stale int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_auth.browser_sessions WHERE user_id = '00000000-0000-0000-0000-000000000007' AND id_hash IS NOT NULL`).Scan(&stale); err != nil || stale != 1 {
		t.Fatalf("the hashed row from before the rollback = %d, %v; want it kept and unreadable by id", stale, err)
	}

	// Upgrading again: the note says to run 0368 by hand (the ledger records
	// it as applied). It hashes the previous release's row, and the session
	// that row names signs in on this release.
	statements, err := fs.ReadFile(migrations.Files, "shared/0368_browser_session_id_hash.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(statements)); err != nil {
		t.Fatalf("re-run 0368 after the rollback: %v", err)
	}
	if rowHolds(ctx, t, pool, id) {
		t.Fatal("the re-run left the previous release's identifier in the table")
	}
	store, err := NewPostgresStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	if session, err := store.Get(ctx, id); err != nil || session.UserID != objectids.UserIDFromTestNumber(8) {
		t.Fatalf("after the re-run = %+v, %v; want the previous release's session", session, err)
	}
}
