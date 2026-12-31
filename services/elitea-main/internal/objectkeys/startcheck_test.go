package objectkeys

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

func lookup(value string, set bool) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if name != ModeEnv {
			return "", false
		}
		return value, set
	}
}

func TestModeFromEnv(t *testing.T) {
	for value, want := range map[string]Mode{"": ModeOff, "off": ModeOff, "on": ModeOn} {
		got, err := ModeFromEnv(lookup(value, value != ""))
		require.NoError(t, err, value)
		require.Equal(t, want, got, value)
	}
	got, err := ModeFromEnv(lookup("", false))
	require.NoError(t, err)
	require.Equal(t, ModeOff, got, "unset is off")
	for _, value := range []string{"On", "ON", "true", "1", "strict", "yes", " on", "off "} {
		_, err := ModeFromEnv(lookup(value, true))
		require.Error(t, err, "%q must stop the start, not read as off", value)
		require.Contains(t, err.Error(), ModeEnv)
	}
}

// startDB answers the two statements of the start check from memory.
type startDB struct {
	keys      int64
	providers []string
	rootIDs   []string
	one       map[string]storedKey // by root key id
	missing   bool                 // the table does not exist
	queries   int
}

type storedKey struct {
	project  objectids.ProjectID
	version  int32
	envelope []byte
}

type fakeRow struct{ scan func(dest ...any) error }

func (r fakeRow) Scan(dest ...any) error { return r.scan(dest...) }

func (d *startDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries++
	if d.missing {
		return fakeRow{func(...any) error { return &pgconn.PgError{Code: "42P01"} }}
	}
	if sql == censusSQL {
		return fakeRow{func(dest ...any) error {
			*dest[0].(*int64) = d.keys
			*dest[1].(*[]string) = d.providers
			*dest[2].(*[]string) = d.rootIDs
			return nil
		}}
	}
	return fakeRow{func(dest ...any) error {
		one, ok := d.one[args[0].(string)]
		if !ok {
			return pgx.ErrNoRows
		}
		*dest[0].(*string) = one.project.String()
		*dest[1].(*int32) = one.version
		*dest[2].(*[]byte) = one.envelope
		return nil
	}}
}

func (d *startDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("the start check writes nothing")
}

// wrappedBy gives a stored key wrapped by the ring of seed, and the id it names.
func wrappedBy(t *testing.T, seed byte, p objectids.ProjectID) (string, storedKey, *RingRoot) {
	t.Helper()
	root := ringRoot(t, vaultsealtest.Ring(vaultsealtest.Raw(seed)))
	ref := objcrypt.KeyRef{Project: p, Version: 1}
	wrapped, err := root.Wrap(context.Background(), ref, vaultsealtest.Raw(9))
	require.NoError(t, err)
	return wrapped.RootKeyID, storedKey{project: p, version: 1, envelope: wrapped.Ciphertext}, root
}

func TestCheckStart(t *testing.T) {
	ctx := context.Background()
	p := project(1)
	kid, stored, root := wrappedBy(t, 1, p)
	withKey := func() *startDB {
		return &startDB{keys: 1, providers: []string{ProviderRing}, rootIDs: []string{kid}, one: map[string]storedKey{kid: stored}}
	}

	t.Run("off with no key starts", func(t *testing.T) {
		require.NoError(t, CheckStart(ctx, &startDB{}, ModeOff, ProviderRing, root))
	})
	t.Run("on with no key starts", func(t *testing.T) {
		require.NoError(t, CheckStart(ctx, &startDB{}, ModeOn, ProviderRing, root))
	})
	t.Run("off is refused once a key exists", func(t *testing.T) {
		err := CheckStart(ctx, withKey(), ModeOff, ProviderRing, root)
		require.ErrorIs(t, err, ErrOffWithKeys)
		require.Contains(t, err.Error(), ModeEnv+"=on")
	})
	t.Run("on with a key the root holds starts", func(t *testing.T) {
		require.NoError(t, CheckStart(ctx, withKey(), ModeOn, ProviderRing, root))
	})
	t.Run("a root that lacks the root key id is refused and names it", func(t *testing.T) {
		other := ringRoot(t, vaultsealtest.Ring(vaultsealtest.Raw(2)))
		err := CheckStart(ctx, withKey(), ModeOn, ProviderRing, other)
		require.ErrorIs(t, err, ErrRootKeyUnavailable)
		require.Contains(t, err.Error(), kid)
	})
	t.Run("rows of another provider are refused", func(t *testing.T) {
		db := withKey()
		db.providers = []string{ProviderRing, "transit"}
		require.ErrorIs(t, CheckStart(ctx, db, ModeOn, ProviderRing, root), ErrRowsOfAnotherProvider)
	})
	t.Run("a table that does not exist has no key", func(t *testing.T) {
		require.NoError(t, CheckStart(ctx, &startDB{missing: true}, ModeOff, ProviderRing, root))
	})
	t.Run("a setting that is neither off nor on is refused", func(t *testing.T) {
		require.Error(t, CheckStart(ctx, &startDB{}, Mode("strict"), ProviderRing, root))
	})
	t.Run("the error never carries the key", func(t *testing.T) {
		other := ringRoot(t, vaultsealtest.Ring(vaultsealtest.Raw(2)))
		err := CheckStart(ctx, withKey(), ModeOn, ProviderRing, other)
		require.NotContains(t, err.Error(), string(vaultsealtest.Raw(9)))
		require.NotContains(t, err.Error(), string(stored.envelope))
	})
}
