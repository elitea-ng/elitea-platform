package guidnames

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Status is the state of the copy in all stores of the deployment.
type Status struct {
	Stores []StoreStatus `json:"stores"`
	// Equal reports that at least one store is registered and that every store
	// is equal.
	Equal bool `json:"equal"`
	// VerifiedSince is the start of the oldest comparison that Equal rests on.
	// A write after the servers' last one cannot be missed only when this is
	// later than that write, so the switch asks EqualSince.
	VerifiedSince *time.Time `json:"verified_since"`
	// Converted reports that the switch to GUIDs is done. There is nothing to
	// compare then, and Equal is false.
	Converted bool `json:"converted"`
}

// EqualSince reports that both lists were compared and found equal after t. The
// switch passes the moment at which all writers had stopped.
func (s Status) EqualSince(t time.Time) bool {
	return s.Equal && s.VerifiedSince != nil && s.VerifiedSince.After(t)
}

// StoreStatus is the state of one physical bucket.
type StoreStatus struct {
	Store          string     `json:"store"`
	Mode           Mode       `json:"mode"`
	PassStartedAt  *time.Time `json:"pass_started_at"`
	PassFinishedAt *time.Time `json:"pass_finished_at"`
	Projects       int64      `json:"projects"`
	EqualProjects  int64      `json:"equal_projects"`
	Objects        int64      `json:"objects"`
	Bytes          int64      `json:"bytes"`
	Copied         int64      `json:"copied"`
	// Pending counts the objects whose two names may differ now.
	Pending int64 `json:"pending"`
	// Failed counts the objects the last pass could not copy.
	Failed int64 `json:"failed"`
	// OpenUploadsUntil is when the last upload URL that was handed out expires.
	OpenUploadsUntil *time.Time `json:"open_uploads_until"`
	// Errors holds the last error of up to 20 projects.
	Errors []ProjectError `json:"errors"`
	Equal  bool           `json:"equal"`

	verifiedSince *time.Time
}

// ProjectError is why a project is not equal.
type ProjectError struct {
	ProjectID int64  `json:"project_id"`
	Error     string `json:"error"`
}

// ReadStatus reads the state tables. It does not look at the stores: a write by
// a server that runs with the setting off is seen by the next pass only.
func ReadStatus(ctx context.Context, pool *pgxpool.Pool) (Status, error) {
	status := Status{Stores: []StoreStatus{}}
	converted, err := Converted(ctx, pool)
	if err != nil {
		return status, fmt.Errorf("guid copies: read the status: %w", err)
	}
	if converted {
		return convertedStatus(ctx, pool)
	}
	rows, err := pool.Query(ctx, `
WITH known AS (
    SELECT s.store, project.id, p.objects, p.bytes, p.copied, p.failed, p.uploads_until, p.clean_started_at,
           COALESCE(p.guid = project.uuid AND p.failed = 0 AND p.clean_started_at > COALESCE(p.uploads_until, '-infinity')
                    AND NOT EXISTS (SELECT 1 FROM elitea_storage.guid_copies AS c
                                     WHERE c.store = p.store AND c.project_id = p.project_id AND c.pending), false) AS equal
      FROM elitea_storage.guid_stores AS s
     CROSS JOIN centry.project AS project
      LEFT JOIN elitea_storage.guid_projects AS p ON p.store = s.store AND p.project_id = project.id
)
SELECT s.store, s.mode, s.pass_started_at, s.pass_finished_at,
       count(known.id), count(known.id) FILTER (WHERE known.equal),
       COALESCE(sum(known.objects), 0)::bigint, COALESCE(sum(known.bytes), 0)::bigint,
       COALESCE(sum(known.copied), 0)::bigint, COALESCE(sum(known.failed), 0)::bigint,
       (SELECT count(*) FROM elitea_storage.guid_copies AS c WHERE c.store = s.store AND c.pending),
       CASE WHEN max(known.uploads_until) > clock_timestamp() THEN max(known.uploads_until) END,
       min(known.clean_started_at),
       s.mode = 'copy' AND s.pass_finished_at IS NOT NULL AND COALESCE(bool_and(known.equal), true)
         AND NOT EXISTS (SELECT 1 FROM elitea_storage.guid_projects AS gone WHERE gone.store = s.store
                            AND NOT EXISTS (SELECT 1 FROM centry.project WHERE id = gone.project_id))
  FROM elitea_storage.guid_stores AS s LEFT JOIN known ON known.store = s.store
 GROUP BY s.store ORDER BY s.store`)
	if err != nil {
		return status, fmt.Errorf("guid copies: read the status: %w", err)
	}
	if status.Stores, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (StoreStatus, error) {
		one := StoreStatus{Errors: []ProjectError{}}
		return one, row.Scan(&one.Store, &one.Mode, &one.PassStartedAt, &one.PassFinishedAt, &one.Projects, &one.EqualProjects,
			&one.Objects, &one.Bytes, &one.Copied, &one.Failed, &one.Pending, &one.OpenUploadsUntil, &one.verifiedSince, &one.Equal)
	}); err != nil {
		return status, fmt.Errorf("guid copies: read the status: %w", err)
	}
	status.Equal = len(status.Stores) > 0
	for i := range status.Stores {
		one := &status.Stores[i]
		status.Equal = status.Equal && one.Equal
		if one.verifiedSince != nil && (status.VerifiedSince == nil || one.verifiedSince.Before(*status.VerifiedSince)) {
			status.VerifiedSince = one.verifiedSince
		}
		errs, err := pool.Query(ctx, `
SELECT project_id, last_error FROM elitea_storage.guid_projects WHERE store = $1 AND last_error <> '' ORDER BY project_id LIMIT 20`, one.Store)
		if err != nil {
			return status, fmt.Errorf("guid copies: read the errors: %w", err)
		}
		if one.Errors, err = pgx.CollectRows(errs, pgx.RowToStructByPos[ProjectError]); err != nil {
			return status, fmt.Errorf("guid copies: read the errors: %w", err)
		}
	}
	return status, nil
}

// convertedStatus is the status after the switch: the stores that the state
// tables still know, and the number of projects whose old names are not removed
// yet. centry.project.id is a uuid then and cannot be joined to those numbers.
func convertedStatus(ctx context.Context, pool *pgxpool.Pool) (Status, error) {
	status := Status{Stores: []StoreStatus{}, Converted: true}
	rows, err := pool.Query(ctx, `
SELECT s.store, s.mode, s.pass_started_at, s.pass_finished_at,
       (SELECT count(*) FROM elitea_storage.guid_projects AS p WHERE p.store = s.store)
  FROM elitea_storage.guid_stores AS s ORDER BY s.store`)
	if err == nil {
		status.Stores, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (StoreStatus, error) {
			one := StoreStatus{Errors: []ProjectError{}}
			return one, row.Scan(&one.Store, &one.Mode, &one.PassStartedAt, &one.PassFinishedAt, &one.Projects)
		})
	}
	switch {
	case isUndefinedTable(err):
		status.Stores = []StoreStatus{} // the clean-up dropped the tables
	case err != nil:
		return status, fmt.Errorf("guid copies: read the status: %w", err)
	}
	return status, nil
}
