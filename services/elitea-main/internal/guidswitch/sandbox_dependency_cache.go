package guidswitch

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const sandboxDependencyCacheTable = "elitea_runtime.sandbox_dependency_cache"

// sandboxDependencyCacheStep empties the index of the sandbox dependency cache
// (shared 0418). The index is only a cache: a worker that finds no entry
// prepares the dependencies again and records them.
//
// The rows cannot be converted into something that works. A row names its
// bundle by the digest of the bundle, and the bundle lies in object storage
// under a key that holds the tenant and the project. The tenant text and the
// project are GUIDs after the switch, so every key the server builds is a new
// one, and a converted row would point at nothing: its first lookup would miss,
// mark the row stale, and the garbage collector would delete a bundle at the
// new key, which does not exist. Such a row would also hold the cache key for
// a quarter of an hour (a stale row is not overwritten before it is collected).
// Empty rows avoid both.
//
// The columns are not claimed here: tenant_id and project_id are lines of the
// list and the core converts them, on an empty table. The primary key, the four
// indexes and the check "the project is positive" come back by the core like
// those of every other table (the check as "the project is not the nil GUID").
//
// What the step cannot do is delete the old bundles. They lie in the bucket
// sandbox-dependencies under keys of the form <digest of the tenant>/<number>/,
// the object store is not an input of the switch, and no key that a server builds
// after it has that form (the project is a GUID with dashes). Nothing refers to
// them any more; a sweep of the bucket that deletes keys whose project part is
// all digits is the one way to free them (the same keys hold the bundles,
// workspaces and compiled snapshots of every run before the switch).
type sandboxDependencyCacheStep struct{}

func (sandboxDependencyCacheStep) Name() string { return "sandbox-dependency-cache" }

func (sandboxDependencyCacheStep) Units(_ context.Context, _ *Env) ([]Unit, error) {
	return []Unit{{Key: "empty", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		if exists, err := tableExists(ctx, tx, sandboxDependencyCacheTable); err != nil || !exists {
			return map[string]any{"deleted": 0}, err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM `+sandboxDependencyCacheTable)
		if err != nil {
			return nil, fmt.Errorf("empty the sandbox dependency cache index: %w", err)
		}
		return map[string]any{"deleted": tag.RowsAffected()}, nil
	}}}, nil
}
