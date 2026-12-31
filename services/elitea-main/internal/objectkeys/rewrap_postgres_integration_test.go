package objectkeys

// Moving the project keys from one root to another, against a real PostgreSQL
// (ADR-0063, issue 4519). Requires ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// otherRoot is a second root with the rules of a real one: AES-GCM under its
// own key, bound to the project and the version. Its faults are switches.
type otherRoot struct {
	name string
	aead cipher.AEAD

	mu         sync.Mutex
	wrapErr    error
	unwrapErr  error
	wrongBack  bool // Unwrap of a wrapping made here returns other bytes
	onWrap     func(ref objcrypt.KeyRef)
	wrapCalls  int
	unwrapSeen int
}

func newOtherRoot(t testing.TB, name string) *otherRoot {
	t.Helper()
	key := make([]byte, 32)
	_, err := rand.Read(key)
	require.NoError(t, err)
	block, err := aes.NewCipher(key)
	require.NoError(t, err)
	aead, err := cipher.NewGCM(block)
	require.NoError(t, err)
	return &otherRoot{name: name, aead: aead}
}

func (o *otherRoot) KeyID() string { return o.name + ":v1" }

func (o *otherRoot) Wrap(_ context.Context, ref objcrypt.KeyRef, key []byte) (objcrypt.WrappedKey, error) {
	o.mu.Lock()
	o.wrapCalls++
	err, hook := o.wrapErr, o.onWrap
	o.mu.Unlock()
	if hook != nil {
		hook(ref)
	}
	if err != nil {
		return objcrypt.WrappedKey{}, err
	}
	nonce := make([]byte, o.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return objcrypt.WrappedKey{}, err
	}
	return objcrypt.WrappedKey{RootKeyID: o.KeyID(), Ciphertext: o.aead.Seal(nonce, nonce, key, []byte(objectroots.Binding(ref)))}, nil
}

func (o *otherRoot) Unwrap(_ context.Context, ref objcrypt.KeyRef, w objcrypt.WrappedKey) ([]byte, error) {
	o.mu.Lock()
	o.unwrapSeen++
	err, wrong := o.unwrapErr, o.wrongBack
	o.mu.Unlock()
	if err != nil {
		return nil, err
	}
	n := o.aead.NonceSize()
	if len(w.Ciphertext) < n {
		return nil, ErrUnwrap
	}
	plain, openErr := o.aead.Open(nil, w.Ciphertext[:n], w.Ciphertext[n:], []byte(objectroots.Binding(ref)))
	if openErr != nil {
		return nil, ErrUnwrap
	}
	if wrong {
		plain[0] ^= 1
	}
	return plain, nil
}

// recordingAudit keeps the events that a move appends.
type recordingAudit struct {
	mu     sync.Mutex
	events []securityaudit.SecurityEvent
}

func (r *recordingAudit) Append(_ context.Context, _ pgx.Tx, e securityaudit.SecurityEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	return nil
}

type moveFixture struct {
	pool     *pgxpool.Pool
	projects []objectids.ProjectID
	ring     *RingRoot
	other    *otherRoot
	audit    *recordingAudit
}

func newMoveFixture(t *testing.T, projects int) moveFixture {
	t.Helper()
	db := dbtest.New(t)
	f := moveFixture{pool: db.Pool, ring: ringRoot(t, legacyRing()), other: newOtherRoot(t, "transit"), audit: &recordingAudit{}}
	store, err := New(db.Pool, ProviderRing, f.ring, Options{})
	require.NoError(t, err)
	t.Cleanup(store.Close)
	for i := range projects {
		p := db.CreateProject(t, project(uint64(10+i)), "")
		key, err := store.ForWrite(context.Background(), p)
		require.NoError(t, err)
		key.Destroy()
		f.projects = append(f.projects, p)
	}
	return f
}

func (f moveFixture) options(to string) RewrapOptions {
	return RewrapOptions{
		To: to, Roots: map[string]objcrypt.RootWrapper{ProviderRing: f.ring, "transit": f.other},
		BatchSize: 2, Principal: "operator", Audit: f.audit,
	}
}

