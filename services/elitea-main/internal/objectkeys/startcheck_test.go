package objectkeys

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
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

// startDB answers the sample query of the start check from memory: one group
// per entry, with the sampled rows and the number of rows of the group.
type startDB struct {
	groups  []startGroup
	missing bool // the table does not exist
	queries int
}

type startGroup struct {
	provider, rootKey string
	total             int64
	samples           []sampleKey
}

type sampleKey struct {
	project  objectids.ProjectID
	version  int32
	envelope []byte
}

// censusRows answers the sample query of the start check from memory.
type censusRows struct {
	rows [][]any
	at   int
}

func (r *censusRows) Close()                                       {}
func (r *censusRows) Err() error                                   { return nil }
func (r *censusRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *censusRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *censusRows) TypeMap() *pgtype.Map                         { return nil }
func (r *censusRows) Conn() *pgx.Conn                              { return nil }
func (r *censusRows) RawValues() [][]byte                          { return nil }
func (r *censusRows) Values() ([]any, error)                       { return r.rows[r.at-1], nil }
func (r *censusRows) Next() bool {
	r.at++
	return r.at <= len(r.rows)
}

func (r *censusRows) Scan(dest ...any) error {
	for i, v := range r.rows[r.at-1] {
		switch d := dest[i].(type) {
		case *string:
			*d = v.(string)
		case *int32:
			*d = v.(int32)
		case *int64:
			*d = v.(int64)
		case *[]byte:
			*d = v.([]byte)
		}
	}
	return nil
}

func (d *startDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	d.queries++
	if d.missing {
		return nil, &pgconn.PgError{Code: "42P01"}
	}
	var out [][]any
	for _, g := range d.groups {
		for _, k := range g.samples {
			out = append(out, []any{g.provider, g.rootKey, k.project.String(), k.version, k.envelope, g.total})
		}
	}
	return &censusRows{rows: out}, nil
}

// wrappedBy gives a stored key wrapped by the ring of seed, and the id it names.
func wrappedBy(t *testing.T, seed byte, p objectids.ProjectID) (string, sampleKey, *RingRoot) {
	t.Helper()
	root := ringRoot(t, vaultsealtest.Ring(vaultsealtest.Raw(seed)))
	ref := objcrypt.KeyRef{Project: p, Version: 1}
	wrapped, err := root.Wrap(context.Background(), ref, vaultsealtest.Raw(9))
	require.NoError(t, err)
	return wrapped.RootKeyID, sampleKey{project: p, version: 1, envelope: wrapped.Ciphertext}, root
}

func TestCheckStart(t *testing.T) {
	ctx := context.Background()
	p := project(1)
	kid, stored, root := wrappedBy(t, 1, p)
	_, stored2, _ := wrappedBy(t, 1, project(2))
	roots := map[string]objcrypt.RootWrapper{ProviderRing: root}
	withKey := func() *startDB {
		// Two keys under one root key: a root that opens none of them is wrong,
		// where a root that refuses the only key of a group is one damaged project.
		return &startDB{groups: []startGroup{{provider: ProviderRing, rootKey: kid, total: 2, samples: []sampleKey{stored, stored2}}}}
	}

	t.Run("off with no key starts", func(t *testing.T) {
		requireStarts(t, &startDB{}, ModeOff, roots)
	})
	t.Run("on with no key starts", func(t *testing.T) {
		requireStarts(t, &startDB{}, ModeOn, roots)
	})
	t.Run("off with a key starts, and says how many keys there are", func(t *testing.T) {
		result, err := CheckStart(ctx, withKey(), ModeOff, roots)
		require.NoError(t, err)
		require.EqualValues(t, 2, result.Keys)
		require.Equal(t, 1, result.Opened)
	})
	t.Run("off with a key still refuses a root that cannot open it", func(t *testing.T) {
		other := map[string]objcrypt.RootWrapper{ProviderRing: ringRoot(t, vaultsealtest.Ring(vaultsealtest.Raw(2)))}
		_, err := CheckStart(ctx, withKey(), ModeOff, other)
		require.ErrorIs(t, err, ErrCannotOpen)
		_, err = CheckStart(ctx, withKey(), ModeOff, nil)
		require.ErrorIs(t, err, ErrProvider)
	})
	t.Run("on with a key the root holds starts", func(t *testing.T) {
		requireStarts(t, withKey(), ModeOn, roots)
	})
	t.Run("a root that lacks the root key id is refused", func(t *testing.T) {
		other := map[string]objcrypt.RootWrapper{ProviderRing: ringRoot(t, vaultsealtest.Ring(vaultsealtest.Raw(2)))}
		_, err := CheckStart(ctx, withKey(), ModeOn, other)
		require.ErrorIs(t, err, ErrCannotOpen)
		require.Contains(t, err.Error(), kid)
	})
	t.Run("rows of a provider that has no root here are refused", func(t *testing.T) {
		db := withKey()
		db.groups = append(db.groups, startGroup{provider: "transit", rootKey: "transit:v1", total: 1, samples: []sampleKey{stored}})
		_, err := CheckStart(ctx, db, ModeOn, roots)
		require.ErrorIs(t, err, ErrProvider)
	})
	t.Run("a table that does not exist has no key", func(t *testing.T) {
		requireStarts(t, &startDB{missing: true}, ModeOff, roots)
	})
	t.Run("a setting that is neither off nor on is refused", func(t *testing.T) {
		_, err := CheckStart(ctx, &startDB{}, Mode("strict"), roots)
		require.Error(t, err)
	})
	t.Run("the error never carries the key", func(t *testing.T) {
		other := map[string]objcrypt.RootWrapper{ProviderRing: ringRoot(t, vaultsealtest.Ring(vaultsealtest.Raw(2)))}
		_, err := CheckStart(ctx, withKey(), ModeOn, other)
		require.NotContains(t, err.Error(), string(vaultsealtest.Raw(9)))
		require.NotContains(t, err.Error(), string(stored.envelope))
	})
}

