package vectorguids

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
)

const (
	// pageSize is how many points one call moves. The vector service lowers a
	// larger value to its own bound.
	pageSize = 512
	// pause is how long the pass waits between two calls that write, so a large
	// store is not written to at full speed.
	pause = 100 * time.Millisecond
	// callTimeout bounds one call.
	callTimeout = 2 * time.Minute
	// rounds is how often a project's groups are compared and moved again before
	// it is reported as not done: a point written by a server of the previous
	// release while the pass runs is found by the next round.
	rounds = 3
	// lockKey is the advisory lock that keeps two passes apart.
	lockKey = 0x4a47554944 // "JGUID"
)

// ErrPassRunning is returned when another pass holds the lock.
var ErrPassRunning = errors.New("vector guids: another pass is running")

// ErrConverted is returned by a pass that finds the projects of its database
// already GUIDs: the upgrade has swapped it, and the points that the pass would
// remove as copies are the ones the platform reads.
var ErrConverted = errors.New("vector guids: the database is converted already; the points are moved before the swap only")

// ErrConflict is returned for a project whose number belongs to a deletion that
// has not finished. Its points are not the project's, and a person has to decide.
var ErrConflict = errors.New("vector guids: the points of a deleted project hold this project's number")

// fastPause is the pause between two writing calls that Options.Fast uses: the
// upgrade runs in a window where the servers are stopped, so the vector store
// has no other load to protect.
const fastPause = 10 * time.Millisecond

// fastWorkers is how many projects Options.Fast moves at the same time.
const fastWorkers = 8

// Job moves the points of the vector store to the GUID keys.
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
	return &Job{pool: pool, vectors: vectors, resolver: NewResolver(pool), logger: logger, batch: pageSize, wait: pause}
}

// WithWikiPool reads the wiki ids from the database of DeepWiki, for a deployment
// whose DeepWiki keeps its tables apart (Resolver.WithWikiPool).
func (j *Job) WithWikiPool(pool *pgxpool.Pool) *Job {
	j.resolver = j.resolver.WithWikiPool(pool)
	return j
}

type live struct {
	id   int64
	guid string
	// seen is true when an earlier attempt ended without an error. Its copies
	// are then complete and are kept; the counts say when they are not.
	seen bool
}

// Options change one pass.
type Options struct {
	// Since asks for a comparison that started at Since or later of every
	// project: a project whose last comparison is older is moved and compared
	// again. The upgrade passes the moment the last server of the previous
	// release stopped.
	Since time.Time
	// Workers is how many projects are moved at the same time. Zero is one.
	Workers int
	// Fast is for the upgrade window: it lowers the pause between calls to 10 ms
	// and, with no Workers given, moves 8 projects at a time.
	Fast bool
	// ProgressEvery is how often the pass logs the points it has written, the
	// speed and the time that is left. Zero logs nothing.
	ProgressEvery time.Duration
	// ExpectedPoints is what the estimate counts against. Zero leaves it out.
	ExpectedPoints int64
}

// Pass is PassWith with no options.
func (j *Job) Pass(ctx context.Context) error { return j.PassWith(ctx, Options{}) }

