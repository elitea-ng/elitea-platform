package objectkeys

// Moving the project keys from one root to another, against a real PostgreSQL
// (ADR-0063, issue 4519). Requires ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"slices"
	"strconv"
	"strings"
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
	version    int  // the key version that wraps now; 0 is 1
	wrapErrAt  int  // wrapErr applies from this wrap call on (0: from the first)
	rowRefused map[objectids.ProjectID]bool
	onlyOwnID  bool // Unwrap refuses a wrapping that names another root key id (one provider, one key)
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

func (o *otherRoot) KeyID() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.keyIDLocked()
}

func (o *otherRoot) keyIDLocked() string {
	v := o.version
	if v == 0 {
		v = 1
	}
	return o.name + ":v" + strconv.Itoa(v)
}

func (o *otherRoot) Wrap(_ context.Context, ref objcrypt.KeyRef, key []byte) (objcrypt.WrappedKey, error) {
	o.mu.Lock()
	o.wrapCalls++
	err, hook := o.wrapErr, o.onWrap
	if o.wrapErrAt > 0 && o.wrapCalls < o.wrapErrAt {
		err = nil
	}
	id := o.keyIDLocked()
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
	return objcrypt.WrappedKey{RootKeyID: id, Ciphertext: o.aead.Seal(nonce, nonce, key, []byte(objectroots.Binding(ref)))}, nil
}

