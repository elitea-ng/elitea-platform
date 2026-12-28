package authsession

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	sessionstate "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/session"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authstatetest"
)

func TestNotFoundErrorUsesStorageNeutralSessionContract(t *testing.T) {
	t.Parallel()

	if ErrNotFound != sessionstate.ErrNotFound {
		t.Fatalf("ErrNotFound = %v, want storage-neutral %v", ErrNotFound, sessionstate.ErrNotFound)
	}
}

func TestRandomSessionIDIsCanonicalAndUnique(t *testing.T) {
	t.Parallel()

	seen := make(map[string]struct{}, 64)
	for range 64 {
		id, err := randomSessionID()
		if err != nil {
			t.Fatal(err)
		}
		if !validSessionID(id) {
			t.Fatalf("generated ID %q is not a canonical 256-bit value", id)
		}
		if _, duplicate := seen[id]; duplicate {
			t.Fatalf("duplicate random session ID %q", id)
		}
		seen[id] = struct{}{}
	}
}

func TestNewPostgresStoreRejectsIncompleteConfiguration(t *testing.T) {
	t.Parallel()

	pool := authstatetest.ClosedPool(t)
	for name, test := range map[string]struct {
		pool   *pgxpool.Pool
		config Config
		gen    idGenerator
	}{
		"nil pool":                {nil, Config{TTL: time.Hour, PreLoginTTL: time.Minute}, randomSessionID},
		"nil generator":           {pool, Config{TTL: time.Hour, PreLoginTTL: time.Minute}, nil},
		"zero lifetime":           {pool, Config{PreLoginTTL: time.Minute}, randomSessionID},
		"zero pre-login lifetime": {pool, Config{TTL: time.Hour}, randomSessionID},
		"pre-login above full":    {pool, Config{TTL: time.Minute, PreLoginTTL: time.Hour}, randomSessionID},
	} {
		if _, err := newPostgresStore(test.pool, test.config, test.gen); !errors.Is(err, ErrInvalidConfiguration) {
			t.Fatalf("%s: error = %v, want %v", name, err, ErrInvalidConfiguration)
		}
	}
}

func TestPostgresStoreCreateReadKeepsSensitiveStateOutOfOpaqueID(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 19, 12, 0, 0, 0, time.UTC)
	opaqueID := testSessionID(1)
	store, pool := newTestStore(t, 30*time.Minute, 5*time.Minute, fixedGenerator(opaqueID))
	state := completedState(now.Add(20 * time.Minute))

	id, err := store.Create(context.Background(), state)
	if err != nil {
		t.Fatal(err)
	}
	if id != opaqueID || !validSessionID(id) {
		t.Fatalf("session ID = %q, want generated opaque ID %q", id, opaqueID)
	}
	for _, sensitive := range []string{"subject-42", "provider-session-secret", "42", "oidc"} {
		if strings.Contains(id, sensitive) {
			t.Fatalf("session ID contains sensitive state %q", sensitive)
		}
	}
	if count := rowCount(t, pool); count != 1 {
		t.Fatalf("rows = %d, want 1", count)
	}

	got, err := store.Read(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.SchemaVersion != sessionstate.CurrentSchemaVersion || !got.Done || got.UserID == nil || *got.UserID != objectids.UserIDFromTestNumber(42) {
		t.Fatalf("read state = %+v", got)
	}
	if string(got.ProviderAttributes) != string(state.ProviderAttributes) {
		t.Fatalf("provider state changed: %+v", got)
	}
	if ttl := remainingLifetime(t, pool, id); ttl <= 29*time.Minute || ttl > 30*time.Minute {
		t.Fatalf("lifetime = %s, want the full server-session lifetime", ttl)
	}
}

