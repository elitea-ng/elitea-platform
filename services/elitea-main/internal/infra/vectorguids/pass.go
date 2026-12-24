package vectorguids

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
)

const (
	// stampBatch is how many points one call writes. The vector service
	// lowers a larger value to its own bound.
	stampBatch = 2000
	// pause is how long the pass waits between two calls that write, so a
	// large store is not written to at full speed. 2000 points per 100 ms and
	// call is at most 20,000 points per second; the calls themselves take
	// time too.
	pause = 100 * time.Millisecond
	// callTimeout bounds one call.
	callTimeout = 2 * time.Minute
	// rounds is how often a project's groups are compared and written again
	// before it is reported as not done: a point written by a server of the
	// previous release while the pass runs is found by the next round.
	rounds = 3
	// fullEvery is how often a project is compared in full, with nothing known
	// to be missing: every group, with the owner read again from the database.
	// Between two comparisons a project is looked at only when the cheap check
	// finds a point without a project key. A project's comparison is moved by
	// up to two hours, from its number, so a store that was filled at once is
	// not compared at once every day.
	fullEvery = 24 * time.Hour
	// lockKey is the advisory lock that keeps two passes apart, whoever starts
	// them (the routine, `--run`).
	lockKey = 0x4a47554944 // "JGUID"
)

// ErrPassRunning is returned when another pass holds the lock.
var ErrPassRunning = errors.New("vector guids: another pass is running")

// Vectors is the part of elitea-vector the pass uses. It is the administrator
// identity's connection (gRPC over mutual TLS).
type Vectors interface {
	ListGuidKeyWork(ctx context.Context, in *vectorv1.ListGuidKeyWorkRequest, opts ...grpc.CallOption) (*vectorv1.ListGuidKeyWorkResponse, error)
	StampGuidKeys(ctx context.Context, in *vectorv1.StampGuidKeysRequest, opts ...grpc.CallOption) (*vectorv1.StampGuidKeysResponse, error)
	ListUnstampedProjects(ctx context.Context, in *vectorv1.ListUnstampedProjectsRequest, opts ...grpc.CallOption) (*vectorv1.ListUnstampedProjectsResponse, error)
}

// Job adds the GUID keys to the points of the vector store.
type Job struct {
	pool     *pgxpool.Pool
	vectors  Vectors
	resolver *Resolver
	logger   *slog.Logger
	// batch and wait are the bounds on the load; the tests lower them.
	batch uint32
	wait  time.Duration
	// full is how often a project is compared in full.
	full time.Duration
}

// New builds the job. It writes nothing until Pass runs.
func New(pool *pgxpool.Pool, vectors Vectors, logger *slog.Logger) *Job {
	if logger == nil {
		logger = slog.Default()
	}
	return &Job{pool: pool, vectors: vectors, resolver: NewResolver(pool), logger: logger, batch: stampBatch, wait: pause, full: fullEvery}
}

type live struct {
	id   int64
	guid string
}

// Options change one pass.
type Options struct {
	// Since asks for a comparison that started at Since or later of every
	// project: a project whose last comparison is older is compared again,
	// whatever else is known. The switch passes the moment the last server of
	// the previous release stopped.
	Since time.Time
}

// Pass is PassWith with no options: what the routine runs.
func (j *Job) Pass(ctx context.Context) error { return j.PassWith(ctx, Options{}) }