func (o *otherRoot) Unwrap(_ context.Context, ref objcrypt.KeyRef, w objcrypt.WrappedKey) ([]byte, error) {
	o.mu.Lock()
	o.unwrapSeen++
	err, wrong, row := o.unwrapErr, o.wrongBack, o.rowRefused[ref.Project]
	row = row || (o.onlyOwnID && w.RootKeyID != o.keyIDLocked())
	o.mu.Unlock()
	if row {
		return nil, objectroots.NewError(objectroots.ErrRowRefused, o.name, "unwrap", "this wrapped key does not open", 400, "")
	}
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

// bare drops the key id of the target, which a test compares on its own.
func bare(r RewrapResult) RewrapResult {
	r.TargetKeyID = ""
	return r
}

func TestKeysMoveFromTheRingToAnotherRootAndBack(t *testing.T) {
	f := newMoveFixture(t, 5)
	ctx := context.Background()
	before := f.keysOf(t, f.store(t, ProviderRing))

	result, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	require.Equal(t, RewrapResult{Examined: 5, Moved: 5}, bare(result))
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
	require.Equal(t, RewrapResult{}, bare(result))

	// And back.
	result, err = Rewrap(ctx, f.pool, f.options(ProviderRing))
	require.NoError(t, err)
	require.Equal(t, RewrapResult{Examined: 5, Moved: 5}, bare(result))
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
	require.Equal(t, RewrapResult{Examined: 2, Moved: 2}, bare(result))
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
	require.Equal(t, RewrapResult{Examined: 3, Failed: 3, Remaining: 3}, bare(result))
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

// The pass stops in the middle: what was committed stays, the rest is left as it was.
func TestARootThatGoesAwayInTheMiddleStopsThePassAndItIsResumed(t *testing.T) {
	f := newMoveFixture(t, 5)
	f.other.mu.Lock()
	f.other.wrapErr = objectroots.NewError(objectroots.ErrUnreachable, "transit", "wrap", "no answer", 0, "")
	f.other.wrapErrAt = 4 // the probe and the two rows of the first batch are done
	f.other.mu.Unlock()
	result, err := Rewrap(context.Background(), f.pool, f.options("transit"))
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.Equal(t, 2, result.Moved)
	require.Equal(t, 2, f.rowsOn(t, "transit"))
	require.Equal(t, 3, f.rowsOn(t, ProviderRing))

	f.other.mu.Lock()
	f.other.wrapErr = nil
	f.other.mu.Unlock()
	result, err = Rewrap(context.Background(), f.pool, f.options("transit"))
	require.NoError(t, err)
	require.Equal(t, 3, result.Moved)
	require.Zero(t, result.Remaining)
}

// One row that does not open must not end the move of the others.
func TestARowThatTheRootSaysDoesNotOpenIsCountedAndThePassGoesOn(t *testing.T) {
	f := newMoveFixture(t, 4)
	ctx := context.Background()
	_, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	before := f.snapshot(t)

	f.other.mu.Lock()
	f.other.rowRefused = map[objectids.ProjectID]bool{f.projects[1]: true}
	f.other.mu.Unlock()
	result, err := Rewrap(ctx, f.pool, f.options(ProviderRing))
	require.NoError(t, err, "a row is not a reason to stop")
	require.Equal(t, RewrapResult{Examined: 4, Moved: 3, Failed: 1, Remaining: 1}, bare(result))
	after := f.snapshot(t)
	require.Equal(t, before[f.projects[1].String()], after[f.projects[1].String()], "the row that did not open is as it was")
	require.Equal(t, "transit", after[f.projects[1].String()].provider)
	require.Equal(t, 3, f.rowsOn(t, ProviderRing))

	// A refusal that is the same for every row ends the pass at the first.
	f.other.mu.Lock()
	f.other.rowRefused = nil
	f.other.unwrapErr = objectroots.NewError(objectroots.ErrRefused, "transit", "unwrap", "refused", 403, "")
	f.other.mu.Unlock()
	f.other.unwrapSeen = 0
	_, err = Rewrap(ctx, f.pool, f.options(ProviderRing))
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.NotErrorIs(t, err, objectroots.ErrRowRefused)
	require.Equal(t, 1, f.other.unwrapSeen)
}

// A move inside one provider: another key, key ring or key version.
func TestRowsUnderAnotherKeyOfTheSameProviderAreMoved(t *testing.T) {
	f := newMoveFixture(t, 3)
	ctx := context.Background()
	result, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	require.Equal(t, "transit:v1", result.TargetKeyID)

	before := f.keysOf(t, f.store(t, "transit"))
	f.other.mu.Lock()
	f.other.version = 2 // the configured key is another one now
	f.other.mu.Unlock()
	result, err = Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	require.Equal(t, RewrapResult{Examined: 3, Moved: 3, TargetKeyID: "transit:v2"}, result)
	for _, row := range f.snapshot(t) {
		require.Equal(t, "transit", row.provider)
		require.Equal(t, "transit:v2", row.rootKey)
	}
	after := f.keysOf(t, f.store(t, "transit"))
	for i := range before {
		require.True(t, same(t, before[i], after[i]))
	}
	result, err = Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	require.Equal(t, RewrapResult{TargetKeyID: "transit:v2"}, result, "idempotent: nothing is left")
}

func TestTheTargetKeyIsConfirmedAndRecorded(t *testing.T) {
	f := newMoveFixture(t, 2)
	ctx := context.Background()
	was := f.snapshot(t)
	id, err := TargetKeyID(ctx, f.other)
	require.NoError(t, err)
	require.Equal(t, "transit:v1", id)
	require.Equal(t, was, f.snapshot(t), "the probe stores nothing")

	opts := f.options("transit")
	opts.ConfirmKeyID = "transit:v7"
	result, err := Rewrap(ctx, f.pool, opts)
	require.ErrorIs(t, err, ErrTargetChanged)
	require.Equal(t, "transit:v1", result.TargetKeyID)
	require.Equal(t, was, f.snapshot(t), "nothing moves to a key that was not confirmed")
	require.Empty(t, f.audit.events)

	opts.ConfirmKeyID = id
	_, err = Rewrap(ctx, f.pool, opts)
	require.NoError(t, err)
	require.NotEmpty(t, f.audit.events)
	for _, e := range f.audit.events {
		require.Contains(t, e.Reasons, "target_key:transit:v1")
	}
}

// The target wraps under another key while a pass runs: nothing more is written,
// and the next pass has to be confirmed with the new id.
func TestAPassStopsWhenTheTargetKeyChangesAndTheNextOneNeedsTheNewId(t *testing.T) {
	f := newMoveFixture(t, 5)
	ctx := context.Background()
	f.other.onWrap = func(objcrypt.KeyRef) {
		f.other.mu.Lock()
		defer f.other.mu.Unlock()
		if f.other.wrapCalls >= 4 { // the probe, then two rows, then the first of the next batch
			f.other.version = 2
		}
	}
	opts := f.options("transit")
	opts.ConfirmKeyID = "transit:v1"
	result, err := Rewrap(ctx, f.pool, opts)
	require.ErrorIs(t, err, ErrTargetChanged)
	require.Contains(t, err.Error(), "transit:v2")
	require.Equal(t, 2, result.Moved, "the batch before the change stays, nothing after it was written")
	require.Equal(t, 2, f.rowsOn(t, "transit"))
	for _, row := range f.snapshot(t) {
		require.NotEqual(t, "transit:v2", row.rootKey, "no row names the new id yet")
	}

	f.other.onWrap = nil
	_, err = Rewrap(ctx, f.pool, opts)
	require.ErrorIs(t, err, ErrTargetChanged, "the old id no longer matches")
	opts.ConfirmKeyID = "transit:v2"
	result, err = Rewrap(ctx, f.pool, opts)
	require.NoError(t, err)
	require.Zero(t, result.Remaining)
}

// Rows under another key of the target's own provider, which its one set of
// variables cannot open (another mount, key or Region): every row of that key
// fails, so the pass says what to do. Nothing is changed.
func TestRowsUnderAnotherKeyOfTheTargetProviderNameTheTwoStepMove(t *testing.T) {
	f := newMoveFixture(t, 3)
	ctx := context.Background()
	_, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	was := f.snapshot(t)
	f.other.mu.Lock()
	f.other.version = 2
	f.other.onlyOwnID = true
	f.other.mu.Unlock()
	result, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.ErrorIs(t, err, ErrOtherKeyOfProvider)
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.Contains(t, err.Error(), "transit:v1")
	require.Contains(t, err.Error(), "3 keys")
	require.Equal(t, RewrapResult{Examined: 3, Failed: 3, Remaining: 3, TargetKeyID: "transit:v2"}, result)
	require.Equal(t, was, f.snapshot(t), "nothing is changed")

	// Through another provider it works: back to the ring (the old key id opens
	// when the fake is not limited to its own), then to the new key.
	f.other.mu.Lock()
	f.other.onlyOwnID = false
	f.other.mu.Unlock()
	_, err = Rewrap(ctx, f.pool, f.options(ProviderRing))
	require.NoError(t, err)
	_, err = Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	for _, row := range f.snapshot(t) {
		require.Equal(t, "transit:v2", row.rootKey)
	}
}

// One damaged row of the target's own provider between rows that open is counted,
// and the pass finishes: it does not block the move of the others.
func TestOneDamagedRowOfTheTargetProviderDoesNotBlockTheOthers(t *testing.T) {
	f := newMoveFixture(t, 4)
	ctx := context.Background()
	_, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	f.other.mu.Lock()
	f.other.version = 2 // a key rotation of the same provider: v1 rows are to move to v2
	f.other.rowRefused = map[objectids.ProjectID]bool{f.projects[1]: true}
	f.other.mu.Unlock()
	result, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err, "a damaged row is counted; the others opened, so the key id is the configured one")
	require.Equal(t, RewrapResult{Examined: 4, Moved: 3, Failed: 1, Remaining: 1, TargetKeyID: "transit:v2"}, result)
	rows := f.snapshot(t)
	require.Equal(t, "transit:v1", rows[f.projects[1].String()].rootKey, "the damaged row is as it was")
	require.Equal(t, "transit:v2", rows[f.projects[0].String()].rootKey)
}

// The only row under a key id that does not open is either damaged or under
// another key: the message says both, and the pass still counts it.
func TestASingleRowThatDoesNotOpenNamesBothPossibilities(t *testing.T) {
	f := newMoveFixture(t, 1)
	ctx := context.Background()
	_, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	f.other.mu.Lock()
	f.other.version = 2
	f.other.rowRefused = map[objectids.ProjectID]bool{f.projects[0]: true}
	f.other.mu.Unlock()
	result, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.ErrorIs(t, err, ErrOtherKeyOfProvider)
	require.Contains(t, err.Error(), "damaged")
	require.Contains(t, err.Error(), "another key")
	require.Equal(t, 1, result.Failed)
}

// A rows of another provider move normally in the same pass as a key id that the
// configuration does not name.
func TestRowsOfAnotherProviderMoveBesideAnUnopenableKeyOfTheTarget(t *testing.T) {
	f := newMoveFixture(t, 4)
	ctx := context.Background()
	opts := f.options("transit")
	opts.MaxRows = 2
	_, err := Rewrap(ctx, f.pool, opts) // two projects on transit, two on the ring
	require.NoError(t, err)
	f.other.mu.Lock()
	f.other.version = 2
	f.other.onlyOwnID = true
	f.other.mu.Unlock()
	result, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.ErrorIs(t, err, ErrOtherKeyOfProvider)
	require.Equal(t, 2, result.Moved, "the ring rows moved")
	require.Equal(t, 2, result.Failed)
}

// The stored root key id names another vault: the configuration can not open any
// of its rows, and the pass ends at the first.
func TestAnotherVaultOfTheTargetProviderEndsThePassAtOnce(t *testing.T) {
	f := newMoveFixture(t, 3)
	ctx := context.Background()
	_, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	f.other.mu.Lock()
	f.other.version = 2
	f.other.unwrapErr = objectroots.NewError(objectroots.ErrMisconfigured, "transit", "unwrap", "the stored root key id is not a key of the configured vault", 0, "")
	f.other.mu.Unlock()
	f.other.unwrapSeen = 0
	_, err = Rewrap(ctx, f.pool, f.options("transit"))
	require.ErrorIs(t, err, ErrOtherKeyOfProvider)
	require.Equal(t, 1, f.other.unwrapSeen)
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
		if ref.Project != f.projects[0] {
			return // the probe key of the target is not a stored one
		}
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
	require.Equal(t, RewrapResult{Examined: 3, Moved: 3, Remaining: 3}, bare(result))
	require.Equal(t, was, f.snapshot(t))
}

func TestTheStartRefusesARootThatRefusesTheStoredKeys(t *testing.T) {
	f := newMoveFixture(t, 2)
	ctx := context.Background()
	roots := map[string]objcrypt.RootWrapper{ProviderRing: f.ring, "transit": f.other}
	result, err := StartCheck(ctx, f.pool, roots)
	require.NoError(t, err)
	require.Equal(t, StartCheckResult{Keys: 2, Groups: 1, Opened: 1}, result)

	_, err = Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	result, err = StartCheck(ctx, f.pool, roots)
	require.NoError(t, err)
	require.Equal(t, StartCheckResult{Keys: 2, Groups: 1, Opened: 1}, result)

	// The old provider's configuration is gone while rows still name it.
	back := f.options(ProviderRing)
	_, err = Rewrap(ctx, f.pool, back)
	require.NoError(t, err)
	_, err = StartCheck(ctx, f.pool, map[string]objcrypt.RootWrapper{"transit": f.other})
	require.ErrorIs(t, err, ErrProvider)

	// The provider is there and does not open them: a Transit key that was replaced.
	_, err = Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	_, err = StartCheck(ctx, f.pool, map[string]objcrypt.RootWrapper{ProviderRing: f.ring, "transit": newOtherRoot(t, "transit")})
	require.ErrorIs(t, err, ErrCannotOpen)

	// The root answers and says no: a right that was taken away, a key that is disabled.
	f.other.mu.Lock()
	f.other.unwrapErr = objectroots.NewError(objectroots.ErrRefused, "transit", "unwrap", "refused", 403, "")
	f.other.mu.Unlock()
	_, err = StartCheck(ctx, f.pool, roots)
	require.ErrorIs(t, err, ErrCannotOpen)
	require.ErrorIs(t, err, objectroots.ErrRefused)

	// And so does a row that the root says does not open.
	f.other.mu.Lock()
	f.other.unwrapErr = nil
	f.other.rowRefused = map[objectids.ProjectID]bool{f.projects[0]: true, f.projects[1]: true}
	f.other.mu.Unlock()
	_, err = StartCheck(ctx, f.pool, roots)
	require.ErrorIs(t, err, ErrCannotOpen)
	require.ErrorIs(t, err, objectroots.ErrRowRefused)
}

// A root that cannot be reached does not stop a healthy installation: the
// result says so, the caller logs it, and the encrypted paths fail closed.
func TestTheStartGoesOnWhenARootCannotBeReached(t *testing.T) {
	f := newMoveFixture(t, 3)
	ctx := context.Background()
	_, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	// Two groups on the root that is down.
	_, err = f.pool.Exec(ctx, `UPDATE elitea_storage.project_keys SET root_key_id = 'transit:v0' WHERE project_guid = $1`, f.projects[0])
	require.NoError(t, err)
	f.other.mu.Lock()
	f.other.unwrapErr = objectroots.NewError(objectroots.ErrUnreachable, "transit", "unwrap", "no answer", 0, "")
	f.other.mu.Unlock()
	f.other.unwrapSeen = 0
	roots := map[string]objcrypt.RootWrapper{ProviderRing: f.ring, "transit": f.other}
	result, err := StartCheck(ctx, f.pool, roots)
	require.NoError(t, err, "not reachable is not fatal")
	require.True(t, result.Degraded())
	require.Equal(t, []string{"transit"}, result.Unreachable)
	require.Equal(t, 2, result.Groups)
	require.Equal(t, 1, f.other.unwrapSeen, "one failure is enough to know: the other groups of the provider are skipped")
	require.NotErrorIs(t, err, ErrCannotOpen)

	// The same root answering no is fatal.
	f.other.mu.Lock()
	f.other.unwrapErr = objectroots.NewError(objectroots.ErrMisconfigured, "transit", "unwrap", "no", 0, "")
	f.other.mu.Unlock()
	_, err = StartCheck(ctx, f.pool, roots)
	require.ErrorIs(t, err, ErrCannotOpen)
}

// One damaged row does not hold the installation down.
func TestOneDamagedRowDoesNotStopTheStart(t *testing.T) {
	f := newMoveFixture(t, 5)
	ctx := context.Background()
	_, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	roots := map[string]objcrypt.RootWrapper{ProviderRing: f.ring, "transit": f.other}
	refuse := func(ids ...objectids.ProjectID) {
		f.other.mu.Lock()
		defer f.other.mu.Unlock()
		f.other.rowRefused = map[objectids.ProjectID]bool{}
		for _, id := range ids {
			f.other.rowRefused[id] = true
		}
	}

	// The first sampled rows are refused, one of the three opens: fine, and the
	// refused ones are named. Which rows are sampled is by project id.
	sorted := slices.SortedFunc(slices.Values(f.projects), func(a, b objectids.ProjectID) int { return strings.Compare(a.String(), b.String()) })
	refuse(sorted[0], sorted[1])
	result, err := StartCheck(ctx, f.pool, roots)
	require.NoError(t, err)
	require.Equal(t, 1, result.Opened)
	require.Len(t, result.Damaged, 2)
	require.Equal(t, sorted[0], result.Damaged[0].Project)
	require.Equal(t, "transit", result.Damaged[0].Provider)
	require.Equal(t, uint32(1), result.Damaged[0].Version)
	require.False(t, result.Degraded())

	// None of the three opens: the key itself is wrong, and that is fatal.
	refuse(sorted[0], sorted[1], sorted[2])
	_, err = StartCheck(ctx, f.pool, roots)
	require.ErrorIs(t, err, ErrCannotOpen)
	require.ErrorIs(t, err, objectroots.ErrRowRefused)

	// Only the fourth and fifth are damaged: they are not sampled, the start is quiet.
	refuse(sorted[3], sorted[4])
	result, err = StartCheck(ctx, f.pool, roots)
	require.NoError(t, err)
	require.Empty(t, result.Damaged)

	// The root itself refuses (key gone, no right): fatal even though a row would open.
	refuse()
	f.other.mu.Lock()
	f.other.unwrapErr = objectroots.NewError(objectroots.ErrRefused, "transit", "unwrap", "refused", 403, "")
	f.other.mu.Unlock()
	_, err = StartCheck(ctx, f.pool, roots)
	require.ErrorIs(t, err, ErrCannotOpen)
	require.NotErrorIs(t, err, objectroots.ErrRowRefused)
}

// A single stored key that does not open is the whole installation: nothing
// here can read what is stored, so the start is refused, as it was with the ring.
// The same key beside another group that opens is one damaged project.
func TestASingleKeyThatDoesNotOpenStopsTheStartUnlessAnotherOpens(t *testing.T) {
	f := newMoveFixture(t, 1)
	ctx := context.Background()
	_, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	f.other.mu.Lock()
	f.other.rowRefused = map[objectids.ProjectID]bool{f.projects[0]: true}
	f.other.mu.Unlock()
	roots := map[string]objcrypt.RootWrapper{ProviderRing: f.ring, "transit": f.other}
	result, err := StartCheck(ctx, f.pool, roots)
	require.ErrorIs(t, err, ErrCannotOpen)
	require.ErrorIs(t, err, objectroots.ErrRowRefused)
	require.Len(t, result.Damaged, 1)

	// Two projects, one on each root: the one on the ring opens.
	g := newMoveFixture(t, 2)
	opts := g.options("transit")
	opts.MaxRows = 1
	_, err = Rewrap(ctx, g.pool, opts)
	require.NoError(t, err)
	var guid string
	require.NoError(t, g.pool.QueryRow(ctx, `SELECT project_guid::text FROM elitea_storage.project_keys WHERE provider = 'transit'`).Scan(&guid))
	damaged, err := objectids.ParseProjectID(guid)
	require.NoError(t, err)
	g.other.mu.Lock()
	g.other.rowRefused = map[objectids.ProjectID]bool{damaged: true}
	g.other.mu.Unlock()
	result, err = StartCheck(ctx, g.pool, map[string]objcrypt.RootWrapper{ProviderRing: g.ring, "transit": g.other})
	require.NoError(t, err)
	require.Equal(t, 1, result.Opened)
	require.Equal(t, []DamagedRow{{Provider: "transit", RootKeyID: "transit:v1", Project: damaged, Version: 1}}, result.Damaged)

	// Two keys under one root key, both refused: that is the key, and it is fatal.
	h := newMoveFixture(t, 2)
	_, err = Rewrap(ctx, h.pool, h.options("transit"))
	require.NoError(t, err)
	h.other.mu.Lock()
	h.other.rowRefused = map[objectids.ProjectID]bool{h.projects[0]: true, h.projects[1]: true}
	h.other.mu.Unlock()
	_, err = StartCheck(ctx, h.pool, map[string]objcrypt.RootWrapper{ProviderRing: h.ring, "transit": h.other})
	require.ErrorIs(t, err, ErrCannotOpen)
}

// A ring row that does not open is a row too.
func TestADamagedRingRowDoesNotStopTheStart(t *testing.T) {
	f := newMoveFixture(t, 3)
	ctx := context.Background()
	var guid string
	require.NoError(t, f.pool.QueryRow(ctx, `SELECT project_guid::text FROM elitea_storage.project_keys ORDER BY project_guid LIMIT 1`).Scan(&guid))
	_, err := f.pool.Exec(ctx, `UPDATE elitea_storage.project_keys SET wrapped_kek = set_byte(wrapped_kek, 20, get_byte(wrapped_kek, 20) # 255) WHERE project_guid = $1::uuid`, guid)
	require.NoError(t, err)
	result, err := StartCheck(ctx, f.pool, map[string]objcrypt.RootWrapper{ProviderRing: f.ring})
	require.NoError(t, err)
	require.Equal(t, 1, result.Opened)
	require.Len(t, result.Damaged, 1)
	require.Equal(t, guid, result.Damaged[0].Project.String())
}

// Every group is looked at: the providers that sort last are not cut off.
func TestEveryGroupOfEveryProviderIsChecked(t *testing.T) {
	f := newMoveFixture(t, 4)
	ctx := context.Background()
	_, err := Rewrap(ctx, f.pool, f.options("transit"))
	require.NoError(t, err)
	for i, id := range []string{"transit:v1", "transit:v2", "transit:v3", "transit:v4"} {
		_, err = f.pool.Exec(ctx, `UPDATE elitea_storage.project_keys SET root_key_id = $2 WHERE project_guid = $1`, f.projects[i], id)
		require.NoError(t, err)
	}
	// One project goes back to the ring, which sorts before.
	_, err = Rewrap(ctx, f.pool, RewrapOptions{To: ProviderRing, Roots: f.options(ProviderRing).Roots, BatchSize: 1, MaxRows: 1, Principal: "x", Audit: f.audit})
	require.NoError(t, err)
	result, err := StartCheck(ctx, f.pool, map[string]objcrypt.RootWrapper{ProviderRing: f.ring, "transit": f.other})
	require.NoError(t, err)
	require.Equal(t, StartCheckResult{Keys: 4, Groups: 4, Opened: 4}, result)
}

func TestTheCheckPassesWithNoStoredKey(t *testing.T) {
	db := dbtest.New(t)
	result, err := StartCheck(context.Background(), db.Pool, map[string]objcrypt.RootWrapper{})
	require.NoError(t, err)
	require.Equal(t, StartCheckResult{}, result)
}