// A login begin creates an unauthenticated session. It lives PreLoginTTL,
// not the cookie lifetime: it is useful only for the one five-minute login
// transaction bound to it.
// The cookie's session ID is a bearer credential and PostgreSQL is backed up:
// no row may hold it, in any column or inside the record. Each row is keyed on
// the hex SHA-256 of the ID, which the database computes identically.
func TestPostgresStoreRowsNeverHoldTheRawSessionID(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 19, 12, 0, 0, 0, time.UTC)
	issued := []string{testSessionID(40), testSessionID(41), testSessionID(42)}
	store, pool := newTestStore(t, time.Hour, 5*time.Minute, sequenceGenerator(issued...))
	created, err := store.Create(context.Background(), incompleteState())
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := store.Rotate(context.Background(), created)
	if err != nil {
		t.Fatal(err)
	}
	authenticated, err := store.RotateAndReplace(context.Background(), rotated, completedState(now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if authenticated != issued[2] {
		t.Fatalf("final ID = %q, want %q", authenticated, issued[2])
	}

	rows, err := pool.Query(context.Background(), `
		SELECT id_hash, convert_from(record, 'UTF8'), t::text,
		       id_hash = encode(sha256(convert_to($1, 'UTF8')), 'hex')
		FROM elitea_auth.form_sessions AS t`, authenticated)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var idHash, record, whole string
		var matchesDatabaseHash bool
		if err := rows.Scan(&idHash, &record, &whole, &matchesDatabaseHash); err != nil {
			t.Fatal(err)
		}
		count++
		if idHash != IDHash(authenticated) || !matchesDatabaseHash {
			t.Fatalf("row key = %q, want the SHA-256 of the live ID %q", idHash, IDHash(authenticated))
		}
		for _, id := range issued {
			for _, text := range []string{idHash, record, whole} {
				if strings.Contains(text, id) {
					t.Fatalf("a stored row contains the raw session ID %q", id)
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rows = %d, want only the authenticated session", count)
	}

	// The table itself refuses a raw ID as a key.
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO elitea_auth.form_sessions (id_hash, record, expires_at) VALUES ($1, '{}', now() + interval '1 hour')`,
		testSessionID(43)); err == nil {
		t.Fatal("the table stored a raw session ID as a row key")
	}
}

func TestPostgresStoreGivesAPreLoginSessionThePreLoginLifetime(t *testing.T) {
	t.Parallel()

	store, pool := newTestStore(t, 24*time.Hour, 5*time.Minute, fixedGenerator(testSessionID(3)))
	id, err := store.Create(context.Background(), incompleteState())
	if err != nil {
		t.Fatal(err)
	}
	if ttl := remainingLifetime(t, pool, id); ttl <= 4*time.Minute || ttl > 5*time.Minute {
		t.Fatalf("pre-login lifetime = %s, want five minutes", ttl)
	}
}

func TestPostgresStoreKeepsServerLifetimeIndependentFromAuthExpiration(t *testing.T) {
	t.Parallel()

	t.Run("expired row", func(t *testing.T) {
		t.Parallel()
		store, pool := newTestStore(t, time.Hour, 5*time.Minute, fixedGenerator(testSessionID(1)))
		id, err := store.Create(context.Background(), incompleteState())
		if err != nil {
			t.Fatal(err)
		}
		expire(t, pool, id)
		if _, err := store.Read(context.Background(), id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("read error = %v, want %v", err, ErrNotFound)
		}
	})

	t.Run("expired auth context remains available to authorization and logout", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, time.July, 19, 12, 0, 0, 0, time.UTC)
		store, pool := newTestStore(t, 30*time.Minute, 5*time.Minute, fixedGenerator(testSessionID(2)))
		state := completedState(now.Add(-time.Minute))
		id, err := store.Create(context.Background(), state)
		if err != nil {
			t.Fatal(err)
		}
		got, err := store.Read(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Expiration == nil || !got.Expiration.Equal(*state.Expiration) {
			t.Fatalf("auth expiration changed: got %v, want %v", got.Expiration, state.Expiration)
		}
		if ttl := remainingLifetime(t, pool, id); ttl <= 29*time.Minute || ttl > 30*time.Minute {
			t.Fatalf("lifetime = %s, want the full server-session lifetime", ttl)
		}
	})
}

func TestPostgresStoreRotateAndReplaceCommitsAuthenticatedStateAtomically(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 19, 12, 0, 0, 0, time.UTC)
	oldID := testSessionID(12)
	newID := testSessionID(13)
	store, pool := newTestStore(t, 30*time.Minute, 5*time.Minute, sequenceGenerator(oldID, newID))
	createdID, err := store.Create(context.Background(), incompleteState())
	if err != nil {
		t.Fatal(err)
	}
	// Three of the five pre-login minutes are gone.
	authstatetest.Exec(t, pool,
		`UPDATE elitea_auth.form_sessions SET expires_at = now() + interval '2 minutes' WHERE id_hash = encode(sha256(convert_to($1, 'UTF8')), 'hex')`, createdID)

	rotatedID, err := store.RotateAndReplace(context.Background(), createdID, completedState(now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if rotatedID != newID {
		t.Fatalf("rotated ID = %q, want %q", rotatedID, newID)
	}
	if _, err := store.Read(context.Background(), createdID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old ID read error = %v, want %v", err, ErrNotFound)
	}
	got, err := store.Read(context.Background(), rotatedID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Done || got.UserID == nil || *got.UserID != objectids.UserIDFromTestNumber(42) {
		t.Fatalf("replacement state = %+v", got)
	}
	if ttl := remainingLifetime(t, pool, rotatedID); ttl <= 29*time.Minute || ttl > 30*time.Minute {
		t.Fatalf("replacement lifetime = %s, want the full server-session lifetime", ttl)
	}
}

// authenticated_at (shared 0264, ADR-0059 R1.10b) travels beside the record:
// Create and RotateAndReplace write the given time, Rotate keeps the old
// row's, NULL reads back as unknown, and the record bytes never carry it (the
// previous release refuses an unknown member and deletes the record).
func TestPostgresStoreKeepsTheAuthenticationTimeBesideTheRecord(t *testing.T) {
	t.Parallel()

	signedIn := time.Date(2026, time.November, 23, 9, 0, 0, 0, time.UTC)
	reentered := signedIn.Add(40 * time.Minute)
	ids := []string{testSessionID(40), testSessionID(41), testSessionID(42), testSessionID(43)}
	store, pool := newTestStore(t, time.Hour, 5*time.Minute, sequenceGenerator(ids...))

	unknownID, err := store.Create(context.Background(), completedState(signedIn.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.Read(context.Background(), unknownID); err != nil || got.AuthenticatedAt != nil {
		t.Fatalf("a row without a time: %+v, %v; want an unknown time", got.AuthenticatedAt, err)
	}

	state := completedState(signedIn.Add(time.Hour))
	state.AuthenticatedAt = &signedIn
	createdID, err := store.Create(context.Background(), state)
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.Read(context.Background(), createdID)
	if err != nil || got.AuthenticatedAt == nil || !got.AuthenticatedAt.Equal(signedIn) {
		t.Fatalf("created: %+v, %v; want %s", got.AuthenticatedAt, err, signedIn)
	}
	var record []byte
	if err := pool.QueryRow(context.Background(),
		`SELECT record FROM elitea_auth.form_sessions WHERE id_hash = $1`, IDHash(createdID)).Scan(&record); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(record), "authenticated") {
		t.Fatalf("the record carries the authentication time: %s", record)
	}

	replacement := got
	replacement.AuthenticatedAt = &reentered
	replacedID, err := store.RotateAndReplace(context.Background(), createdID, replacement)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.Read(context.Background(), replacedID); err != nil || !got.AuthenticatedAt.Equal(reentered) {
		t.Fatalf("replaced: %+v, %v; want %s", got.AuthenticatedAt, err, reentered)
	}

	rotatedID, err := store.Rotate(context.Background(), replacedID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.Read(context.Background(), rotatedID); err != nil || !got.AuthenticatedAt.Equal(reentered) {
		t.Fatalf("rotated: %+v, %v; want the kept %s", got.AuthenticatedAt, err, reentered)
	}
}

// Every Form session carries a stable, non-zero reference (shared 0266,
// ADR-0059 R1.2a), drawn from the browser_sessions.ref sequence so the two
// kinds of row never share a number. A rotation is the same session under a
// fresh identifier and keeps it (runs and elevations name it); a new session
// that reuses an expired row's identifier gets a new one; the record never
// holds it.
func TestPostgresStoreGivesEveryRowAReference(t *testing.T) {
	t.Parallel()

	ids := []string{testSessionID(50), testSessionID(51), testSessionID(52), testSessionID(53), testSessionID(53)}
	store, pool := newTestStore(t, time.Hour, 5*time.Minute, sequenceGenerator(ids...))
	first, err := store.Create(context.Background(), completedState(time.Now().Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Create(context.Background(), completedState(time.Now().Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	a, err := store.Read(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.Read(context.Background(), second)
	if err != nil {
		t.Fatal(err)
	}
	if a.Ref <= 0 || b.Ref <= 0 || a.Ref == b.Ref {
		t.Fatalf("references %d and %d, want two distinct positive values", a.Ref, b.Ref)
	}
	if again, err := store.Read(context.Background(), first); err != nil || again.Ref != a.Ref {
		t.Fatalf("a second read answered %d, %v; want the stable %d", again.Ref, err, a.Ref)
	}
	rotated, err := store.Rotate(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.Read(context.Background(), rotated); err != nil || got.Ref != a.Ref {
		t.Fatalf("the rotated session answered %d, %v; want its kept reference %d", got.Ref, err, a.Ref)
	}
	replaced, err := store.RotateAndReplace(context.Background(), rotated, completedState(time.Now().Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.Read(context.Background(), replaced); err != nil || got.Ref != a.Ref {
		t.Fatalf("the re-entered session answered %d, %v; want its kept reference %d", got.Ref, err, a.Ref)
	}
	// An expired row is replaced by the next session drawing its identifier;
	// that is a different session and must not inherit the dead one's number.
	// The lifecycle relay has recorded the dead session's start and end
	// (shared 0340), so it owes nothing and may be replaced.
	expire(t, pool, replaced)
	markAudited(t, pool, replaced)
	reused, err := store.Create(context.Background(), completedState(time.Now().Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if reused != replaced {
		t.Fatalf("the generator gave %q, want the expired %q", reused, replaced)
	}
	if got, err := store.Read(context.Background(), reused); err != nil || got.Ref <= 0 || got.Ref == a.Ref {
		t.Fatalf("a new session on an expired row answered %d, %v; want a new reference", got.Ref, err)
	}
	var sequence, expression string
	if err := pool.QueryRow(context.Background(), `
		SELECT pg_get_serial_sequence('elitea_auth.browser_sessions', 'ref'), pg_get_expr(d.adbin, d.adrelid)
		FROM pg_attrdef AS d
		JOIN pg_attribute AS a ON a.attrelid = d.adrelid AND a.attnum = d.adnum
		WHERE d.adrelid = 'elitea_auth.form_sessions'::regclass AND a.attname = 'ref'`).Scan(&sequence, &expression); err != nil {
		t.Fatalf("read the ref default: %v", err)
	}
	if !strings.Contains(expression, "nextval('"+sequence+"'") {
		t.Fatalf("form_sessions.ref defaults to %s, want the browser_sessions.ref sequence %s", expression, sequence)
	}
	var record []byte
	if err := pool.QueryRow(context.Background(),
		`SELECT record FROM elitea_auth.form_sessions WHERE id_hash = $1`, IDHash(second)).Scan(&record); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(record), `"ref"`) {
		t.Fatalf("the record carries the reference: %s", record)
	}
}

func TestPostgresStoreRotateAndReplaceRejectsInvalidStateBeforeMutation(t *testing.T) {
	t.Parallel()

	oldID := testSessionID(14)
	newID := testSessionID(15)
	store, pool := newTestStore(t, time.Hour, 5*time.Minute, sequenceGenerator(oldID, newID))
	createdID, err := store.Create(context.Background(), incompleteState())
	if err != nil {
		t.Fatal(err)
	}
	invalid := incompleteState()
	invalid.SchemaVersion = sessionstate.CurrentSchemaVersion + 1

	if _, err := store.RotateAndReplace(context.Background(), createdID, invalid); !errors.Is(err, sessionstate.ErrInvalidState) {
		t.Fatalf("rotate-and-replace error = %v, want %v", err, sessionstate.ErrInvalidState)
	}
	if !exists(t, pool, createdID) || exists(t, pool, newID) {
		t.Fatal("invalid replacement mutated the table")
	}
}

func TestPostgresStoreRotateInvalidatesOldIDAndPreservesRemainingLifetime(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 19, 12, 0, 0, 0, time.UTC)
	oldID := testSessionID(10)
	newID := testSessionID(11)
	store, pool := newTestStore(t, 30*time.Minute, 5*time.Minute, sequenceGenerator(oldID, newID))
	createdID, err := store.Create(context.Background(), completedState(now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	authstatetest.Exec(t, pool,
		`UPDATE elitea_auth.form_sessions SET expires_at = now() + interval '23 minutes' WHERE id_hash = encode(sha256(convert_to($1, 'UTF8')), 'hex')`, createdID)
	before := expiresAt(t, pool, createdID)

	rotatedID, err := store.Rotate(context.Background(), createdID)
	if err != nil {
		t.Fatal(err)
	}
	if rotatedID != newID || rotatedID == createdID {
		t.Fatalf("rotated ID = %q, old = %q", rotatedID, createdID)
	}
	if _, err := store.Read(context.Background(), createdID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old ID read error = %v, want %v", err, ErrNotFound)
	}
	if _, err := store.Read(context.Background(), rotatedID); err != nil {
		t.Fatalf("new ID read: %v", err)
	}
	if after := expiresAt(t, pool, rotatedID); !after.Equal(before) {
		t.Fatalf("rotated expiry = %s, want the remaining %s", after, before)
	}
}

func TestPostgresStoreRotationRetriesCollisionWithoutExposingOldID(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 19, 12, 0, 0, 0, time.UTC)
	oldID := testSessionID(20)
	collidingID := testSessionID(21)
	newID := testSessionID(22)
	store, pool := newTestStore(t, 30*time.Minute, 5*time.Minute, sequenceGenerator(oldID, collidingID, newID))
	createdID, err := store.Create(context.Background(), completedState(now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	insertRaw(t, pool, collidingID, []byte("unrelated"), time.Hour)

	rotatedID, err := store.Rotate(context.Background(), createdID)
	if err != nil {
		t.Fatal(err)
	}
	if rotatedID != newID {
		t.Fatalf("rotated ID = %q, want %q", rotatedID, newID)
	}
	if record := rawRecord(t, pool, collidingID); string(record) != "unrelated" {
		t.Fatalf("colliding record = %q", record)
	}
	if exists(t, pool, oldID) {
		t.Fatal("old ID remains valid after successful rotation")
	}
}

func TestPostgresStoreCreateCollisionsAreBoundedAndExpiredRowsAreReused(t *testing.T) {
	t.Parallel()

	collidingID := testSessionID(30)
	store, pool := newTestStore(t, time.Hour, 5*time.Minute, fixedGenerator(collidingID))
	insertRaw(t, pool, collidingID, []byte("existing"), time.Hour)

	if _, err := store.Create(context.Background(), incompleteState()); !errors.Is(err, ErrIDCollision) {
		t.Fatalf("create error = %v, want %v", err, ErrIDCollision)
	}
	if record := rawRecord(t, pool, collidingID); string(record) != "existing" {
		t.Fatalf("colliding value = %q", record)
	}

	// An expired row is absent, as an expired Redis key was: the ID is free.
	expire(t, pool, collidingID)
	id, err := store.Create(context.Background(), incompleteState())
	if err != nil || id != collidingID {
		t.Fatalf("create over an expired row = %q, %v", id, err)
	}
	if _, err := store.Read(context.Background(), id); err != nil {
		t.Fatalf("read the replacement: %v", err)
	}
}

func TestPostgresStoreRejectsMalformedAndUnknownRecords(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 19, 12, 0, 0, 0, time.UTC)
	store, pool := newTestStore(t, time.Hour, 5*time.Minute, fixedGenerator(testSessionID(40)))

	unknownVersion := completedState(now.Add(time.Hour))
	unknownVersion.SchemaVersion++
	unknownVersionRecord, err := json.Marshal(unknownVersion)
	if err != nil {
		t.Fatal(err)
	}
	validRecord, err := json.Marshal(completedState(now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	unknownFieldRecord := append(append([]byte(nil), validRecord[:len(validRecord)-1]...), []byte(`,"unknown":true}`)...)
	oversizedAttributes := completedState(now.Add(time.Hour))
	oversizedAttributes.ProviderAttributes = json.RawMessage(
		`{"value":"` + strings.Repeat("x", sessionstate.MaxProviderAttributesBytes) + `"}`,
	)
	oversizedAttributesRecord, err := json.Marshal(oversizedAttributes)
	if err != nil {
		t.Fatal(err)
	}

	for index, test := range []struct {
		name   string
		record []byte
	}{
		{name: "malformed JSON", record: []byte("{")},
		{name: "unknown schema", record: unknownVersionRecord},
		{name: "unknown field", record: unknownFieldRecord},
		{name: "trailing data", record: append(append([]byte(nil), validRecord...), []byte(" {}")...)},
		{name: "oversized provider attributes", record: oversizedAttributesRecord},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := testSessionID(byte(50 + index))
			insertRaw(t, pool, id, test.record, time.Hour)
			if _, err := store.Read(context.Background(), id); !errors.Is(err, sessionstate.ErrInvalidState) {
				t.Fatalf("read error = %v, want %v", err, sessionstate.ErrInvalidState)
			}
			if exists(t, pool, id) {
				t.Fatal("invalid stored session was not removed")
			}
		})
	}

	t.Run("the table refuses an oversized or empty record", func(t *testing.T) {
		for _, record := range [][]byte{[]byte(strings.Repeat("x", MaxRecordBytes+1)), {}} {
			_, err := pool.Exec(context.Background(),
				`INSERT INTO elitea_auth.form_sessions (id_hash, record, expires_at) VALUES (encode(sha256(convert_to($1, 'UTF8')), 'hex'), $2, now() + interval '1 hour')`,
				testSessionID(69), record)
			if err == nil {
				t.Fatalf("a %d-byte record was stored", len(record))
			}
		}
	})
}

func TestPostgresStoreDeleteIsIdempotentLogoutPrimitive(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 19, 12, 0, 0, 0, time.UTC)
	store, _ := newTestStore(t, time.Hour, 5*time.Minute, fixedGenerator(testSessionID(70)))
	id, err := store.Create(context.Background(), completedState(now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(context.Background(), id); err != nil {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := store.Read(context.Background(), id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read error = %v, want %v", err, ErrNotFound)
	}
}

func TestPostgresStoreConsumeForLogoutLinearizesAgainstRotation(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 20, 12, 0, 0, 0, time.UTC)
	t.Run("logout first fences rotation", func(t *testing.T) {
		t.Parallel()
		store, _ := newTestStore(t, time.Hour, 5*time.Minute, sequenceGenerator(testSessionID(71), testSessionID(72)))
		createdID, err := store.Create(context.Background(), completedState(now.Add(time.Hour)))
		if err != nil {
			t.Fatal(err)
		}
		consumed, err := store.ConsumeForLogout(context.Background(), createdID)
		if err != nil {
			t.Fatal(err)
		}
		if !consumed.Done || consumed.UserID == nil || *consumed.UserID != objectids.UserIDFromTestNumber(42) {
			t.Fatalf("consumed state = %+v", consumed)
		}
		if _, err := store.RotateAndReplace(context.Background(), createdID, completedState(now.Add(2*time.Hour))); !errors.Is(err, ErrNotFound) {
			t.Fatalf("rotation error = %v, want %v", err, ErrNotFound)
		}
	})

	t.Run("rotation first leaves new ID outside stale logout", func(t *testing.T) {
		t.Parallel()
		store, _ := newTestStore(t, time.Hour, 5*time.Minute, sequenceGenerator(testSessionID(73), testSessionID(74)))
		createdID, err := store.Create(context.Background(), completedState(now.Add(time.Hour)))
		if err != nil {
			t.Fatal(err)
		}
		rotatedID, err := store.RotateAndReplace(context.Background(), createdID, completedState(now.Add(2*time.Hour)))
		if err != nil {
			t.Fatal(err)
		}
		consumed, err := store.ConsumeForLogout(context.Background(), createdID)
		if err != nil {
			t.Fatal(err)
		}
		if !isZeroState(consumed) {
			t.Fatalf("stale logout state = %+v, want zero", consumed)
		}
		if _, err := store.Read(context.Background(), rotatedID); err != nil {
			t.Fatalf("rotated session was revoked by stale logout: %v", err)
		}
	})
}

// The row lock is the linearization point. Logout and rotation race on one
// ID, many times, on separate connections; exactly one of them wins each round.
func TestPostgresStoreConcurrentLogoutAndRotationHaveOneLinearizedWinner(t *testing.T) {
	t.Parallel()

	type logoutResult struct {
		state sessionstate.State
		err   error
	}
	type rotationResult struct {
		id  string
		err error
	}
	now := time.Date(2026, time.July, 20, 12, 0, 0, 0, time.UTC)
	pool := authstatetest.Pool(t, 8)
	for round := range 32 {
		oldID := testSessionID(byte(100 + round*2))
		newID := testSessionID(byte(101 + round*2))
		store := storeOn(t, pool, time.Hour, 5*time.Minute, sequenceGenerator(oldID, newID))
		createdID, err := store.Create(context.Background(), completedState(now.Add(time.Hour)))
		if err != nil {
			t.Fatal(err)
		}

		start := make(chan struct{})
		logoutDone := make(chan logoutResult, 1)
		rotationDone := make(chan rotationResult, 1)
		go func() {
			<-start
			state, err := store.ConsumeForLogout(context.Background(), createdID)
			logoutDone <- logoutResult{state: state, err: err}
		}()
		go func() {
			<-start
			id, err := store.RotateAndReplace(context.Background(), createdID, completedState(now.Add(2*time.Hour)))
			rotationDone <- rotationResult{id: id, err: err}
		}()
		close(start)
		logout := <-logoutDone
		rotation := <-rotationDone
		if logout.err != nil {
			t.Fatalf("round %d logout: %v", round, logout.err)
		}

		switch {
		case !isZeroState(logout.state):
			if !errors.Is(rotation.err, ErrNotFound) {
				t.Fatalf("round %d logout won but rotation error = %v", round, rotation.err)
			}
			if exists(t, pool, newID) {
				t.Fatalf("round %d logout won but the rotated row exists", round)
			}
		case rotation.err == nil:
			if rotation.id != newID {
				t.Fatalf("round %d rotated ID = %q, want %q", round, rotation.id, newID)
			}
			if _, err := store.Read(context.Background(), rotation.id); err != nil {
				t.Fatalf("round %d rotation winner is unreadable: %v", round, err)
			}
		default:
			t.Fatalf("round %d had no valid winner: logout=%+v rotation=%+v", round, logout, rotation)
		}
	}
}

// Many rotations of one ID at once: the compare-and-swap admits exactly one,
// and exactly one new row exists afterwards.
func TestPostgresStoreConcurrentRotationsOfOneIDHaveOneWinner(t *testing.T) {
	t.Parallel()

	const contenders = 8
	now := time.Date(2026, time.July, 20, 12, 0, 0, 0, time.UTC)
	pool := authstatetest.Pool(t, contenders+2)
	creator := storeOn(t, pool, time.Hour, 5*time.Minute, fixedGenerator(testSessionID(200)))
	createdID, err := creator.Create(context.Background(), incompleteState())
	if err != nil {
		t.Fatal(err)
	}

	var (
		wait    sync.WaitGroup
		start   = make(chan struct{})
		results = make(chan error, contenders)
	)
	for index := range contenders {
		store := storeOn(t, pool, time.Hour, 5*time.Minute, fixedGenerator(testSessionID(byte(201+index))))
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			_, err := store.RotateAndReplace(context.Background(), createdID, completedState(now.Add(time.Hour)))
			results <- err
		}()
	}
	close(start)
	wait.Wait()
	close(results)

	winners := 0
	for err := range results {
		switch {
		case err == nil:
			winners++
		case errors.Is(err, ErrNotFound), errors.Is(err, ErrRotationConflict):
		default:
			t.Fatalf("unexpected rotation error: %v", err)
		}
	}
	if winners != 1 {
		t.Fatalf("winners = %d, want exactly 1", winners)
	}
	if count := rowCount(t, pool); count != 1 {
		t.Fatalf("rows after the race = %d, want 1", count)
	}
}

func TestPostgresStoreConsumeForLogoutHandlesExpiredMissingAndMalformedState(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 20, 12, 0, 0, 0, time.UTC)
	store, pool := newTestStore(t, time.Minute, time.Minute, sequenceGenerator(testSessionID(75), testSessionID(76)))

	expiredAuthID, err := store.Create(context.Background(), completedState(now.Add(-time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	expiredAuth, err := store.ConsumeForLogout(context.Background(), expiredAuthID)
	if err != nil {
		t.Fatal(err)
	}
	if !expiredAuth.Done || expiredAuth.Expiration == nil || !expiredAuth.Expiration.Before(now) {
		t.Fatalf("expired authentication logout state = %+v", expiredAuth)
	}

	expiredRowID, err := store.Create(context.Background(), incompleteState())
	if err != nil {
		t.Fatal(err)
	}
	expire(t, pool, expiredRowID)
	for _, id := range []string{expiredRowID, testSessionID(77)} {
		state, err := store.ConsumeForLogout(context.Background(), id)
		if err != nil {
			t.Fatalf("idempotent missing logout %q: %v", id, err)
		}
		if !isZeroState(state) {
			t.Fatalf("missing logout state = %+v, want zero", state)
		}
	}

	for index, record := range [][]byte{[]byte("{"), []byte(`{"schema_version":1,"unknown":true}`)} {
		id := testSessionID(byte(78 + index))
		insertRaw(t, pool, id, record, time.Hour)
		if _, err := store.ConsumeForLogout(context.Background(), id); !errors.Is(err, sessionstate.ErrInvalidState) {
			t.Fatalf("error = %v, want %v", err, sessionstate.ErrInvalidState)
		}
		if exists(t, pool, id) {
			t.Fatal("malformed logout state was not consumed")
		}
	}
}

func TestPostgresStoreFailsClosedWhenPostgreSQLIsUnavailable(t *testing.T) {
	t.Parallel()

	store, err := newPostgresStore(
		authstatetest.ClosedPool(t),
		Config{TTL: time.Hour, PreLoginTTL: 5 * time.Minute},
		fixedGenerator(testSessionID(80)),
	)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.July, 19, 12, 0, 0, 0, time.UTC)
	id := testSessionID(81)

	if _, err := store.Read(context.Background(), id); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("read error = %v, want %v", err, ErrUnavailable)
	}
	if _, err := store.Create(context.Background(), incompleteState()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("create error = %v, want %v", err, ErrUnavailable)
	}
	if err := store.Delete(context.Background(), id); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("delete error = %v, want %v", err, ErrUnavailable)
	}
	if _, err := store.Rotate(context.Background(), id); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("rotate error = %v, want %v", err, ErrUnavailable)
	}
	if _, err := store.RotateAndReplace(context.Background(), id, completedState(now.Add(time.Hour))); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("rotate-and-replace error = %v, want %v", err, ErrUnavailable)
	}
	if _, err := store.ConsumeForLogout(context.Background(), id); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("consume-for-logout error = %v, want %v", err, ErrUnavailable)
	}
	// The rotation transaction path, past the read: a closed pool cannot
	// begin it either.
	if _, err := store.rotateRecord(context.Background(), id, []byte("{}"), []byte("{}"), 0, nil, rotationPeople{}, nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("rotate transaction error = %v, want %v", err, ErrUnavailable)
	}
}

// A rotation that waits on a row lock past lock_timeout fails closed with
// ErrUnavailable, and does not hold the caller for the whole request.
func TestPostgresStoreRotationLockWaitIsBoundedAndFailsClosed(t *testing.T) {
	t.Parallel()

	pool := authstatetest.Pool(t, 4)
	store := storeOn(t, pool, time.Hour, 5*time.Minute, sequenceGenerator(testSessionID(90), testSessionID(91)))
	id, err := store.Create(context.Background(), incompleteState())
	if err != nil {
		t.Fatal(err)
	}
	holder, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(context.Background(),
		`SELECT 1 FROM elitea_auth.form_sessions WHERE id_hash = encode(sha256(convert_to($1, 'UTF8')), 'hex') FOR UPDATE`, id); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	_, err = store.Rotate(context.Background(), id)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("rotate under a held lock = %v, want %v", err, ErrUnavailable)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("rotation waited %s on the lock", elapsed)
	}
}

func TestPostgresStoreRejectsInvalidIDsBeforeDatabaseAccess(t *testing.T) {
	t.Parallel()

	store, err := newPostgresStore(authstatetest.ClosedPool(t), Config{TTL: time.Hour, PreLoginTTL: time.Minute},
		fixedGenerator(testSessionID(90)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Read(context.Background(), "../../not-a-session"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("read error = %v, want %v", err, ErrInvalidID)
	}
	if err := store.Delete(context.Background(), "../../not-a-session"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("delete error = %v, want %v", err, ErrInvalidID)
	}
	if _, err := store.ConsumeForLogout(context.Background(), "../../not-a-session"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("consume-for-logout error = %v, want %v", err, ErrInvalidID)
	}
	invalidGenerator, err := newPostgresStore(authstatetest.ClosedPool(t), Config{TTL: time.Hour, PreLoginTTL: time.Minute},
		fixedGenerator("short"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := invalidGenerator.Create(context.Background(), incompleteState()); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("create with an invalid generated ID = %v, want %v", err, ErrInvalidID)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.ConsumeForLogout(ctx, testSessionID(91)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled consume-for-logout error = %v, want %v", err, context.Canceled)
	}
}

func newTestStore(
	t *testing.T,
	ttl time.Duration,
	preLoginTTL time.Duration,
	generate idGenerator,
) (*PostgresStore, *pgxpool.Pool) {
	t.Helper()
	pool := authstatetest.Pool(t, 4)
	return storeOn(t, pool, ttl, preLoginTTL, generate), pool
}

func storeOn(
	t *testing.T,
	pool *pgxpool.Pool,
	ttl time.Duration,
	preLoginTTL time.Duration,
	generate idGenerator,
) *PostgresStore {
	t.Helper()
	store, err := newPostgresStore(pool, Config{TTL: ttl, PreLoginTTL: preLoginTTL}, generate)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func insertRaw(t *testing.T, pool *pgxpool.Pool, id string, record []byte, lifetime time.Duration) {
	t.Helper()
	authstatetest.Exec(t, pool, `
		INSERT INTO elitea_auth.form_sessions (id_hash, record, expires_at)
		VALUES (encode(sha256(convert_to($1, 'UTF8')), 'hex'), $2, now() + make_interval(secs => $3))`, id, record, lifetime.Seconds())
}

func expire(t *testing.T, pool *pgxpool.Pool, id string) {
	t.Helper()
	if authstatetest.Exec(t, pool,
		`UPDATE elitea_auth.form_sessions SET expires_at = now() - interval '1 millisecond' WHERE id_hash = encode(sha256(convert_to($1, 'UTF8')), 'hex')`, id) != 1 {
		t.Fatalf("no row %q to expire", id)
	}
}

// markAudited does what the session lifecycle relay does to an expired row:
// it stamps the expiry and both audit marks.
func markAudited(t *testing.T, pool *pgxpool.Pool, id string) {
	t.Helper()
	if authstatetest.Exec(t, pool, `
		UPDATE elitea_auth.form_sessions
		SET ended_at = COALESCE(ended_at, expires_at), end_reason = COALESCE(end_reason, 'absolute'),
		    start_audited_at = now(), end_audited_at = now()
		WHERE id_hash = encode(sha256(convert_to($1, 'UTF8')), 'hex')`, id) != 1 {
		t.Fatalf("no row %q to mark", id)
	}
}

func exists(t *testing.T, pool *pgxpool.Pool, id string) bool {
	t.Helper()
	var present bool
	if err := pool.QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM elitea_auth.form_sessions WHERE id_hash = encode(sha256(convert_to($1, 'UTF8')), 'hex'))`, id).Scan(&present); err != nil {
		t.Fatal(err)
	}
	return present
}

func rawRecord(t *testing.T, pool *pgxpool.Pool, id string) []byte {
	t.Helper()
	var record []byte
	if err := pool.QueryRow(context.Background(),
		`SELECT record FROM elitea_auth.form_sessions WHERE id_hash = encode(sha256(convert_to($1, 'UTF8')), 'hex')`, id).Scan(&record); err != nil {
		t.Fatal(err)
	}
	return record
}

func rowCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_auth.form_sessions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func expiresAt(t *testing.T, pool *pgxpool.Pool, id string) time.Time {
	t.Helper()
	var value time.Time
	if err := pool.QueryRow(context.Background(),
		`SELECT expires_at FROM elitea_auth.form_sessions WHERE id_hash = encode(sha256(convert_to($1, 'UTF8')), 'hex')`, id).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func remainingLifetime(t *testing.T, pool *pgxpool.Pool, id string) time.Duration {
	t.Helper()
	var seconds float64
	if err := pool.QueryRow(context.Background(),
		`SELECT extract(epoch FROM expires_at - now()) FROM elitea_auth.form_sessions WHERE id_hash = encode(sha256(convert_to($1, 'UTF8')), 'hex')`, id).Scan(&seconds); err != nil {
		t.Fatal(err)
	}
	return time.Duration(seconds * float64(time.Second))
}

func completedState(expiration time.Time) sessionstate.State {
	userID := objectids.UserIDFromTestNumber(42)
	provider := "oidc"
	return sessionstate.State{
		SchemaVersion:      sessionstate.CurrentSchemaVersion,
		Done:               true,
		Expiration:         &expiration,
		Provider:           &provider,
		ProviderAttributes: json.RawMessage(`{"nameid":"subject-42","attributes":{"picture":"avatar"},"sessionindex":"provider-session-secret"}`),
		UserID:             &userID,
	}
}

func incompleteState() sessionstate.State {
	return sessionstate.State{
		SchemaVersion:      sessionstate.CurrentSchemaVersion,
		ProviderAttributes: json.RawMessage("{}"),
	}
}

func isZeroState(state sessionstate.State) bool {
	return state.SchemaVersion == 0 && !state.Done && state.Error == "" && state.Expiration == nil &&
		state.Provider == nil && len(state.ProviderAttributes) == 0 && state.UserID == nil
}

func testSessionID(value byte) string {
	return base64.RawURLEncoding.EncodeToString(bytesOf(value, sessionIDRandomBytes))
}

func bytesOf(value byte, size int) []byte {
	result := make([]byte, size)
	for index := range result {
		result[index] = value
	}
	return result
}

func fixedGenerator(id string) idGenerator {
	return func() (string, error) { return id, nil }
}

func sequenceGenerator(ids ...string) idGenerator {
	var mutex sync.Mutex
	index := 0
	return func() (string, error) {
		mutex.Lock()
		defer mutex.Unlock()
		if index >= len(ids) {
			return ids[len(ids)-1], nil
		}
		id := ids[index]
		index++
		return id, nil
	}
}

// Config.OnSignIn (ADR-0059 R2.15) runs once, in the rotation's transaction,
// when a session that had nobody gets its person, with the person and the
// reference the new row keeps. A re-entry of the password (a rotation of a
// session that already had its person) does not run it, and a hook error
// rolls the sign-in back: the old session stays and no new one exists.
func TestPostgresStoreRunsTheSignInHookInTheSignInTransaction(t *testing.T) {
	t.Parallel()

	pool := authstatetest.Pool(t, 4)
	type call struct {
		userID objectids.UserID
		ref    int64
	}
	var calls []call
	var refuse error
	store, err := newPostgresStore(pool, Config{TTL: 30 * time.Minute, PreLoginTTL: 5 * time.Minute,
		OnSignIn: func(ctx context.Context, tx pgx.Tx, userID objectids.UserID, ref int64) error {
			calls = append(calls, call{userID, ref})
			var rows int
			// The new row is visible to the hook: it runs inside the rotation.
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM elitea_auth.form_sessions WHERE ref = $1`, ref).Scan(&rows); err != nil {
				return err
			}
			if rows != 1 {
				return fmt.Errorf("the hook sees %d rows with its reference", rows)
			}
			// The hook waits on other locks (the audit chain head) with its
			// own, longer bound than the rotation's.
			var timeout string
			if err := tx.QueryRow(ctx, `SHOW lock_timeout`).Scan(&timeout); err != nil {
				return err
			}
			if timeout != "2500ms" {
				return fmt.Errorf("the hook runs under lock_timeout %s, want 2500ms", timeout)
			}
			return refuse
		}}, randomSessionID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()

	preLogin, err := store.Create(ctx, incompleteState())
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.Read(ctx, preLogin)
	if err != nil {
		t.Fatal(err)
	}
	signedIn, err := store.RotateAndReplace(ctx, preLogin, completedState(now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].userID != objectids.UserIDFromTestNumber(42) || calls[0].ref != before.Ref || calls[0].ref <= 0 {
		t.Fatalf("sign-in hook calls = %+v, want one for user 42 and ref %d", calls, before.Ref)
	}

	// The password entered again: the session already had its person.
	if _, err := store.RotateAndReplace(ctx, signedIn, completedState(now.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("a re-entry ran the sign-in hook: %+v", calls)
	}

	// A hook that fails refuses the sign-in.
	refuse = errors.New("the audit append failed")
	refused, err := store.Create(ctx, incompleteState())
	if err != nil {
		t.Fatal(err)
	}
	rowsBefore := rowCount(t, pool)
	if _, err := store.RotateAndReplace(ctx, refused, completedState(now.Add(time.Hour))); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a failing hook: error %v, want %v", err, ErrUnavailable)
	}
	if got := rowCount(t, pool); got != rowsBefore {
		t.Fatalf("rows after a refused sign-in = %d, want %d", got, rowsBefore)
	}
	if state, err := store.Read(ctx, refused); err != nil || state.UserID != nil {
		t.Fatalf("the pre-login session after a refused sign-in = %+v, %v; want it unchanged", state, err)
	}
}
