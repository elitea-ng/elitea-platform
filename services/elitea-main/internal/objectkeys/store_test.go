package objectkeys

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

func project(n uint64) objectids.ProjectID {
	return objectids.V4FromTestNumber[objectids.ProjectID](n)
}

// memoryTable is the table in memory, for the rules that need no PostgreSQL.
type memoryTable struct {
	mu    sync.Mutex
	rows  map[objcrypt.KeyRef]row
	gone  bool
	reads int
	hold  time.Duration // how long a read takes
}

func (m *memoryTable) read(ctx context.Context, match func(row) bool, missing error) (row, error) {
	if m.hold > 0 {
		select {
		case <-time.After(m.hold):
		case <-ctx.Done():
			return row{}, ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	if m.gone {
		return row{}, ErrProjectGone
	}
	for _, r := range m.rows {
		if match(r) {
			return r, nil
		}
	}
	return row{}, missing
}

func (m *memoryTable) active(ctx context.Context, p objectids.ProjectID) (row, error) {
	return m.read(ctx, func(r row) bool { return r.ref.Project == p && r.active }, errNoKey)
}

func (m *memoryTable) version(ctx context.Context, ref objcrypt.KeyRef) (row, error) {
	return m.read(ctx, func(r row) bool { return r.ref == ref }, ErrUnknownVersion)
}

func (m *memoryTable) create(_ context.Context, first row) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gone {
		return ErrProjectGone
	}
	if _, ok := m.rows[first.ref]; !ok {
		if m.rows == nil {
			m.rows = map[objcrypt.KeyRef]row{}
		}
		m.rows[first.ref] = first
	}
	return nil
}

// countingRoot counts the unwraps, and how many run at once.
type countingRoot struct {
	objcrypt.RootWrapper
	unwraps, running, most atomic.Int32
}

func (c *countingRoot) Unwrap(ctx context.Context, ref objcrypt.KeyRef, wrapped objcrypt.WrappedKey) ([]byte, error) {
	c.unwraps.Add(1)
	c.most.Store(max(c.most.Load(), c.running.Add(1)))
	defer c.running.Add(-1)
	time.Sleep(time.Millisecond)
	return c.RootWrapper.Unwrap(ctx, ref, wrapped)
}

func ringRoot(t testing.TB, ring *vaultkey.Ring) *RingRoot {
	t.Helper()
	root, err := NewRingRoot(ring)
	require.NoError(t, err)
	return root
}

func testStore(t testing.TB, table table, options Options) (*Store, *countingRoot) {
	t.Helper()
	root := &countingRoot{RootWrapper: ringRoot(t, vaultsealtest.Ring(vaultsealtest.Raw(1)))}
	store, err := newStore(table, ProviderRing, root, options)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	return store, root
}

// same reports whether two keys are the same key: one opens what the other sealed.
func same(t testing.TB, a, b *objcrypt.ProjectKey) bool {
	t.Helper()
	var stored bytes.Buffer
	w, err := objcrypt.NewWriter(&stored, a, objcrypt.ClassArtifacts)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	header, err := objcrypt.ParseHeader(stored.Bytes())
	require.NoError(t, err)
	_, err = objcrypt.Open(header, b, a.Ref().Project, objcrypt.ClassArtifacts)
	return err == nil
}

func TestTheFirstWriteMakesTheKeyAndTheOthersReuseIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		store, root := testStore(t, &memoryTable{}, Options{})
		first, err := store.ForWrite(ctx, project(1))
		require.NoError(t, err)
		require.Equal(t, objcrypt.KeyRef{Project: project(1), Version: 1}, first.Ref())

		again, err := store.ForWrite(ctx, project(1))
		require.NoError(t, err)
		require.True(t, same(t, first, again))
		// The caller destroys its copy, and the cache keeps its own.
		first.Destroy()
		again.Destroy()
		read, err := store.ForRead(ctx, project(1), 1)
		require.NoError(t, err)
		require.EqualValues(t, 1, root.unwraps.Load(), "one unwrap serves writes and reads")

		other, err := store.ForWrite(ctx, project(2))
		require.NoError(t, err)
		require.NotEqual(t, read.Ref(), other.Ref())
	})
}