// PassWith moves the points of every project to the GUID keys and ends with a
// comparison: for each project and group it counts the old points and the moved
// points, and they are equal. A group whose object no longer exists (a deleted
// toolkit, agent or wiki, or a memory label that was changed) or whose owner is no
// person that exists is not moved and is counted as not resolved.
//
// It can be stopped at any point and run again, also on another replica: a
// project that is done is recorded in the state tables, and one that is not is
// moved again whole. Moving writes the same point ids, and the copies of an
// earlier attempt are removed first, so a repeat finds the same result.
//
// It never changes an old point except to give a toolkit index its project GUID,
// so the old platform still finds all its points if the upgrade is returned.
func (j *Job) PassWith(ctx context.Context, options Options) error {
	// The pass removes the copies of an earlier attempt of a project, and after the
	// swap the copies are the points that the platform reads. It refuses to run
	// on a database whose projects are GUIDs already.
	var converted bool
	if err := j.pool.QueryRow(ctx, `
SELECT COALESCE((SELECT a.atttypid = 'uuid'::regtype FROM pg_attribute AS a
                  WHERE a.attrelid = to_regclass('centry.project') AND a.attname = 'id' AND NOT a.attisdropped), false)`).Scan(&converted); err != nil {
		return fmt.Errorf("vector guids: read the type of the project ids: %w", err)
	}
	if converted {
		return ErrConverted
	}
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

	// Which projects hold old points. A store that cannot be listed cannot be
	// moved: the pass stops here.
	old, err := j.oldProjects(ctx)
	if err != nil {
		return err
	}
	var since *time.Time
	if !options.Since.IsZero() {
		since = &options.Since
	}
	rows, err := j.pool.Query(ctx, `
SELECT p.id::bigint, p.uuid::text, COALESCE(s.guid = p.uuid AND s.last_error = '' AND s.verified_started_at IS NOT NULL, false)
  FROM centry.project AS p
  LEFT JOIN elitea_runtime.vector_guid_projects AS s ON s.project_id = p.id
 WHERE s.project_id IS NULL OR s.guid <> p.uuid OR s.last_error <> '' OR s.verified_started_at IS NULL
    OR ($1::timestamptz IS NOT NULL AND s.verified_started_at < $1::timestamptz)
 ORDER BY p.id`, since)
	if err != nil {
		return fmt.Errorf("vector guids: list the projects: %w", err)
	}
	projects, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (live, error) {
		var p live
		return p, row.Scan(&p.id, &p.guid, &p.seen)
	})
	if err != nil {
		return fmt.Errorf("vector guids: list the projects: %w", err)
	}
	run := j.newRun(options)
	if options.ProgressEvery > 0 {
		stop := run.report(ctx, j.logger, options.ProgressEvery, options.ExpectedPoints)
		defer stop()
	}
	var failures []error
	var failMu sync.Mutex
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(run.workers)
	for _, project := range projects {
		if err := ctx.Err(); err != nil {
			_ = group.Wait()
			return context.Cause(ctx)
		}
		group.Go(func() error {
			if err := j.project(groupCtx, project, run, old); err != nil {
				if ctx.Err() != nil {
					return nil // the pass ends below, with the cause of the context
				}
				failMu.Lock()
				failures = append(failures, fmt.Errorf("project %d: %w", project.id, err))
				failMu.Unlock()
			}
			return nil // a failure of one project does not stop the others
		})
	}
	_ = group.Wait()
	if err := ctx.Err(); err != nil {
		return context.Cause(ctx)
	}
	if options.ProgressEvery > 0 {
		run.logNow(ctx, j.logger, "vector guids: pass ended", options.ExpectedPoints)
	}
	if err := j.orphans(ctx, old); err != nil {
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

// oldPoints is the answer of the cheap listing: the projects that hold points
// with a project number. complete is false when elitea-vector cut the answer, and
// then every project is moved.
type oldPoints struct {
	points   map[int64]int64
	complete bool
}

func (j *Job) oldProjects(ctx context.Context) (oldPoints, error) {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	response, err := j.vectors.ListOldKeyProjects(callCtx, &vectorv1.ListOldKeyProjectsRequest{})
	if err != nil {
		return oldPoints{}, fmt.Errorf("vector guids: list the projects with old points: %w", err)
	}
	out := oldPoints{points: map[int64]int64{}, complete: !response.GetTruncated()}
	for _, one := range response.GetProjects() {
		out.points[wireNumber(one.GetProjectNumber())] = int64(one.GetPoints())
	}
	return out, nil
}

// project moves one project's points and records the result.
func (j *Job) project(ctx context.Context, p live, run *passRun, old oldPoints) (err error) {
	started := time.Now()
	var moved, unresolved int64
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
			p.id, p.guid, verified, moved, unresolved, message)
		if recordErr != nil && err == nil {
			err = recordErr
		}
		if moved > 0 {
			_, _ = j.pool.Exec(recordCtx, `UPDATE elitea_runtime.vector_guid_pass SET stamped = stamped + $1`, moved)
		}
	}()

	// A project with no old point has nothing to move.
	if old.complete && old.points[p.id] == 0 {
		return nil
	}
	// A number whose deletion is still owed may hold the points of the project
	// that was deleted: they are not this project's, and must not be copied to
	// its GUID.
	if owed, err := j.deletionOwed(ctx, p.id); err != nil {
		return err
	} else if owed {
		return fmt.Errorf("%w: the project number %d belongs to a deletion that has not finished", ErrConflict, p.id)
	}
	// The copies of an attempt that did not end may hold points that were deleted
	// since: they go first, and the move writes the live ones again. After an
	// attempt that ended, the counts say whether that is needed.
	purge := !p.seen
	for round := 1; round <= rounds; round++ {
		// Each round reads the objects again: a toolkit created while the pass
		// ran is one now.
		project, ok, err := j.resolver.Project(ctx, p.id)
		if err != nil {
			return err
		}
		if !ok {
			return nil // deleted while the pass ran: the next pass drops its state
		}
		// The GUID this pass writes is the one the database holds now.
		p.guid = project.GUID
		if purge {
			if err := j.purge(ctx, project.GUID); err != nil {
				return err
			}
			purge = false
		}
		groups, truncated, err := j.list(ctx, p.id)
		if err != nil {
			return err
		}
		if truncated {
			return errors.New("the project has more groups of points than elitea-vector lists; it cannot be compared whole")
		}
		if project.Users, err = j.resolver.Users(ctx, groups); err != nil {
			return err
		}
		pending := 0
		unresolved = 0
		for _, group := range groups {
			// The key of a vector of the agent memory is the id of its entry, and the
			// entries get GUIDs in the same upgrade. The conversion queues every active
			// entry and the server embeds it again, so a copy would never be found.
			if group.GetSource() == vectorv1.Source_SOURCE_AGENT_MEMORY {
				continue
			}
			target, ok := project.Target(group.GetSource(), group.GetNamespaceId(), group.GetOwner())
			if !ok {
				unresolved += int64(group.GetPoints())
				// The object of the group is gone, or a memory toolkit has another label
				// now: the label is part of the namespace and cannot be read back from it.
				message := "vector guids: a group of points belongs to no object that exists; it is not moved"
				if _, known := project.owner(group.GetOwner()); group.GetSource() == vectorv1.Source_SOURCE_MEMORY && !known {
					message = "vector guids: the owner of a group of memories is no person that exists; it is not moved"
				}
				j.logger.WarnContext(ctx, message,
					"project_id", p.id, "source", group.GetSource().String(), "namespace_id", group.GetNamespaceId(),
					"owner", group.GetOwner(), "points", group.GetPoints())
				continue
			}
			oldCount, doneCount, err := j.counts(ctx, project, group, target)
			if err != nil {
				return err
			}
			if oldCount == doneCount {
				continue
			}
			if doneCount > oldCount {
				purge = true // copies of points that are gone
			}
			pending++
			n, err := j.move(ctx, project, group, target, run)
			moved += n
			if err != nil {
				return err
			}
		}
		if pending == 0 {
			return nil
		}
		if round < rounds {
			j.logger.InfoContext(ctx, "vector guids: points were moved while the project was checked; checking again",
				"project_id", p.id, "groups", pending, "round", round)
		}
	}
	return fmt.Errorf("points of the project are still not all moved after %d rounds", rounds)
}

