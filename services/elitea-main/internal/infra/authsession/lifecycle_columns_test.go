package authsession

// The lifecycle columns of a Form session row (shared 0340, ADR-0058 E10.3b,
// issue 3290): what the session lifecycle relay reads to record a Form
// sign-in, sign-out and expiry. The relay itself is tested in
// internal/auth/browsersession (lifecycle_postgres_integration_test.go).

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authstatetest"
)

type lifecycleRow struct {
	userID         *objectids.UserID
	createdAt      *time.Time
	endedAt        *time.Time
	endReason      *string
	startAuditedAt *time.Time
	endAuditedAt   *time.Time
	ref            int64
	expired        bool
}

func readLifecycleRow(t *testing.T, pool *pgxpool.Pool, id string) lifecycleRow {
	t.Helper()
	var row lifecycleRow
	if err := pool.QueryRow(context.Background(), `
		SELECT user_id, created_at, ended_at, end_reason, start_audited_at, end_audited_at, ref,
		       expires_at <= now()
		FROM elitea_auth.form_sessions WHERE id_hash = $1`, IDHash(id)).Scan(
		&row.userID, &row.createdAt, &row.endedAt, &row.endReason, &row.startAuditedAt, &row.endAuditedAt,
		&row.ref, &row.expired); err != nil {
		t.Fatalf("read the lifecycle columns of %q: %v", id, err)
	}
	return row
}

// A sign-in starts a session that names its person; a re-entry of the
// password keeps the sign-in time and the start mark; a sign-out stamps the
// end instead of deleting the row, and the row is absent to every read.
func TestPostgresStoreWritesTheFormSessionLifecycle(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	ids := []string{testSessionID(150), testSessionID(151), testSessionID(152)}
	store, pool := newTestStore(t, time.Hour, 5*time.Minute, sequenceGenerator(ids...))
	ctx := context.Background()

	preLogin, err := store.Create(ctx, incompleteState())
	if err != nil {
		t.Fatal(err)
	}
	if row := readLifecycleRow(t, pool, preLogin); row.userID != nil {
		t.Fatalf("a pre-login row names person %s", *row.userID)
	}

	signedIn, err := store.RotateAndReplace(ctx, preLogin, completedState(now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	started := readLifecycleRow(t, pool, signedIn)
	if started.userID == nil || *started.userID != objectids.UserIDFromTestNumber(42) || started.createdAt == nil ||
		started.startAuditedAt != nil || started.endedAt != nil {
		t.Fatalf("signed-in row = %+v, want person 42, a sign-in time, a start owed and no end", started)
	}

	// The relay records the start; then the person re-enters the password.
	authstatetest.Exec(t, pool,
		`UPDATE elitea_auth.form_sessions SET start_audited_at = now() WHERE id_hash = $1`, IDHash(signedIn))
	audited := readLifecycleRow(t, pool, signedIn)
	reentered, err := store.RotateAndReplace(ctx, signedIn, completedState(now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	kept := readLifecycleRow(t, pool, reentered)
	if kept.ref != started.ref || kept.createdAt == nil || !kept.createdAt.Equal(*started.createdAt) ||
		kept.startAuditedAt == nil || !kept.startAuditedAt.Equal(*audited.startAuditedAt) {
		t.Fatalf("re-entered row = %+v, want the same ref, sign-in time and start mark as %+v", kept, audited)
	}

	consumed, err := store.ConsumeForLogout(ctx, reentered)
	if err != nil {
		t.Fatal(err)
	}
	if consumed.UserID == nil || *consumed.UserID != objectids.UserIDFromTestNumber(42) {
		t.Fatalf("logout state = %+v", consumed)
	}
	ended := readLifecycleRow(t, pool, reentered)
	if ended.endedAt == nil || ended.endReason == nil || *ended.endReason != "logout" ||
		ended.endAuditedAt != nil || !ended.expired {
		t.Fatalf("signed-out row = %+v, want ended (logout), the end owed, and expired", ended)
	}
	if _, err := store.Read(ctx, reentered); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read after sign-out = %v, want %v", err, ErrNotFound)
	}
	if _, err := store.Rotate(ctx, reentered); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rotate after sign-out = %v, want %v", err, ErrNotFound)
	}
	// A second sign-out changes nothing: the first end wins.
	again, err := store.ConsumeForLogout(ctx, reentered)
	if err != nil || !isZeroState(again) {
		t.Fatalf("second logout = %+v, %v; want a zero-value success", again, err)
	}
	if err := store.Delete(ctx, reentered); err != nil {
		t.Fatal(err)
	}
	if after := readLifecycleRow(t, pool, reentered); !after.endedAt.Equal(*ended.endedAt) {
		t.Fatalf("a second sign-out moved the end from %s to %s", ended.endedAt, after.endedAt)
	}
}

// A pre-login row owes no event: its sign-out deletes it, as before.
func TestPostgresStoreDeletesAPreLoginRowOnSignOut(t *testing.T) {
	t.Parallel()

	store, pool := newTestStore(t, time.Hour, 5*time.Minute, fixedGenerator(testSessionID(153)))
	id, err := store.Create(context.Background(), incompleteState())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if exists(t, pool, id) {
		t.Fatal("the pre-login row is still there after its sign-out")
	}
}

// An authenticated session is never rotated into a session of nobody or of
// somebody else: its end would go unrecorded.
func TestPostgresStoreRefusesARotationThatChangesThePerson(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	store, _ := newTestStore(t, time.Hour, 5*time.Minute,
		sequenceGenerator(testSessionID(154), testSessionID(155)))
	id, err := store.Create(context.Background(), completedState(now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	other := completedState(now.Add(time.Hour))
	somebodyElse := objectids.UserIDFromTestNumber(43)
	other.UserID = &somebodyElse
	if _, err := store.RotateAndReplace(context.Background(), id, other); !errors.Is(err, ErrRotationConflict) {
		t.Fatalf("rotation to another person = %v, want %v", err, ErrRotationConflict)
	}
	if _, err := store.RotateAndReplace(context.Background(), id, incompleteState()); !errors.Is(err, ErrRotationConflict) {
		t.Fatalf("rotation to nobody = %v, want %v", err, ErrRotationConflict)
	}
	if state, err := store.Read(context.Background(), id); err != nil || state.UserID == nil || *state.UserID != objectids.UserIDFromTestNumber(42) {
		t.Fatalf("the session after the refused rotations = %+v, %v", state, err)
	}
}

// An expired row that still owes an event is not replaced by a new session
// drawing its identifier; once the relay recorded it, it is.
func TestPostgresStoreKeepsAnExpiredRowThatOwesAnEvent(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	colliding := testSessionID(156)
	store, pool := newTestStore(t, time.Hour, 5*time.Minute, fixedGenerator(colliding))
	id, err := store.Create(context.Background(), completedState(now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	expire(t, pool, id)
	if _, err := store.Create(context.Background(), completedState(now.Add(time.Hour))); !errors.Is(err, ErrIDCollision) {
		t.Fatalf("create over a row that owes its events = %v, want %v", err, ErrIDCollision)
	}
	markAudited(t, pool, id)
	replaced, err := store.Create(context.Background(), completedState(now.Add(time.Hour)))
	if err != nil || replaced != colliding {
		t.Fatalf("create over a recorded row = %q, %v", replaced, err)
	}
	row := readLifecycleRow(t, pool, replaced)
	if row.endedAt != nil || row.endReason != nil || row.startAuditedAt != nil || row.endAuditedAt != nil {
		t.Fatalf("the replacement inherited the dead session's lifecycle: %+v", row)
	}
}