// rowsOn counts the stored keys by provider.
func (f moveFixture) rowsOn(t *testing.T, provider string) (n int) {
	t.Helper()
	require.NoError(t, f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_storage.project_keys WHERE provider = $1`, provider).Scan(&n))
	return n
}

// store is a replica with the given active root and the other one readable.
func (f moveFixture) store(t *testing.T, active string) *Store {
	t.Helper()
	roots := map[string]objcrypt.RootWrapper{ProviderRing: f.ring, "transit": f.other}
	readable := map[string]objcrypt.RootWrapper{}
	for name, root := range roots {
		if name != active {
			readable[name] = root
		}
	}
	s, err := New(f.pool, active, roots[active], Options{Readable: readable})
	require.NoError(t, err)
	t.Cleanup(s.Close)
	return s
}

// keysOf opens the key of each project, as a replica of the given root would.
func (f moveFixture) keysOf(t *testing.T, s *Store) []*objcrypt.ProjectKey {
	t.Helper()
	var keys []*objcrypt.ProjectKey
	for _, p := range f.projects {
		k, err := s.ForRead(context.Background(), p, 1)
		require.NoError(t, err)
		keys = append(keys, k)
	}
	return keys
}

func TestKeysMoveFromTheRingToAnotherRootAndBack(t *testing.T) {
	f := newMoveFixture(t, 5)
	ctx := context.Background()
	before := f.keysOf(t, f.store(t, ProviderRing))

	result, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	require.Equal(t, RewrapResult{Examined: 5, Moved: 5}, result)
	require.Equal(t, 5, f.rowsOn(t, "transit"))
	require.Zero(t, f.rowsOn(t, ProviderRing))
	// Three batches of at most two rows, one audit event each.
	require.Len(t, f.audit.events, 3)
	require.Equal(t, ActionRewrapped, f.audit.events[0].Action)

	after := f.keysOf(t, f.store(t, "transit"))
	for i := range before {
		require.True(t, same(t, before[i], after[i]), "the key of project %d is the one that wrapped the files", i)
	}

	// Run again: nothing is left to move.
	result, err = Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	require.Equal(t, RewrapResult{}, result)

	// And back.
	result, err = Rewrap(ctx, f.pool, f.options(ProviderRing))
	require.NoError(t, err)
	require.Equal(t, RewrapResult{Examined: 5, Moved: 5}, result)
	require.Equal(t, 5, f.rowsOn(t, ProviderRing))
	back := f.keysOf(t, f.store(t, ProviderRing))
	for i := range before {
		require.True(t, same(t, before[i], back[i]))
	}
}

func TestBothRootsOpenKeysWhileTheMoveIsHalfDone(t *testing.T) {
	f := newMoveFixture(t, 5)
	before := f.keysOf(t, f.store(t, ProviderRing))
	opts := f.options("transit")
	opts.MaxRows = 3 // a pass that stopped
	result, err := Rewrap(context.Background(), f.pool, opts)
	require.NoError(t, err)
	require.Equal(t, 3, result.Moved)
	require.Equal(t, 2, result.Remaining)
	require.Equal(t, 3, f.rowsOn(t, "transit"))
	require.Equal(t, 2, f.rowsOn(t, ProviderRing))

	// A replica on either root opens every key.
	for _, active := range []string{ProviderRing, "transit"} {
		got := f.keysOf(t, f.store(t, active))
		for i := range before {
			require.True(t, same(t, before[i], got[i]), "active %s, project %d", active, i)
		}
	}
	// A replica that does not know the other root refuses its rows.
	alone, err := New(f.pool, "transit", f.other, Options{})
	require.NoError(t, err)
	t.Cleanup(alone.Close)
	var refused int
	for _, p := range f.projects {
		if _, err := alone.ForRead(context.Background(), p, 1); err != nil {
			require.ErrorIs(t, err, ErrProvider)
			refused++
		}
	}
	require.Equal(t, 2, refused)

	// The next pass finishes it.
	result, err = Rewrap(context.Background(), f.pool, f.options("transit"))
	require.NoError(t, err)
	require.Equal(t, RewrapResult{Examined: 2, Moved: 2}, result)
}

type stored struct {
	provider, rootKey string
	wrapped           []byte
}

func (f moveFixture) snapshot(t *testing.T) map[string]stored {
	t.Helper()
	rows, err := f.pool.Query(context.Background(), `SELECT project_guid::text, provider, root_key_id, wrapped_kek FROM elitea_storage.project_keys`)
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]stored{}
	for rows.Next() {
		var guid string
		var s stored
		require.NoError(t, rows.Scan(&guid, &s.provider, &s.rootKey, &s.wrapped))
		out[guid] = s
	}
	require.NoError(t, rows.Err())
	return out
}

func TestTheOldWrappingIsKeptWhenTheNewOneDoesNotOpen(t *testing.T) {
	f := newMoveFixture(t, 3)
	was := f.snapshot(t)
	f.other.wrongBack = true // the target hands back other bytes
	result, err := Rewrap(context.Background(), f.pool, f.options("transit"))
	require.NoError(t, err)
	require.Equal(t, RewrapResult{Examined: 3, Failed: 3, Remaining: 3}, result)
	require.Equal(t, was, f.snapshot(t), "no row was changed")
	require.Empty(t, f.audit.events)
}

func TestARootThatIsNotReachableStopsThePassAndItCanBeResumed(t *testing.T) {
	f := newMoveFixture(t, 4)
	was := f.snapshot(t)
	f.other.mu.Lock()
	f.other.wrapErr = objectroots.NewError(objectroots.ErrUnreachable, "transit", "wrap", "no answer", 0, "")
	f.other.mu.Unlock()
	result, err := Rewrap(context.Background(), f.pool, f.options("transit"))
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.NotErrorIs(t, err, objectroots.ErrRefused)
	require.Zero(t, result.Moved)
	require.Equal(t, was, f.snapshot(t))

	f.other.mu.Lock()
	f.other.wrapErr = nil
	f.other.mu.Unlock()
	result, err = Rewrap(context.Background(), f.pool, f.options("transit"))
	require.NoError(t, err)
	require.Equal(t, 4, result.Moved)
	require.Zero(t, result.Remaining)
}

func TestARootThatRefusesStopsThePass(t *testing.T) {
	f := newMoveFixture(t, 3)
	was := f.snapshot(t)
	f.other.mu.Lock()
	f.other.wrapErr = objectroots.NewError(objectroots.ErrRefused, "transit", "wrap", "refused", 403, "")
	f.other.mu.Unlock()
	_, err := Rewrap(context.Background(), f.pool, f.options("transit"))
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.Equal(t, was, f.snapshot(t))
	require.Equal(t, 1, f.other.wrapCalls, "the pass stops at the first refusal")
}

// The vault key rotation re-seals a ring row between our read and our write.
// The write names the wrapping that was read, so it changes nothing.
func TestARowThatChangedMeanwhileIsNotOverwritten(t *testing.T) {
	f := newMoveFixture(t, 1)
	ctx := context.Background()
	var resealed []byte
	f.other.onWrap = func(ref objcrypt.KeyRef) {
		var rootKey string
		var blob []byte
		require.NoError(t, f.pool.QueryRow(ctx, `SELECT root_key_id, wrapped_kek FROM elitea_storage.project_keys WHERE project_guid = $1`,
			ref.Project).Scan(&rootKey, &blob))
		raw, err := f.ring.Unwrap(ctx, ref, objcrypt.WrappedKey{RootKeyID: rootKey, Ciphertext: blob})
		require.NoError(t, err)
		wrapped, err := f.ring.Wrap(ctx, ref, raw)
		clear(raw)
		require.NoError(t, err)
		resealed = wrapped.Ciphertext
		_, err = f.pool.Exec(ctx, `UPDATE elitea_storage.project_keys SET wrapped_kek = $1, root_key_id = $2 WHERE project_guid = $3`,
			wrapped.Ciphertext, wrapped.RootKeyID, ref.Project)
		require.NoError(t, err)
	}
	result, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	require.Equal(t, 1, result.Changed)
	require.Zero(t, result.Moved)
	require.Equal(t, 1, f.rowsOn(t, ProviderRing))
	require.Equal(t, resealed, f.snapshot(t)[f.projects[0].String()].wrapped)

	f.other.onWrap = nil
	result, err = Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	require.Equal(t, 1, result.Moved)
}

func TestAMoveNeedsTheRootOfEveryStoredProvider(t *testing.T) {
	f := newMoveFixture(t, 2)
	opts := f.options("transit")
	delete(opts.Roots, ProviderRing)
	_, err := Rewrap(context.Background(), f.pool, opts)
	require.ErrorIs(t, err, ErrProvider)
	require.Equal(t, 2, f.rowsOn(t, ProviderRing))
}

func TestADryRunWritesNothing(t *testing.T) {
	f := newMoveFixture(t, 3)
	was := f.snapshot(t)
	opts := f.options("transit")
	opts.DryRun, opts.Audit = true, nil
	result, err := Rewrap(context.Background(), f.pool, opts)
	require.NoError(t, err)
	require.Equal(t, RewrapResult{Examined: 3, Moved: 3, Remaining: 3}, result)
	require.Equal(t, was, f.snapshot(t))
}

func TestTheStartRefusesARootThatCannotOpenTheStoredKeys(t *testing.T) {
	f := newMoveFixture(t, 2)
	ctx := context.Background()
	roots := map[string]objcrypt.RootWrapper{ProviderRing: f.ring, "transit": f.other}
	require.NoError(t, StartCheck(ctx, f.pool, roots))

	_, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	require.NoError(t, StartCheck(ctx, f.pool, roots))

	// The old provider's configuration is gone while rows still name it.
	back := f.options(ProviderRing)
	_, err = Rewrap(ctx, f.pool, back)
	require.NoError(t, err)
	err = StartCheck(ctx, f.pool, map[string]objcrypt.RootWrapper{"transit": f.other})
	require.ErrorIs(t, err, ErrProvider)

	// The provider is there and does not open them: a Transit key that was replaced.
	_, err = Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	err = StartCheck(ctx, f.pool, map[string]objcrypt.RootWrapper{ProviderRing: f.ring, "transit": newOtherRoot(t, "transit")})
	require.ErrorIs(t, err, ErrCannotOpen)

	// A root that does not answer is reported as such, so the caller can try again.
	f.other.mu.Lock()
	f.other.unwrapErr = objectroots.NewError(objectroots.ErrUnreachable, "transit", "unwrap", "no answer", 0, "")
	f.other.mu.Unlock()
	err = StartCheck(ctx, f.pool, roots)
	require.ErrorIs(t, err, ErrCannotOpen)
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
}

func TestTheCheckPassesWithNoStoredKey(t *testing.T) {
	db := dbtest.New(t)
	require.NoError(t, StartCheck(context.Background(), db.Pool, map[string]objcrypt.RootWrapper{}))
}