// The pass runs on a database from before the switch to GUIDs: it names a
// project by the number that the old points still carry. The wire fields are
// text (ADR-0068), and for this pass they hold that number as decimal text.
// wireText writes it and wireNumber reads it; text that is no number reads as 0,
// which names no project.
func wireText(number int64) string { return strconv.FormatInt(number, 10) }

func wireNumber(text string) int64 {
	number, err := strconv.ParseInt(text, 10, 64)
	if err != nil || number < 0 {
		return 0
	}
	return number
}

// deletionOwed reports that the journal of project deletions holds an
// unfinished deletion of this number.
func (j *Job) deletionOwed(ctx context.Context, projectID int64) (bool, error) {
	var owed bool
	err := j.pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM centry.project_deletions WHERE project_id = $1 AND completed_at IS NULL)`, projectID).Scan(&owed)
	if err != nil {
		if isMissing(err) {
			return false, nil
		}
		return false, fmt.Errorf("vector guids: read the deletion journal: %w", err)
	}
	return owed, nil
}

func (j *Job) purge(ctx context.Context, guid string) error {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if _, err := j.vectors.PurgeKeyCopies(callCtx, &vectorv1.PurgeKeyCopiesRequest{ProjectGuid: guid}); err != nil {
		return fmt.Errorf("remove the copies of an earlier attempt: %w", err)
	}
	return nil
}

func (j *Job) list(ctx context.Context, number int64) (groups []*vectorv1.OldKeyGroup, truncated bool, err error) {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	response, err := j.vectors.ListOldKeyGroups(callCtx, &vectorv1.ListOldKeyGroupsRequest{ProjectNumber: wireText(number)})
	if err != nil {
		return nil, false, fmt.Errorf("list the groups of points: %w", err)
	}
	return response.GetGroups(), response.GetTruncated(), nil
}

// request is the call for one group, with the cursor and limit left to the caller.
func request(p *Project, group *vectorv1.OldKeyGroup, target Target) *vectorv1.RewriteKeysRequest {
	return &vectorv1.RewriteKeysRequest{
		ProjectNumber:  wireText(p.Number),
		ProjectGuid:    p.GUID,
		Group:          group,
		NewNamespaceId: target.Namespace,
		ToolkitNumber:  target.ToolkitNumber,
		ToolkitGuid:    target.ToolkitGUID,
		UserGuid:       target.UserGUID,
	}
}

// counts compares one group and writes nothing: the old points, and the points
// that hold the new keys.
func (j *Job) counts(ctx context.Context, p *Project, group *vectorv1.OldKeyGroup, target Target) (before, after uint64, err error) {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	in := request(p, group, target)
	in.CheckOnly = true
	response, err := j.vectors.RewriteKeys(callCtx, in)
	if err != nil {
		return 0, 0, fmt.Errorf("compare the old and the moved points: %w", err)
	}
	return response.GetOldPoints(), response.GetDonePoints(), nil
}

// move writes one group, a page at a time with a pause between the pages, until
// the service has no next page.
func (j *Job) move(ctx context.Context, p *Project, group *vectorv1.OldKeyGroup, target Target, run *passRun) (written int64, err error) {
	cursor := ""
	for {
		callCtx, cancel := context.WithTimeout(ctx, callTimeout)
		in := request(p, group, target)
		in.Cursor, in.Limit = cursor, j.batch
		response, err := j.vectors.RewriteKeys(callCtx, in)
		cancel()
		if err != nil {
			return written, fmt.Errorf("move the points: %w", err)
		}
		written += int64(response.GetWritten())
		run.points.Add(int64(response.GetWritten()))
		cursor = response.GetNextCursor()
		if cursor == "" {
			return written, nil
		}
		select {
		case <-ctx.Done():
			return written, context.Cause(ctx)
		case <-time.After(run.wait):
		}
	}
}

// orphans counts the points of projects that do not exist. They are not moved.
func (j *Job) orphans(ctx context.Context, old oldPoints) error {
	numbers := make([]int64, 0, len(old.points))
	points := map[int64]int64{}
	for id, n := range old.points {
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

/* ── one pass: workers, pause, progress ────────────────────────────────── */

// passRun is what the projects of one pass share.
type passRun struct {
	workers int
	wait    time.Duration
	started time.Time
	points  atomic.Int64 // points written
}

func (j *Job) newRun(o Options) *passRun {
	r := &passRun{workers: o.Workers, wait: j.wait, started: time.Now()}
	if o.Fast {
		r.wait = min(r.wait, fastPause)
		if r.workers <= 0 {
			r.workers = fastWorkers
		}
	}
	if r.workers <= 0 {
		r.workers = 1
	}
	return r
}

// left estimates the time that is left from the average speed so far. It is zero
// when nothing is known.
func left(done, expected int64, elapsed time.Duration) time.Duration {
	if expected <= done || done <= 0 || elapsed <= 0 {
		return 0
	}
	return time.Duration(float64(elapsed) * float64(expected-done) / float64(done))
}

func (r *passRun) logNow(ctx context.Context, logger *slog.Logger, message string, expected int64) {
	elapsed := time.Since(r.started)
	done := r.points.Load()
	attrs := []any{"points", done, "seconds", int64(elapsed.Seconds())}
	if elapsed > 0 {
		attrs = append(attrs, "points_per_second", int64(float64(done)/elapsed.Seconds()))
	}
	if rest := left(done, expected, elapsed); rest > 0 {
		attrs = append(attrs, "estimated_seconds_left", int64(rest.Seconds()))
	}
	logger.InfoContext(ctx, message, attrs...)
}

// report logs a line every interval until the returned stop is called.
func (r *passRun) report(ctx context.Context, logger *slog.Logger, every time.Duration, expected int64) (stop func()) {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.logNow(ctx, logger, "vector guids: pass running", expected)
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}
