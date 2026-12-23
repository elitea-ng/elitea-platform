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
	// rounds is how often a project's groups are listed and written again
	// before it is reported as not done: a point written by a server of the
	// previous release while the pass runs is found by the next listing.
	rounds = 3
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
}

// New builds the job. It writes nothing until Pass runs.
func New(pool *pgxpool.Pool, vectors Vectors, logger *slog.Logger) *Job {
	if logger == nil {
		logger = slog.Default()
	}
	return &Job{pool: pool, vectors: vectors, resolver: NewResolver(pool), logger: logger, batch: stampBatch, wait: pause}
}

type live struct {
	id   int64
	guid string
}

// Pass brings every point of every project to hold the GUID keys, and ends
// with a comparison: for each project it lists what still lacks a key, and that
// list is empty, or holds only points whose owner no longer exists.
//
// It can be stopped at any point and run again, also on another replica: the
// vector store shows what is left. A pass that was stopped is continued, and
// skips the projects it had already checked. A failure of one project does not
// stop the others.
func (j *Job) Pass(ctx context.Context) error {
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

	// A pass that did not end is continued: its start stays, and the projects
	// it had checked since then are skipped.
	var since time.Time
	if err := j.pool.QueryRow(ctx, `
INSERT INTO elitea_runtime.vector_guid_pass AS p (singleton, started_at) VALUES (true, clock_timestamp())
ON CONFLICT (singleton) DO UPDATE
   SET started_at = CASE WHEN p.finished_at IS NULL OR p.finished_at < p.started_at THEN p.started_at ELSE clock_timestamp() END,
       updated_at = clock_timestamp()
RETURNING started_at`).Scan(&since); err != nil {
		return fmt.Errorf("vector guids: start the pass: %w", err)
	}
	// The state of a project that is gone means nothing now.
	if _, err := j.pool.Exec(ctx, `
DELETE FROM elitea_runtime.vector_guid_projects AS s
 WHERE NOT EXISTS (SELECT 1 FROM centry.project WHERE id = s.project_id)`); err != nil {
		return fmt.Errorf("vector guids: %w", err)
	}

	rows, err := j.pool.Query(ctx, `
SELECT p.id::bigint, p.uuid::text FROM centry.project AS p
  LEFT JOIN elitea_runtime.vector_guid_projects AS s ON s.project_id = p.id
 WHERE s.project_id IS NULL OR s.guid <> p.uuid OR s.last_error <> '' OR s.verified_started_at IS NULL OR s.verified_started_at < $1
 ORDER BY p.id`, since)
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
	var failures []error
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
	if err := j.orphans(ctx); err != nil {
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

	project, ok, err := j.resolver.Project(ctx, p.id)
	if err != nil {
		return err
	}
	if !ok {
		return nil // deleted while the pass ran: the next pass drops its state
	}
	// The GUID this pass writes is the one the database holds now.
	p.guid = project.GUID

	var pending int
	for round := 1; round <= rounds; round++ {
		groups, err := j.list(ctx, p)
		if err != nil {
			return err
		}
		pending, unresolved = 0, 0
		for _, group := range groups {
			owner, err := project.Owner(ctx, group.GetSource(), group.GetNamespaceId(), group.GetToolkitId())
			if err != nil {
				return err
			}
			// An owner that is gone gets no GUID: the points get the
			// project's key and no other.
			n, remaining, err := j.stamp(ctx, p, group, owner)
			if err != nil {
				return err
			}
			stamped += n
			if remaining > 0 {
				pending++
			}
		}
		// The comparison: what is listed now holds only points that cannot be
		// filled, because their toolkit or agent is gone.
		rest, err := j.list(ctx, p)
		if err != nil {
			return err
		}
		for _, group := range rest {
			owner, err := project.Owner(ctx, group.GetSource(), group.GetNamespaceId(), group.GetToolkitId())
			if err != nil {
				return err
			}
			if owner != "" || OwnerOf(group.GetSource()) == NoOwner {
				pending++
				continue
			}
			unresolved += int64(group.GetPoints())
		}
		if pending == 0 {
			return nil
		}
		if round < rounds {
			j.logger.InfoContext(ctx, "vector guids: points were written while the project was checked; checking again",
				"project_id", p.id, "groups", pending, "round", round)
		}
	}
	return fmt.Errorf("%d groups of points still lack their GUID keys after %d rounds", pending, rounds)
}

func (j *Job) list(ctx context.Context, p live) ([]*vectorv1.GuidKeyGroup, error) {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	response, err := j.vectors.ListGuidKeyWork(callCtx, &vectorv1.ListGuidKeyWorkRequest{ProjectId: p.id, ProjectGuid: p.guid})
	if err != nil {
		return nil, fmt.Errorf("list the points without GUID keys: %w", err)
	}
	return response.GetGroups(), nil
}

// stamp writes one group until the service says nothing is left, in batches
// with a pause between them.
func (j *Job) stamp(ctx context.Context, p live, group *vectorv1.GuidKeyGroup, owner string) (written int64, remaining uint64, err error) {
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
			return written, response.GetRemaining(), nil
		}
		select {
		case <-ctx.Done():
			return written, response.GetRemaining(), context.Cause(ctx)
		case <-time.After(j.wait):
		}
	}
}

// orphans counts the points of projects that do not exist. They get no GUID.
func (j *Job) orphans(ctx context.Context) error {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	response, err := j.vectors.ListUnstampedProjects(callCtx, &vectorv1.ListUnstampedProjectsRequest{})
	if err != nil {
		return fmt.Errorf("list the projects with unstamped points: %w", err)
	}
	numbers := make([]int64, 0, len(response.GetProjects()))
	points := map[int64]int64{}
	for _, one := range response.GetProjects() {
		numbers = append(numbers, one.GetProjectId())
		points[one.GetProjectId()] = int64(one.GetPoints())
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