func TestARowThatAnotherReplicaStoredWins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		shared := &memoryTable{hold: time.Second} // both replicas see "no key" first
		one, _ := testStore(t, shared, Options{})
		two, _ := testStore(t, shared, Options{})
		keys := make([]*objcrypt.ProjectKey, 2)
		var wait sync.WaitGroup
		for i, store := range []*Store{one, two} {
			wait.Go(func() {
				key, err := store.ForWrite(t.Context(), project(1))
				if err != nil {
					t.Error(err)
				}
				keys[i] = key
			})
		}
		wait.Wait()
		require.Len(t, shared.rows, 1)
		require.True(t, same(t, keys[0], keys[1]))
	})
}

func TestOneUnwrapAtATimeForAProject(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, root := testStore(t, &memoryTable{hold: time.Millisecond}, Options{})
		var wait sync.WaitGroup
		for range 50 {
			wait.Go(func() {
				if _, err := store.ForWrite(t.Context(), project(1)); err != nil {
					t.Error(err)
				}
			})
		}
		wait.Wait()
		require.EqualValues(t, 1, root.unwraps.Load())
		require.EqualValues(t, 1, root.most.Load())
		require.Empty(t, store.loads, "a finished load leaves nothing behind")
	})
}

// A caller that gives up does not take the others with it.
func TestACancelledCallerDoesNotFailTheOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, _ := testStore(t, &memoryTable{hold: time.Second}, Options{})
		leaderCtx, cancelLeader := context.WithCancel(t.Context())
		waiterCtx, cancelWaiter := context.WithCancel(t.Context())
		results := make([]error, 3)
		var wait sync.WaitGroup
		for i, ctx := range []context.Context{leaderCtx, waiterCtx, t.Context()} {
			wait.Go(func() { _, results[i] = store.ForWrite(ctx, project(1)) })
			synctest.Wait()
		}
		cancelWaiter()
		cancelLeader()
		wait.Wait()
		require.ErrorIs(t, results[0], context.Canceled)
		require.ErrorIs(t, results[1], context.Canceled)
		require.NoError(t, results[2])
		require.Empty(t, store.loads)
	})
}

func TestAKeyLeavesTheMemoryAfterTheTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		slow := &memoryTable{}
		store, root := testStore(t, slow, Options{})
		_, err := store.ForWrite(ctx, project(1))
		require.NoError(t, err)
		held := store.cache.active[project(1)].key

		// Use does not make it stay longer.
		time.Sleep(DefaultTTL - time.Second)
		_, err = store.ForWrite(ctx, project(1))
		require.NoError(t, err)
		require.EqualValues(t, 1, root.unwraps.Load())
		time.Sleep(2 * time.Second)
		synctest.Wait()
		// Nobody asked, and the key is gone.
		require.Empty(t, store.cache.entries)
		require.Empty(t, store.cache.active)
		_, err = held.Clone()
		require.ErrorIs(t, err, objcrypt.ErrKeyDestroyed)

		// The project was deleted: no key any more.
		slow.gone = true
		_, err = store.ForWrite(ctx, project(1))
		require.ErrorIs(t, err, ErrProjectGone)
	})
}

// The TTL counts from before the read of the row, so a slow read cannot keep a
// key longer than the TTL after the row was deleted.
func TestTheTTLCountsFromTheRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, _ := testStore(t, &memoryTable{hold: 5 * time.Second}, Options{CacheTTL: 8 * time.Second})
		_, err := store.ForWrite(t.Context(), project(1)) // two reads: 10 s
		require.NoError(t, err)
		require.Empty(t, store.cache.entries, "the key expired while it was read")
	})
}

func TestTheCacheIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		store, root := testStore(t, &memoryTable{}, Options{CacheSize: 2})
		for _, n := range []uint64{1, 2, 1, 3} { // 2 is the one that was not used
			_, err := store.ForWrite(ctx, project(n))
			require.NoError(t, err)
		}
		require.Len(t, store.cache.entries, 2)
		require.Len(t, store.cache.active, 2)
		require.Equal(t, 2, store.cache.recent.Len())
		require.Equal(t, 2, store.cache.expiry.Len())
		before := root.unwraps.Load()
		_, err := store.ForWrite(ctx, project(1))
		require.NoError(t, err)
		require.Equal(t, before, root.unwraps.Load())
		_, err = store.ForWrite(ctx, project(2))
		require.NoError(t, err)
		require.Equal(t, before+1, root.unwraps.Load())
	})
}

func TestCloseClearsTheMemory(t *testing.T) {
	store, _ := testStore(t, &memoryTable{}, Options{})
	_, err := store.ForWrite(t.Context(), project(1))
	require.NoError(t, err)
	held := store.cache.active[project(1)].key
	store.Close()
	require.Empty(t, store.cache.entries)
	_, err = held.Clone()
	require.ErrorIs(t, err, objcrypt.ErrKeyDestroyed)
}

func TestAReadNeverMakesAKey(t *testing.T) {
	memory := &memoryTable{}
	store, _ := testStore(t, memory, Options{})
	for _, version := range []uint32{0, 1, 2, objcrypt.MaxKeyVersion + 1} {
		_, err := store.ForRead(t.Context(), project(1), version)
		require.ErrorIs(t, err, ErrUnknownVersion)
	}
	_, err := store.ForRead(t.Context(), objectids.ProjectID{}, 1)
	require.ErrorIs(t, err, ErrUnknownVersion)
	_, err = store.ForWrite(t.Context(), objectids.ProjectID{})
	require.ErrorIs(t, err, ErrProjectGone)
	require.Empty(t, memory.rows)
}

func TestARowOfAnotherProviderIsRefused(t *testing.T) {
	memory := &memoryTable{}
	store, _ := testStore(t, memory, Options{})
	require.NoError(t, memory.create(t.Context(), row{
		ref: objcrypt.KeyRef{Project: project(1), Version: 1}, active: true, provider: "transit",
	}))
	_, err := store.ForWrite(t.Context(), project(1))
	require.ErrorIs(t, err, ErrProvider)
}

func TestOptionsAreChecked(t *testing.T) {
	root := ringRoot(t, vaultsealtest.Ring(vaultsealtest.Raw(1)))
	for _, options := range []Options{{CacheSize: -1}, {CacheTTL: -1}, {CacheTTL: MaxTTL + 1}} {
		_, err := newStore(&memoryTable{}, ProviderRing, root, options)
		require.Error(t, err)
	}
	_, err := New(nil, ProviderRing, root, Options{})
	require.Error(t, err)
	_, err = newStore(&memoryTable{}, "", root, Options{})
	require.Error(t, err)
	_, err = newStore(&memoryTable{}, ProviderRing, nil, Options{})
	require.Error(t, err)
	_, err = NewRingRoot(nil)
	require.Error(t, err)
}

