package objectkeys

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectmetrics"
)

// The bounds of the cache of unwrapped keys.
const (
	// MaxCachedKeys is the default number of keys in memory.
	MaxCachedKeys = 10_000
	// DefaultTTL is how long a key stays in memory after it was read.
	DefaultTTL = 10 * time.Minute
	// MaxTTL is the longest TTL that Options accepts. The deletion of a project
	// counts as finished only after the TTL.
	MaxTTL = time.Hour
)

// The refusals of the store. None carries key material.
var (
	// ErrProjectGone: the project does not exist (any more), so it has no key
	// and gets none.
	ErrProjectGone = errors.New("objectkeys: the project does not exist, so it has no key")
	// ErrUnknownVersion: the project exists and has no key with this version.
	ErrUnknownVersion = errors.New("objectkeys: the project has no key with this version")
	// ErrNoActiveKey: the project has keys and none of them is active, so
	// nothing may be written. A new key is not made: it would hide the fault.
	ErrNoActiveKey = errors.New("objectkeys: no key of the project is active")
	// ErrProvider: the row was wrapped by another provider than the configured one.
	ErrProvider = errors.New("objectkeys: the project key was wrapped by another root provider")
)

// row is one stored key.
type row struct {
	ref      objcrypt.KeyRef
	active   bool
	provider string
	wrapped  objcrypt.WrappedKey
}

// table is the storage of the wrapped keys (postgresTable).
type table interface {
	// active reads the active key of project. Without one it gives errNoKey if
	// the project has no key at all, ErrNoActiveKey if it has others, and
	// ErrProjectGone if the project does not exist.
	active(ctx context.Context, project objectids.ProjectID) (row, error)
	// version reads one key: ErrUnknownVersion or ErrProjectGone without it.
	version(ctx context.Context, ref objcrypt.KeyRef) (row, error)
	// create stores the first key of a project. When the project has a key
	// already, also one that another replica stores right now, it changes nothing.
	create(ctx context.Context, first row) error
}

// errNoKey: the project exists and never had a key.
var errNoKey = errors.New("objectkeys: the project has no key yet")

// Options bound the cache. A zero value takes the default.
type Options struct {
	CacheSize int
	CacheTTL  time.Duration
	// Readable are more roots, by provider name, that can open the rows they
	// wrapped. While keys move from one root to another (Rewrap) the rows of
	// the old provider open with its root here, and new keys use the active
	// root. A row of a provider that is neither the active one nor listed here
	// is refused with ErrProvider.
	Readable map[string]objcrypt.RootWrapper
}

// Store gives out the project keys. It is safe for concurrent use.
type Store struct {
	table    table
	provider string
	root     objcrypt.RootWrapper
	readable map[string]objcrypt.RootWrapper
	ttl      time.Duration
	cache    *cache

	mu    sync.Mutex
	loads map[objectids.ProjectID]*load
}

// load is the lock of one project: one read and unwrap at a time.
type load struct {
	turn    chan struct{} // holds one token while somebody loads
	waiting int
}

// New builds the store over the platform database. provider is the name of root
// in project_keys.provider.
func New(db DB, provider string, root objcrypt.RootWrapper, options Options) (*Store, error) {
	if db == nil {
		return nil, errors.New("objectkeys: a database is required")
	}
	return newStore(postgresTable{db: db}, provider, root, options)
}

func newStore(t table, provider string, root objcrypt.RootWrapper, options Options) (*Store, error) {
	if provider == "" || root == nil {
		return nil, errors.New("objectkeys: a root provider is required")
	}
	if options.CacheSize == 0 {
		options.CacheSize = MaxCachedKeys
	}
	if options.CacheTTL == 0 {
		options.CacheTTL = DefaultTTL
	}
	if options.CacheSize < 0 || options.CacheTTL < 0 || options.CacheTTL > MaxTTL {
		return nil, fmt.Errorf("objectkeys: the cache needs a positive size and a TTL of at most %s", MaxTTL)
	}
	for name, other := range options.Readable {
		if name == "" || name == provider || other == nil {
			return nil, errors.New("objectkeys: a readable root needs its own provider name and a root")
		}
	}
	return &Store{
		table: t, provider: provider, root: root, readable: maps.Clone(options.Readable), ttl: options.CacheTTL,
		cache: newCache(options.CacheSize), loads: map[objectids.ProjectID]*load{},
	}, nil
}

