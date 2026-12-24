package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/guidnames"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/storagefactory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/vectorguids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

func init() {
	factories.Cleaner = func(e *upgradeEnv) (upgrade.Cleaner, error) { return &cleanerPart{env: e}, nil }
}

// cleanerPart is "upgrade cleanup" on the real database, store and stream. The
// constructor does no I/O; every connection opens when a part needs it.
//
// The daily job needs the settings of elitea-main: DATABASE_URL (the converted
// database, for the state tables), the storage settings, GATEWAY_NATS_URL with
// the gateway's client files, and the admin DSN for the databases.
type cleanerPart struct {
	env *upgradeEnv
}

func (c *cleanerPart) Cleanup(ctx context.Context, env upgrade.Env) error {
	main, ok := env.Run.Main()
	if !ok {
		return errors.New("clean-up: the run has no main database")
	}
	lookup := c.env.Lookup
	parts := upgrade.CleanParts{
		Objects:   &objectCleaner{lookup: lookup, log: env.Log, database: main.Name, onClose: c.env.OnClose},
		Vectors:   vectorCleaner{lookup: lookup, log: env.Log, db: main.Name},
		Counters:  counterCleaner{},
		Databases: &adminDatabases{lookup: lookup},
	}
	return parts.Cleanup(ctx, env)
}

/* ── objects ───────────────────────────────────────────────────────────── */

// objectCleaner removes old object names and the objects of attempts that did
// not finish, from every physical store. It deletes under one name and never
// wraps the store, so nothing is written to the other name.
type objectCleaner struct {
	lookup   func(string) (string, bool)
	log      *slog.Logger
	database string
	onClose  func(func())

	mu     sync.Mutex
	pool   *pgxpool.Pool
	stores []cleanStore
}

type cleanStore struct {
	cfg storage.Config
	raw storage.ObjectStore
}

// open makes the pool of the converted database and the raw stores, once.
func (o *objectCleaner) open(ctx context.Context) (*pgxpool.Pool, []cleanStore, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.pool != nil {
		return o.pool, o.stores, nil
	}
	cfg, err := storage.ConfigFromEnv(o.lookup)
	if err != nil {
		return nil, nil, fmt.Errorf("the storage settings: %w", err)
	}
	var stores []cleanStore
	for _, physical := range storagefactory.Physical(cfg, o.lookup) {
		raw, err := storagefactory.New(ctx, physical, nil)
		if err != nil {
			return nil, nil, fmt.Errorf("open the object store %q: %w", physical.Container, err)
		}
		stores = append(stores, cleanStore{cfg: physical, raw: raw})
	}
	pool, err := openPool(ctx, o.lookup, upgrade.EnvMainDatabaseURL, o.database)
	if err != nil {
		return nil, nil, err
	}
	o.onClose(pool.Close)
	o.pool, o.stores = pool, stores
	return pool, stores, nil
}

func (o *objectCleaner) LiveGUIDs(ctx context.Context) (map[string]bool, error) {
	pool, _, err := o.open(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, `SELECT DISTINCT guid::text FROM elitea_storage.guid_projects`)
	var guids []string
	if err == nil {
		// pgx reports a missing table while the rows are read, so both are checked.
		guids, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		if isUndefinedTable(err) {
			return nil, upgrade.ErrStateGone // an earlier clean-up dropped them
		}
		return nil, fmt.Errorf("read the project GUIDs of the state table: %w", err)
	}
	out := make(map[string]bool, len(guids))
	for _, g := range guids {
		out[g] = true
	}
	return out, nil
}