// PassWith brings every point of every project to hold the right GUID keys,
// and ends with a comparison: for each project it compares every group of
// points with the GUIDs of the database, and finds nothing to write, or only
// points whose toolkit or agent no longer exists.
//
// Cost when nothing changed: one cheap check per collection (the projects that
// hold a point without a project key), and a full comparison of a project once
// in a day. A point written by a server of the previous release has no project
// key, so the cheap check finds it.
//
// It can be stopped at any point and run again, also on another replica: the
// vector store shows what is left, and the state tables the projects that are
// done. A failure of one project does not stop the others.
func (j *Job) PassWith(ctx context.Context, options Options) error {
	conn, err := j.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("vector guids: %w", err)
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, int64(lockKey)).Scan(&locked); err != nil {
		return fmt.Errorf("vector guids: lock: %w", err)
	}
	if !locked {
		return ErrPassRunning
	}
	defer func() {
		// The lock belongs to this session: a context that ended must not
		// leave it behind in the pool.
		unlock, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _ = conn.Exec(unlock, `SELECT pg_advisory_unlock($1)`, int64(lockKey))
	}()

	if _, err := j.pool.Exec(ctx, `
INSERT INTO elitea_runtime.vector_guid_pass AS p (singleton, started_at) VALUES (true, clock_timestamp())
ON CONFLICT (singleton) DO UPDATE
   SET started_at = CASE WHEN p.finished_at IS NULL OR p.finished_at < p.started_at THEN p.started_at ELSE clock_timestamp() END,
       updated_at = clock_timestamp()`); err != nil {
		return fmt.Errorf("vector guids: start the pass: %w", err)
	}
	// The state of a project that is gone means nothing now.
	if _, err := j.pool.Exec(ctx, `
DELETE FROM elitea_runtime.vector_guid_projects AS s
 WHERE NOT EXISTS (SELECT 1 FROM centry.project WHERE id = s.project_id)`); err != nil {
		return fmt.Errorf("vector guids: %w", err)
	}

	var failures []error
	// The cheap check: which projects hold a point without a project key. If it
	// cannot be answered whole, every project is compared.
	unstamped, all, err := j.unstamped(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		failures = append(failures, err)
		all = true
	}
	var wanted []int64
	for id := range unstamped {
		wanted = append(wanted, id)
	}
	var since *time.Time
	if !options.Since.IsZero() {
		since = &options.Since
	}
	rows, err := j.pool.Query(ctx, `
SELECT p.id::bigint, p.uuid::text FROM centry.project AS p
  LEFT JOIN elitea_runtime.vector_guid_projects AS s ON s.project_id = p.id
 WHERE $1::boolean OR p.id = ANY($2::bigint[])
    OR s.project_id IS NULL OR s.guid <> p.uuid OR s.last_error <> '' OR s.verified_started_at IS NULL
    OR s.verified_started_at < clock_timestamp() - $3::interval - (p.id % 120) * interval '1 minute'
    OR ($4::timestamptz IS NOT NULL AND s.verified_started_at < $4::timestamptz)
 ORDER BY p.id`, all, wanted, j.full, since)
	if err != nil {
		return fmt.Errorf("vector guids: list the projects: %w", err)
	}
	projects, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (live, error) {
		var p live
		return p, row.Scan(&p.id, &p.guid)
	})
	if err != nil {
		return fmt.Errorf("vector guids: list the projects: %w", err)
	}
	for _, project := range projects {
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		if err := j.project(ctx, project); err != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			failures = append(failures, fmt.Errorf("project %d: %w", project.id, err))
		}
	}
	if err := j.orphans(ctx, unstamped); err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		failures = append(failures, err)
	}
	if _, err := j.pool.Exec(ctx, `UPDATE elitea_runtime.vector_guid_pass SET finished_at = clock_timestamp(), updated_at = clock_timestamp() WHERE singleton`); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// project makes one project's points hold their keys and records the result.
