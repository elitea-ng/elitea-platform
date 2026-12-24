package guidswitch

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// StableStore keeps one value for each key, the first one that was saved. The
// upgrade passes its ledger (scope stable), so the value outlives a run that is
// started again. The package does not import the upgrade: the command adapts the
// ledger to this.
type StableStore interface {
	// SaveOnce saves value under key when the key has no value, and returns the
	// value that the key holds after the call.
	SaveOnce(ctx context.Context, key, value string) (string, error)
}

// Adopted says what AdoptStableGUIDs did.
type Adopted struct {
	// Kept is how many rows have the GUID that is saved (a first attempt saves it).
	Kept int
	// Restored is how many rows got back the GUID that an earlier attempt saved.
	Restored int
}

// stableObjects are the objects whose GUID must not change from one attempt of
// the upgrade to the next. The stored files and the vector points of an
// earlier attempt carry their GUID in their names, so a project or a team that
// got another GUID in the next copy would lose them (a copy is made again from
// the original after a failure, and the original has no GUIDs of the rows that
// the migrations of the release added).
func stableObjects() []KindSpec {
	var out []KindSpec
	for _, k := range activeKinds() {
		if k.Stable && k.Shared {
			out = append(out, k)
		}
	}
	return out
}

// AdoptStableGUIDs puts back the GUID of each project and each team that an
// earlier attempt saved, and saves the GUID of each one that no attempt saw. It
// runs on the copy after the migrations and before anything reads the GUIDs
// (the map step). A row whose GUID is the saved one is left alone.
//
// One transaction holds the whole change, so a kill leaves the copy as it was.
func AdoptStableGUIDs(ctx context.Context, db interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}, store StableStore) (Adopted, error) {
	var result Adopted
	tx, err := db.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, object := range stableObjects() {
		if exists, err := tableExists(ctx, tx, object.Table); err != nil {
			return result, err
		} else if !exists {
			continue
		}
		rows, err := tx.Query(ctx, `SELECT id, uuid::text FROM `+object.Table+` ORDER BY id`)
		if err != nil {
			return result, fmt.Errorf("read the GUIDs of %s: %w", object.Table, err)
		}
		type row struct {
			id   int64
			guid string
		}
		found, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
			var v row
			err := r.Scan(&v.id, &v.guid)
			return v, err
		})
		if err != nil {
			return result, err
		}
		for _, r := range found {
			key := fmt.Sprintf("%s:%d", object.Name, r.id)
			saved, err := store.SaveOnce(ctx, key, r.guid)
			if err != nil {
				return result, fmt.Errorf("save the GUID of %s: %w", key, err)
			}
			if saved == r.guid {
				result.Kept++
				continue
			}
			if _, err := uuid.Parse(saved); err != nil {
				return result, fmt.Errorf("the saved GUID of %s is not a GUID", key)
			}
			if _, err := tx.Exec(ctx, `UPDATE `+object.Table+` SET uuid = $1::uuid WHERE id = $2`, saved, r.id); err != nil {
				return result, fmt.Errorf("put back the GUID of %s: %w", key, err)
			}
			result.Restored++
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return result, err
	}
	return result, nil
}
