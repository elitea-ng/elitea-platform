package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/guidnames"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/storagefactory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/vectorclient"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/vectorguids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/stored"
)

func init() {
	// Stored is step B6.5. The constructor does no I/O: a converted or a fresh
	// deployment makes it and does not call it.
	factories.Stored = func(e *upgradeEnv) (upgrade.StoredObjects, error) { return &storedPart{env: e}, nil }
}

// The settings of the elitea-vector client are the ones elitea-main reads
// (cmd/elitea-main/vector_client_config.go). Without a target the deployment has
// no vector store and the vector pass is skipped.
const (
	vectorTargetEnv     = "ELITEA_VECTOR_GRPC_TARGET"
	vectorClientCertEnv = "ELITEA_VECTOR_GRPC_CLIENT_CERT_FILE"
	vectorClientKeyEnv  = "ELITEA_VECTOR_GRPC_CLIENT_KEY_FILE"
	vectorCAFileEnv     = "ELITEA_VECTOR_GRPC_CA_FILE"
	vectorServerNameEnv = "ELITEA_VECTOR_GRPC_SERVER_NAME"
)

// storedPoolConns bounds the pool of the pass: 32 object workers, the vector
// workers and the status reads.
const storedPoolConns = 48

// storedPart is upgrade.StoredObjects on the real database, store and vector
// service. It works on the copy.
type storedPart struct {
	env *upgradeEnv
}

func (s *storedPart) Run(ctx context.Context, env upgrade.Env, in upgrade.StoredObjectsInput) error {
	main, ok := env.Run.Main()
	if !ok {
		return errors.New("stored objects: the run has no main database")
	}
	// A DeepWiki with a database of its own keeps the ids of its wikis there; the
	// pass reads them from the copy of that database (nothing is converted yet).
	wikiDatabase := deepWikiDatabase(env.Run, upgrade.OnCopy)
	res, err := openStored(ctx, s.env.Lookup, env.Log, main.Physical(upgrade.OnCopy), wikiDatabase, true)
	if err != nil {
		return err
	}
	defer res.close()
	r := &stored.Runner{Objects: res.objectPass(), Vectors: res.vectorPass()}
	// No object store means no object to copy and no upload address to wait for.
	r.NoObjectStore = !artifactsEnabled(s.env.Lookup)
	return r.Run(ctx, env, in)
}

// deepWikiDatabase is the database of DeepWiki when the service keeps its tables
// apart from the main database, and empty when it shares it.
func deepWikiDatabase(run upgrade.Run, place upgrade.Place) string {
	for _, d := range run.Databases {
		if d.Role == upgrade.RoleDeepWiki {
			return d.Physical(place)
		}
	}
	return ""
}

// storedResources are the connections of one call.
type storedResources struct {
	pool    *pgxpool.Pool
	set     *guidnames.Set
	vectors *vectorclient.Client
	job     *vectorguids.Job
	log     *slog.Logger
	closers []func()
}

func (r *storedResources) close() {
	for i := len(r.closers) - 1; i >= 0; i-- {
		r.closers[i]()
	}
}

// openStored opens the pool of the named database, the object stores and, when a
// target is set, the vector client. copies is true for the pass: every physical
// store is wrapped, in the mode that copies. Without it the stores are not
// wrapped (a count, or the clean-up).
//
// wikiDatabase is the database of DeepWiki when the service keeps its tables
// apart; it is empty when DeepWiki shares the main database.
func openStored(ctx context.Context, lookup func(string) (string, bool), log *slog.Logger, database, wikiDatabase string, copies bool) (*storedResources, error) {
	r := &storedResources{log: log}
	pool, err := openPool(ctx, lookup, upgrade.EnvMainDatabaseURL, database)
	if err != nil {
		return nil, err
	}
	r.pool = pool
	r.closers = append(r.closers, pool.Close)
	if copies && artifactsEnabled(lookup) {
		cfg, err := storage.ConfigFromEnv(lookup)
		if err != nil {
			r.close()
			return nil, fmt.Errorf("stored objects: the storage settings: %w", err)
		}
		r.set = guidnames.NewSet(pool, guidnames.ModeCopy, log)
		for _, physical := range storagefactory.Physical(cfg, lookup) {
			if _, err := storagefactory.New(ctx, physical, r.set); err != nil {
				r.close()
				return nil, fmt.Errorf("stored objects: open the object store %q: %w", physical.Container, err)
			}
		}
	}
	client, err := openVectorClient(lookup, log)
	if err != nil {
		r.close()
		return nil, err
	}
	if client != nil {
		r.vectors = client
		r.closers = append(r.closers, func() { _ = client.Close() })
		r.job = vectorguids.New(pool, client.Vectors(), log)
		if wikiDatabase != "" {
			wikiPool, err := openPool(ctx, lookup, upgrade.EnvDeepWikiDatabaseURL, wikiDatabase)
			if err != nil {
				r.close()
				return nil, err
			}
			r.closers = append(r.closers, wikiPool.Close)
			r.job.WithWikiPool(wikiPool)
		}
	}
	return r, nil
}