// Close removes every key from memory.
func (s *Store) Close() { s.cache.clear() }

// ForWrite gives the active key of project, and makes the first one when the
// project has none. The caller destroys the key after use.
func (s *Store) ForWrite(ctx context.Context, project objectids.ProjectID) (*objcrypt.ProjectKey, error) {
	if !project.Valid() {
		return nil, ErrProjectGone
	}
	return s.load(ctx, project,
		func() *objcrypt.ProjectKey { return s.cache.getActive(project) },
		func() (row, error) {
			found, err := s.table.active(ctx, project)
			if !errors.Is(err, errNoKey) {
				return found, err
			}
			if err := s.createFirst(ctx, project); err != nil {
				return row{}, err
			}
			// Read back, also after our own insert: when two replicas create the
			// first key at once, both must use the row that won.
			return s.table.active(ctx, project)
		})
}

// ForRead gives the key that an object names. project is the one the caller is
// authorised for, and version comes from the header of the object. It never
// makes a key. The caller destroys the key after use.
func (s *Store) ForRead(ctx context.Context, project objectids.ProjectID, version uint32) (*objcrypt.ProjectKey, error) {
	ref := objcrypt.KeyRef{Project: project, Version: version}
	if !ref.Valid() {
		return nil, ErrUnknownVersion
	}
	return s.load(ctx, project,
		func() *objcrypt.ProjectKey { return s.cache.get(ref) },
		func() (row, error) { return s.table.version(ctx, ref) })
}

func (s *Store) createFirst(ctx context.Context, project objectids.ProjectID) error {
	ref := objcrypt.KeyRef{Project: project, Version: 1}
	key := make([]byte, objcrypt.KeySize)
	defer clear(key)
	if _, err := rand.Read(key); err != nil {
		return fmt.Errorf("objectkeys: make a project key: %w", err)
	}
	wrapped, err := s.root.Wrap(ctx, ref, key)
	if err != nil {
		objectmetrics.ProviderError(ctx, s.provider, "wrap")
		return fmt.Errorf("objectkeys: wrap a project key: %w", err)
	}
	return s.table.create(ctx, row{ref: ref, active: true, provider: s.provider, wrapped: wrapped})
}

// load answers from the cache, or reads and unwraps the key, one caller at a
// time per project. The others wait and then find it in the cache.
func (s *Store) load(ctx context.Context, project objectids.ProjectID, cached func() *objcrypt.ProjectKey, read func() (row, error)) (*objcrypt.ProjectKey, error) {
	if key := cached(); key != nil {
		objectmetrics.KEKCache(ctx, "hit")
		return key, nil
	}
	release, err := s.lock(ctx, project)
	if err != nil {
		return nil, err
	}
	defer release()
	if key := cached(); key != nil {
		objectmetrics.KEKCache(ctx, "hit")
		return key, nil
	}
	objectmetrics.KEKCache(ctx, "miss")
	// The deadline counts from before the read. A key that is deleted after the
	// read is then out of memory at most one TTL after its deletion.
	deadline := time.Now().Add(s.ttl)
	found, err := read()
	if err != nil {
		return nil, err
	}
	root := s.root
	if found.provider != s.provider {
		root = s.readable[found.provider]
		if root == nil {
			return nil, fmt.Errorf("%w: %s, not %s", ErrProvider, found.provider, s.provider)
		}
	}
	began := time.Now()
	raw, err := root.Unwrap(ctx, found.ref, found.wrapped)
	objectmetrics.KEKUnwrap(ctx, found.provider, time.Since(began))
	if err != nil {
		objectmetrics.ProviderError(ctx, found.provider, "unwrap")
		return nil, fmt.Errorf("objectkeys: unwrap a project key: %w", err)
	}
	defer clear(raw)
	key, err := objcrypt.NewProjectKey(found.ref, raw)
	if err != nil {
		return nil, err
	}
	s.cache.put(key, found.active, deadline)
	return key, nil
}

func (s *Store) lock(ctx context.Context, project objectids.ProjectID) (release func(), err error) {
	s.mu.Lock()
	l := s.loads[project]
	if l == nil {
		l = &load{turn: make(chan struct{}, 1)}
		s.loads[project] = l
	}
	l.waiting++
	s.mu.Unlock()
	leave := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if l.waiting--; l.waiting == 0 {
			delete(s.loads, project)
		}
	}
	select {
	case l.turn <- struct{}{}:
		return func() { <-l.turn; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}