// requireStarts checks that CheckStart lets the process start.
func requireStarts(t *testing.T, db CensusDB, mode Mode, roots map[string]objcrypt.RootWrapper) {
	t.Helper()
	_, err := CheckStart(context.Background(), db, mode, roots)
	require.NoError(t, err)
}

func TestTheOnlyStoredKeyThatDoesNotOpenStopsTheStart(t *testing.T) {
	_, stored, _ := wrappedBy(t, 1, project(1))
	other := map[string]objcrypt.RootWrapper{ProviderRing: ringRoot(t, vaultsealtest.Ring(vaultsealtest.Raw(2)))}
	db := &startDB{groups: []startGroup{{provider: ProviderRing, rootKey: "k1", total: 1, samples: []sampleKey{stored}}}}
	result, err := CheckStart(context.Background(), db, ModeOn, other)
	require.ErrorIs(t, err, ErrCannotOpen, "one key is all the keys there are")
	require.Len(t, result.Damaged, 1)
}

// One damaged key beside a group that opens is listed, and the start goes on.
func TestADamagedKeyBesideKeysThatOpenIsListed(t *testing.T) {
	kid, good, root := wrappedBy(t, 1, project(1))
	_, bad, _ := wrappedBy(t, 5, project(2))
	db := &startDB{groups: []startGroup{
		{provider: ProviderRing, rootKey: kid, total: 1, samples: []sampleKey{good}},
		{provider: ProviderRing, rootKey: "k2", total: 1, samples: []sampleKey{bad}},
	}}
	result, err := CheckStart(context.Background(), db, ModeOn, map[string]objcrypt.RootWrapper{ProviderRing: root})
	require.NoError(t, err)
	require.Equal(t, 1, result.Opened)
	require.Len(t, result.Damaged, 1)
}

// echoRoot wraps by remembering the key. It opens it as it was, or as other bytes,
// and it binds the wrapping to the project unless unbound is set (a Transit key
// without derived=true does not).
type echoRoot struct {
	key     *[]byte
	ref     *objcrypt.KeyRef
	other   bool
	unbound bool
}

func (echoRoot) KeyID() string { return "echo:v1" }
func (r echoRoot) Wrap(_ context.Context, ref objcrypt.KeyRef, key []byte) (objcrypt.WrappedKey, error) {
	*r.key = append([]byte(nil), key...)
	*r.ref = ref
	return objcrypt.WrappedKey{RootKeyID: "echo:v1", Ciphertext: []byte("x")}, nil
}
func (r echoRoot) Unwrap(_ context.Context, ref objcrypt.KeyRef, _ objcrypt.WrappedKey) ([]byte, error) {
	if !r.unbound && ref != *r.ref {
		return nil, objectroots.NewError(objectroots.ErrRowRefused, "echo", "unwrap", "not for this project", 400, "")
	}
	out := append([]byte(nil), *r.key...)
	if r.other {
		out[0] ^= 1
	}
	return out, nil
}

func newEcho() echoRoot { return echoRoot{key: new([]byte), ref: new(objcrypt.KeyRef)} }

func TestProbeTargetWrapsOpensAndBindsTheProbe(t *testing.T) {
	ctx := context.Background()
	id, err := ProbeTarget(ctx, newEcho())
	require.NoError(t, err)
	require.Equal(t, "echo:v1", id)

	other := newEcho()
	other.other = true
	_, err = ProbeTarget(ctx, other)
	require.Error(t, err, "a root that opens its own probe as other bytes is not shown as ready")

	// A root that opens the probe for another project does not bind the wrapping.
	unbound := newEcho()
	unbound.unbound = true
	_, err = ProbeTarget(ctx, unbound)
	require.ErrorIs(t, err, objectroots.ErrMisconfigured)
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.Contains(t, err.Error(), "derived=true")
}
