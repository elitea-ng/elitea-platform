package vectorguids

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
)

// Status is the state of the move to the GUID keys in the vector store.
type Status struct {
	// Equal reports that a pass has ended once and that every project has had a
	// comparison, after its GUID was last read, in which the old points and the
	// moved points of every group were equal; only the groups of an object that
	// is gone are not moved.
	Equal bool `json:"equal"`
	// VerifiedSince is the start of the oldest comparison Equal rests on. A
	// write by a server of the previous release after it can be missed, so the
	// switch asks EqualSince with the moment all writers had stopped.
	VerifiedSince *time.Time `json:"verified_since"`

	PassStartedAt  *time.Time `json:"pass_started_at"`
	PassFinishedAt *time.Time `json:"pass_finished_at"`
	// Projects counts the projects, EqualProjects those with a comparison that
	// is clean.
	Projects      int64 `json:"projects"`
	EqualProjects int64 `json:"equal_projects"`
	// Stamped counts the points the passes wrote (copied, or given their GUID).
	Stamped int64 `json:"stamped"`
	// UnresolvedPoints counts the points whose toolkit, agent or wiki no longer
	// exists (or whose memory label was changed), and the memories whose owner is
	// no person that exists. They are not moved.
	UnresolvedPoints int64 `json:"unresolved_points"`
	// OrphanProjects and OrphanPoints count the projects that no longer exist
	// and still have points, and those points. They are not moved.
	OrphanProjects int64 `json:"orphan_projects"`
	OrphanPoints   int64 `json:"orphan_points"`
	// Errors holds the last error of up to 20 projects.
	Errors []ProjectError `json:"errors"`
	// Proves says in words what Equal rests on and what it does not cover.
	Proves string `json:"proves"`
	// Since and EqualSinceAsked are set when the caller asked about a moment:
	// every project compared completely, with a comparison that started after
	// Since.
	Since           *time.Time `json:"since,omitempty"`
	EqualSinceAsked *bool      `json:"equal_since,omitempty"`
}

// Words for Proves.
const (
	provesNothing = "not complete: at least one project has no clean comparison yet, or the last pass did not end. Read errors and equal_projects."
	provesEqual   = "every project was moved and compared completely, the oldest comparison starting at verified_since. Points that a server of the previous release wrote after that time are not covered. Ask with --since <time the last such server stopped> before the switch."
	provesSince   = "every project was moved and compared completely in a comparison that started after since, so no server that stopped before then can have written a point that is not moved."
	provesTooOld  = "not complete for since: at least one project was last compared before it. Run --run --since with the same time."
)

// Ask records that the caller needs a comparison after t, and says whether it
// has one.
func (s *Status) Ask(t time.Time) bool {
	ok := s.EqualSince(t)
	s.Since, s.EqualSinceAsked = &t, &ok
	switch {
	case ok:
		s.Proves = provesSince
	case s.Equal:
		s.Proves = provesTooOld
	default:
		s.Proves = provesNothing
	}
	return ok
}

// EqualSince reports that every project was compared and found complete after t.
func (s Status) EqualSince(t time.Time) bool {
	return s.Equal && s.VerifiedSince != nil && s.VerifiedSince.After(t)
}

// ProjectError is why a project is not equal.
type ProjectError struct {
	ProjectID int64  `json:"project_id"`
	Error     string `json:"error"`
}

// ReadStatus reads the state tables. It does not look at the vector store: a
// point written by a server of the previous release is seen by the next pass.
func ReadStatus(ctx context.Context, pool *pgxpool.Pool) (Status, error) {
	status := Status{Errors: []ProjectError{}}
	err := pool.QueryRow(ctx, `
WITH known AS (
    SELECT p.id, s.verified_started_at, s.unresolved_points,
           COALESCE(s.guid = p.uuid AND s.last_error = '' AND s.verified_started_at IS NOT NULL, false) AS equal
      FROM centry.project AS p LEFT JOIN elitea_runtime.vector_guid_projects AS s ON s.project_id = p.id
)
SELECT pass.started_at, pass.finished_at, COALESCE(pass.stamped, 0), COALESCE(pass.orphan_projects, 0), COALESCE(pass.orphan_points, 0),
       (SELECT count(*) FROM known), (SELECT count(*) FROM known WHERE equal),
       COALESCE((SELECT sum(unresolved_points) FROM known), 0)::bigint,
       (SELECT min(verified_started_at) FROM known)
  FROM (SELECT 1) AS one
  LEFT JOIN elitea_runtime.vector_guid_pass AS pass ON true`).Scan(
		&status.PassStartedAt, &status.PassFinishedAt, &status.Stamped, &status.OrphanProjects, &status.OrphanPoints,
		&status.Projects, &status.EqualProjects, &status.UnresolvedPoints, &status.VerifiedSince)
	if err != nil {
		return status, fmt.Errorf("vector guids: read the status: %w", err)
	}
	status.Equal = status.PassFinishedAt != nil && status.EqualProjects == status.Projects
	status.Proves = provesNothing
	if status.Equal {
		status.Proves = provesEqual
	}
	rows, err := pool.Query(ctx, `
SELECT project_id, last_error FROM elitea_runtime.vector_guid_projects
 WHERE last_error <> '' AND EXISTS (SELECT 1 FROM centry.project WHERE id = project_id)
 ORDER BY project_id LIMIT 20`)
	if err != nil {
		return status, fmt.Errorf("vector guids: read the errors: %w", err)
	}
	if status.Errors, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ProjectError]); err != nil {
		return status, fmt.Errorf("vector guids: read the errors: %w", err)
	}
	return status, nil
}

// CountPoints counts the old points of the given projects, over every source
// and namespace, with the listing that the pass uses. It only reads.
func CountPoints(ctx context.Context, vectors Vectors, projects []int64) (int64, error) {
	var total int64
	for _, id := range projects {
		callCtx, cancel := context.WithTimeout(ctx, callTimeout)
		response, err := vectors.ListOldKeyGroups(callCtx, &vectorv1.ListOldKeyGroupsRequest{ProjectNumber: wireText(id)})
		cancel()
		if err != nil {
			return 0, fmt.Errorf("vector guids: count the points of project %d: %w", id, err)
		}
		for _, group := range response.GetGroups() {
			total += int64(group.GetPoints())
		}
	}
	return total, nil
}