func (j *Job) project(ctx context.Context, p live) (err error) {
	started := time.Now()
	var stamped, unresolved int64
	defer func() {
		message := ""
		if err != nil {
			message = err.Error()
		}
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		verified := &started
		if err != nil {
			verified = nil
		}
		_, recordErr := j.pool.Exec(recordCtx, `
INSERT INTO elitea_runtime.vector_guid_projects AS s (project_id, guid, verified_started_at, stamped, unresolved_points, last_error)
VALUES ($1, $2::uuid, $3, $4, $5, $6)
ON CONFLICT (project_id) DO UPDATE
   SET guid = EXCLUDED.guid, verified_started_at = EXCLUDED.verified_started_at,
       stamped = CASE WHEN s.guid = EXCLUDED.guid THEN s.stamped ELSE 0 END + EXCLUDED.stamped,
       unresolved_points = EXCLUDED.unresolved_points, last_error = EXCLUDED.last_error, updated_at = clock_timestamp()`,
			p.id, p.guid, verified, stamped, unresolved, message)
		if recordErr != nil && err == nil {
			err = recordErr
		}
		if stamped > 0 {
			_, _ = j.pool.Exec(recordCtx, `UPDATE elitea_runtime.vector_guid_pass SET stamped = stamped + $1`, stamped)
		}
	}()

	project, ok, err := j.resolver.Project(ctx, objectids.ProjectIDFromInt64(p.id))
	if err != nil {
		return err
	}
	if !ok {
		return nil // deleted while the pass ran: the next pass drops its state
	}
	// The GUID this pass writes is the one the database holds now.
	p.guid = project.GUID
	// A number whose deletion is still owed may hold the points of the project
	// that was deleted: they are not this project's, and must not get its GUID.
	if owed, err := j.deletionOwed(ctx, project.ID); err != nil {
		return err
	} else if owed {
		return fmt.Errorf("the project number %d belongs to a deletion that has not finished: its points are not given this project's GUID", p.id)
	}

	for round := 1; round <= rounds; round++ {
		// Each round reads the owners again: a toolkit or agent created while
		// the pass ran is one now.
		project.Refresh()
		groups, truncated, err := j.list(ctx, p)
		if err != nil {
			return err
		}
		if truncated {
			return errors.New("the project has more groups of points than elitea-vector lists; it cannot be compared whole")
		}
		var pending, conflicts int
		unresolved = 0
		for _, group := range groups {
			owner, err := j.owner(ctx, project, group)
			if err != nil {
				return err
			}
			check, err := j.check(ctx, p, group, owner)
			if err != nil {
				return err
			}
			groupConflicts := check.GetConflicts()
			if check.GetRemaining() > 0 {
				// A group that needed a write is compared again next round.
				pending++
				n, again, err := j.stamp(ctx, p, group, owner)
				if err != nil {
					return err
				}
				stamped += n
				groupConflicts = again
			}
			conflicts += int(groupConflicts)
			if owner == "" && OwnerOf(group.GetSource()) != NoOwner {
				unresolved += int64(group.GetPoints())
			}
		}
		if pending == 0 {
			if conflicts > 0 {
				return fmt.Errorf("%d points hold the GUID of another project; they are not overwritten", conflicts)
			}
			return nil
		}
		if round < rounds {
			j.logger.InfoContext(ctx, "vector guids: points were written while the project was checked; checking again",
				"project_id", p.id, "groups", pending, "round", round)
		}
	}
	return fmt.Errorf("points of the project still lack their GUID keys after %d rounds", rounds)
}

// owner is the GUID of the owner of a group, read from the database. A group
// whose owner is not found is looked up once more with nothing remembered
// before it counts as one whose owner is gone.
func (j *Job) owner(ctx context.Context, project *Project, group *vectorv1.GuidKeyGroup) (string, error) {
	owner, err := project.Owner(ctx, group.GetSource(), group.GetNamespaceId(), objectids.ToolkitIDFromInt64(group.GetToolkitId()))
	if err != nil || owner != "" || OwnerOf(group.GetSource()) == NoOwner {
		return owner, err
	}
	project.Refresh()
	return project.Owner(ctx, group.GetSource(), group.GetNamespaceId(), objectids.ToolkitIDFromInt64(group.GetToolkitId()))
}