func TestTheRingBindsAKeyToItsProjectAndVersion(t *testing.T) {
	ctx := t.Context()
	secret := bytes.Repeat([]byte{0xab}, objcrypt.KeySize)
	old := ringRoot(t, vaultsealtest.Ring(vaultsealtest.Raw(1)))
	ref := objcrypt.KeyRef{Project: project(1), Version: 1}
	wrapped, err := old.Wrap(ctx, ref, secret)
	require.NoError(t, err)
	require.Equal(t, vaultkey.LegacyKeyID, wrapped.RootKeyID)
	require.Equal(t, vaultkey.LegacyKeyID, old.KeyID())
	require.NotContains(t, string(wrapped.Ciphertext), string(secret))

	key, err := old.Unwrap(ctx, ref, wrapped)
	require.NoError(t, err)
	require.Equal(t, secret, key)
	for _, other := range []objcrypt.KeyRef{{Project: project(2), Version: 1}, {Project: project(1), Version: 2}} {
		_, err := old.Unwrap(ctx, other, wrapped)
		require.ErrorIs(t, err, ErrUnwrap)
	}
	for _, bad := range []objcrypt.KeyRef{{Project: project(1)}, {Version: 1}} {
		_, err := old.Wrap(ctx, bad, secret)
		require.ErrorIs(t, err, objcrypt.ErrInvalidKey)
	}
	_, err = old.Wrap(ctx, ref, secret[:16])
	require.ErrorIs(t, err, objcrypt.ErrInvalidKey)

	// The rotation re-seals through Table, and a ring without the old key opens it.
	rings := map[string][]byte{vaultkey.LegacyKeyID: vaultsealtest.Raw(1), "k2": vaultsealtest.Raw(2)}
	sealer, err := vaultseal.New(vaultsealtest.Keys("k2", rings), Table().Label)
	require.NoError(t, err)
	aad, err := Table().AAD("wrapped_kek", []any{ref.Project.String(), int32(ref.Version)})
	require.NoError(t, err)
	moved, changed, err := sealer.Reseal(wrapped.Ciphertext, aad)
	require.NoError(t, err)
	require.True(t, changed)
	next := ringRoot(t, vaultsealtest.Keys("k2", map[string][]byte{"k2": vaultsealtest.Raw(2)}))
	key, err = next.Unwrap(ctx, ref, objcrypt.WrappedKey{RootKeyID: "k2", Ciphertext: moved})
	require.NoError(t, err)
	require.Equal(t, secret, key)

	// A ring without the key names the key id, and nothing else.
	_, err = old.Unwrap(ctx, ref, objcrypt.WrappedKey{RootKeyID: "k2", Ciphertext: moved})
	require.ErrorIs(t, err, ErrUnwrap)
	var unknown *vaultkey.UnknownKeyIDError
	require.True(t, errors.As(err, &unknown))
	require.Equal(t, "k2", unknown.KeyID)
}

func TestTheTableRefusesAFieldThatIsNoGUID(t *testing.T) {
	require.NoError(t, Table().Validate())
	for _, fields := range [][]any{{"7", int32(1)}, {project(1).String(), "1"}, {int64(7), int32(1)}, nil} {
		_, err := Table().AAD("wrapped_kek", fields)
		require.ErrorIs(t, err, vaultseal.ErrField)
	}
}

// No key material in an error or in a printed value.
func TestNothingPrintsAProjectKey(t *testing.T) {
	memory := &memoryTable{}
	store, _ := testStore(t, memory, Options{})
	key, err := store.ForWrite(t.Context(), project(1))
	require.NoError(t, err)
	ref := key.Ref()
	stored := memory.rows[ref]
	raw, err := store.root.Unwrap(t.Context(), ref, stored.wrapped)
	require.NoError(t, err)

	stored.wrapped.Ciphertext = bytes.Clone(stored.wrapped.Ciphertext)
	stored.wrapped.Ciphertext[20] ^= 1
	memory.rows[ref] = stored
	store.Close()
	_, failed := store.ForWrite(t.Context(), project(1))
	require.ErrorIs(t, failed, ErrUnwrap)

	texts := []string{failed.Error(), fmt.Sprintf("%+v", failed), fmt.Sprintf("%#v", failed)}
	for _, verb := range []string{"%v", "%+v", "%#v", "%x", "%s"} {
		texts = append(texts, fmt.Sprintf(verb, key))
	}
	for _, text := range texts {
		for _, secret := range []string{string(raw), fmt.Sprintf("%x", raw), strings.Trim(fmt.Sprintf("%d", raw), "[]")} {
			require.NotContains(t, strings.ToLower(text), secret)
		}
	}
}