// artifactsEnabled is the rule of elitea-main for its object store: it is on
// unless ELITEA_ARTIFACTS_ENABLED is "false". A deployment without it has no
// stored object to copy.
func artifactsEnabled(lookup func(string) (string, bool)) bool {
	v, _ := lookup("ELITEA_ARTIFACTS_ENABLED")
	return strings.TrimSpace(v) != "false"
}

// openPool opens a pool on the named database with the role of the URL in the
// setting. The error never holds the DSN.
func openPool(ctx context.Context, lookup func(string) (string, bool), setting, database string) (*pgxpool.Pool, error) {
	dsn, ok := lookup(setting)
	if !ok || dsn == "" {
		return nil, fmt.Errorf("%w: %s is required", upgrade.ErrUsage, setting)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("%w: %s is not a valid PostgreSQL URL", upgrade.ErrUsage, setting)
	}
	cfg.ConnConfig.Database = database
	cfg.MaxConns = storedPoolConns
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open the database %q: %w", database, err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to the database %q: %w", database, err)
	}
	return pool, nil
}

// openVectorClient reads the same five settings as elitea-main. It answers nil
// when no target is set. Material beside no target is an error: it is named and
// never read.
func openVectorClient(lookup func(string) (string, bool), log *slog.Logger) (*vectorclient.Client, error) {
	get := func(key string) string {
		value, _ := lookup(key)
		return strings.TrimSpace(value)
	}
	cfg := vectorclient.Config{
		Target:         get(vectorTargetEnv),
		ClientCertFile: get(vectorClientCertEnv),
		ClientKeyFile:  get(vectorClientKeyEnv),
		CAFile:         get(vectorCAFileEnv),
		ServerName:     get(vectorServerNameEnv),
	}
	if cfg.Target == "" {
		for _, key := range []string{vectorClientCertEnv, vectorClientKeyEnv, vectorCAFileEnv, vectorServerNameEnv} {
			if get(key) != "" {
				return nil, fmt.Errorf("%w: %s is set but %s is not", upgrade.ErrUsage, key, vectorTargetEnv)
			}
		}
		return nil, nil
	}
	client, err := vectorclient.New(cfg, log)
	if err != nil {
		return nil, fmt.Errorf("stored objects: open the elitea-vector client: %w", err)
	}
	return client, nil
}

func (r *storedResources) objectPass() stored.Objects { return objectsPass{pool: r.pool, set: r.set} }

func (r *storedResources) vectorPass() stored.Vectors {
	if r.job == nil {
		return nil // a nil interface, so the runner skips the vector pass
	}
	return vectorsPass{pool: r.pool, job: r.job}
}

// objectsPass is stored.Objects on the pool of the copy.
type objectsPass struct {
	pool *pgxpool.Pool
	set  *guidnames.Set
}

func (o objectsPass) Projects(ctx context.Context) ([]guidnames.Project, error) {
	return guidnames.Projects(ctx, o.pool)
}

func (o objectsPass) DBTime(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := o.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now)
	return now, err
}

func (o objectsPass) Pass(ctx context.Context, opts guidnames.PassOptions) error {
	return o.set.PassWith(ctx, opts)
}

func (o objectsPass) Status(ctx context.Context) (guidnames.Status, error) {
	return guidnames.ReadStatus(ctx, o.pool)
}

// vectorsPass is stored.Vectors on the pool of the copy.
type vectorsPass struct {
	pool *pgxpool.Pool
	job  *vectorguids.Job
}

func (v vectorsPass) Pass(ctx context.Context, opts vectorguids.Options) error {
	return v.job.PassWith(ctx, opts)
}

func (v vectorsPass) Status(ctx context.Context) (vectorguids.Status, error) {
	return vectorguids.ReadStatus(ctx, v.pool)
}

// storedCounts reads what A2 needs of the stored objects and the vector points:
// how many objects the stores hold under the projects' numbers and how many
// points the vector store holds. The survey saves them with
// stored.SurveyObjects and stored.SurveyPoints. It only reads, and it works on a
// database from before the GUIDs.
func storedCounts(ctx context.Context, lookup func(string) (string, bool), log *slog.Logger, database string) (objects, points int64, err error) {
	res, err := openStored(ctx, lookup, log, database, "", false)
	if err != nil {
		return 0, 0, err
	}
	defer res.close()
	numbers, err := guidnames.ProjectNumbers(ctx, res.pool)
	if err != nil {
		return 0, 0, err
	}
	var physicals []storage.Config
	if artifactsEnabled(lookup) {
		cfg, err := storage.ConfigFromEnv(lookup)
		if err != nil {
			return 0, 0, fmt.Errorf("stored objects: the storage settings: %w", err)
		}
		physicals = storagefactory.Physical(cfg, lookup)
	}
	for _, physical := range physicals {
		raw, err := storagefactory.New(ctx, physical, nil)
		if err != nil {
			return 0, 0, fmt.Errorf("stored objects: open the object store %q: %w", physical.Container, err)
		}
		n, err := guidnames.CountObjects(ctx, raw, physical, numbers)
		if err != nil {
			return 0, 0, err
		}
		objects += n
	}
	if res.vectors != nil {
		points, err = vectorguids.CountPoints(ctx, res.vectors.Vectors(), numbers)
		if err != nil {
			return 0, 0, err
		}
	}
	return objects, points, nil
}