// deletionOwed reports that the journal of project deletions holds an
// unfinished deletion of this number.
func (j *Job) deletionOwed(ctx context.Context, projectID objectids.ProjectID) (bool, error) {
	var owed bool
	err := j.pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM centry.project_deletions WHERE project_id = $1 AND completed_at IS NULL)`, projectID.Int64()).Scan(&owed)
	if err != nil {
		if isMissing(err) {
			return false, nil
		}
		return false, fmt.Errorf("vector guids: read the deletion journal: %w", err)
	}
	return owed, nil
}

func (j *Job) list(ctx context.Context, p live) (groups []*vectorv1.GuidKeyGroup, truncated bool, err error) {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	response, err := j.vectors.ListGuidKeyWork(callCtx, &vectorv1.ListGuidKeyWorkRequest{ProjectId: p.id, ProjectGuid: p.guid})
	if err != nil {
		return nil, false, fmt.Errorf("list the groups of points: %w", err)
	}
	return response.GetGroups(), response.GetTruncated(), nil
}

// check compares one group with the GUIDs and writes nothing.
func (j *Job) check(ctx context.Context, p live, group *vectorv1.GuidKeyGroup, owner string) (*vectorv1.StampGuidKeysResponse, error) {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	response, err := j.vectors.StampGuidKeys(callCtx, &vectorv1.StampGuidKeysRequest{
		ProjectId: p.id, ProjectGuid: p.guid, Group: group, OwnerGuid: owner, CheckOnly: true,
	})
	if err != nil {
		return nil, fmt.Errorf("compare the GUID keys: %w", err)
	}
	return response, nil
}

// stamp writes one group until the service says nothing is left, in batches
// with a pause between them.
func (j *Job) stamp(ctx context.Context, p live, group *vectorv1.GuidKeyGroup, owner string) (written int64, conflicts uint64, err error) {
	for {
		callCtx, cancel := context.WithTimeout(ctx, callTimeout)
		response, err := j.vectors.StampGuidKeys(callCtx, &vectorv1.StampGuidKeysRequest{
			ProjectId: p.id, ProjectGuid: p.guid, Group: group, OwnerGuid: owner, Limit: j.batch,
		})
		cancel()
		if err != nil {
			return written, 0, fmt.Errorf("write the GUID keys: %w", err)
		}
		written += int64(response.GetStamped())
		// Stopped when the group needs nothing more, or when a call wrote
		// nothing (a point that keeps coming back would loop for ever).
		if response.GetRemaining() == 0 || response.GetStamped() == 0 {
			return written, response.GetConflicts(), nil
		}
		select {
		case <-ctx.Done():
			return written, response.GetConflicts(), context.Cause(ctx)
		case <-time.After(j.wait):
		}
	}
}

// unstamped is the cheap check: the projects that hold points without a
// project key, with the number of points. all is true when the answer is cut
// and every project has to be compared.
func (j *Job) unstamped(ctx context.Context) (points map[int64]int64, all bool, err error) {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	response, err := j.vectors.ListUnstampedProjects(callCtx, &vectorv1.ListUnstampedProjectsRequest{})
	if err != nil {
		return nil, true, fmt.Errorf("list the projects with unstamped points: %w", err)
	}
	points = map[int64]int64{}
	for _, one := range response.GetProjects() {
		points[one.GetProjectId()] = int64(one.GetPoints())
	}
	return points, response.GetTruncated(), nil
}

// orphans counts the points of projects that do not exist. They get no GUID.
func (j *Job) orphans(ctx context.Context, unstamped map[int64]int64) error {
	numbers := make([]int64, 0, len(unstamped))
	points := map[int64]int64{}
	for id, n := range unstamped {
		numbers = append(numbers, id)
		points[id] = n
	}
	rows, err := j.pool.Query(ctx, `SELECT id::bigint FROM centry.project WHERE id = ANY($1::bigint[])`, numbers)
	if err != nil {
		return fmt.Errorf("vector guids: %w", err)
	}
	exists, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return fmt.Errorf("vector guids: %w", err)
	}
	for _, id := range exists {
		delete(points, id)
	}
	var total int64
	for _, n := range points {
		total += n
	}
	_, err = j.pool.Exec(ctx, `
UPDATE elitea_runtime.vector_guid_pass SET orphan_projects = $1, orphan_points = $2, updated_at = clock_timestamp()`,
		len(points), total)
	return err
}