func (o *objectCleaner) RemoveOldNames(ctx context.Context) (int64, error) {
	pool, stores, err := o.open(ctx)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, s := range stores {
		done, err := guidnames.RemoveOldNames(ctx, pool, s.raw, s.cfg, o.log)
		total += done.Objects
		if err != nil {
			return total, err
		}
		// The sandbox bundles lie under their own keys (tenant hash, then the
		// project): the ones with a project number are not copied by the
		// upgrade, so they go with the old names.
		swept, err := storage.SweepOldSandboxKeys(ctx, s.raw)
		total += swept
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func (o *objectCleaner) RemoveAbandoned(ctx context.Context, prefixes []string, keep map[string]bool) (int64, error) {
	pool, stores, err := o.open(ctx)
	if err != nil {
		return 0, err
	}
	var guids []uuid.UUID
	kept := map[uuid.UUID]bool{}
	for _, p := range prefixes {
		g, err := uuid.Parse(p)
		if err != nil {
			return 0, fmt.Errorf("a recorded prefix is not a GUID: %w", err)
		}
		guids = append(guids, g)
	}
	for k := range keep {
		if g, err := uuid.Parse(k); err == nil {
			kept[g] = true
		}
	}
	var total int64
	for _, s := range stores {
		n, err := guidnames.RemoveAbandoned(ctx, pool, s.raw, s.cfg, guids, kept, o.log)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func (o *objectCleaner) DropState(ctx context.Context) error {
	pool, _, err := o.open(ctx)
	if err != nil {
		return err
	}
	return guidnames.DropState(ctx, pool)
}

// isUndefinedTable says that err is PostgreSQL's "undefined table" (42P01).
func isUndefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

/* ── vectors ───────────────────────────────────────────────────────────── */

// vectorCleaner is the vector step: it deletes the old points that the upgrade
// copied, and removes the number keys of the toolkit index points. It reads the
// project map of the converted database and calls elitea-vector with the identity
// of the administrator. A deployment with no vector target has no points.
type vectorCleaner struct {
	lookup func(string) (string, bool)
	log    *slog.Logger
	db     string
}

func (v vectorCleaner) RemoveNumberKeys(ctx context.Context) error {
	client, err := openVectorClient(v.lookup, v.log)
	if err != nil {
		return err
	}
	if client == nil {
		return nil
	}
	defer func() { _ = client.Close() }()
	pool, err := openPool(ctx, v.lookup, upgrade.EnvMainDatabaseURL, v.db)
	if err != nil {
		return err
	}
	defer pool.Close()
	err = vectorguids.NewCleaner(pool, client.Vectors(), v.log).RemoveNumberKeys(ctx)
	if errors.Is(err, vectorguids.ErrKept) {
		// The clean-up logs this and goes on: the old points hold space only.
		return fmt.Errorf("%w: %v", upgrade.ErrKeysKept, err)
	}
	return err
}

/* ── counters ──────────────────────────────────────────────────────────── */

// counterCleaner removes the budget counters in the old form, with the identity
// of the gateway. A deployment without GATEWAY_NATS_URL has no counters.
type counterCleaner struct{}

func (counterCleaner) RemoveOldCounters(ctx context.Context) (int, error) {
	counters, closeCounters, err := switchBudgetCounters(true)
	if err != nil {
		return 0, err
	}
	defer closeCounters()
	return guidswitch.PurgeOldFormCounters(ctx, counters)
}

/* ── databases ─────────────────────────────────────────────────────────── */

// adminDatabases lists and drops databases with the admin DSN.
type adminDatabases struct {
	lookup func(string) (string, bool)
}

func (a *adminDatabases) connect(ctx context.Context) (*pgx.Conn, error) {
	dsn, _ := a.lookup(envUpgradeAdminURL)
	if dsn == "" {
		dsn, _ = a.lookup(envUpgradeAdminAlt)
	}
	if dsn == "" {
		return nil, upgrade.Refusef("the clean-up needs an admin DSN (a role that may drop databases); set %s", envUpgradeAdminURL)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("%w: the admin DSN is not a valid PostgreSQL URL", upgrade.ErrUsage)
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect with the admin DSN: %w", err)
	}
	return conn, nil
}

func (a *adminDatabases) Exists(ctx context.Context, name string) (bool, error) {
	conn, err := a.connect(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var found bool
	err = conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&found)
	return found, err
}

func (a *adminDatabases) WithPrefix(ctx context.Context, prefix string) ([]string, error) {
	conn, err := a.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	// left() and not LIKE: the underscore of a name is a wildcard in a pattern.
	rows, err := conn.Query(ctx, `SELECT datname FROM pg_database WHERE left(datname, length($1::text)) = $1::text ORDER BY datname`, prefix)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (a *adminDatabases) Drop(ctx context.Context, name string) error {
	conn, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	_, err = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	return err
}
