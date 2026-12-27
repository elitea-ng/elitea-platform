package guidnames

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

const (
	// copyWorkers is how many objects one pass handles at a time.
	copyWorkers = 8
	// passRounds is how often a pass repeats a project it had to change, to end
	// with a comparison that found nothing.
	passRounds = 3
)

// Pass brings every store of the set to its setting: it copies what is missing,
// deletes copies of deleted objects and compares both lists, or removes the
// copies. It can stop at any point and run again, also on another replica at the
// same time. One project's failure does not stop the others.
func (s *Set) Pass(ctx context.Context) error { return s.PassWith(ctx, PassOptions{}) }

// PassOptions change how one pass runs. The zero value is the background
// routine: one project at a time, 8 objects at a time, no progress line.
type PassOptions struct {
	// ObjectWorkers is how many objects the pass settles at the same time, over
	// all projects. Zero is 8.
	ObjectWorkers int
	// ProjectWorkers is how many projects the pass compares at the same time.
	// Zero is 1.
	ProjectWorkers int
	// ProgressEvery is how often the pass logs the objects it has compared and
	// the speed, with an estimate of the time that is left. Zero logs nothing.
	ProgressEvery time.Duration
	// ExpectedObjects is what the estimate counts against (a listing made
	// before). Zero leaves the estimate out.
	ExpectedObjects int64
	// WritersStopped says that the caller has proven every writer except this
	// pass stopped (the upgrade window, behind its fence). A name that is still
	// marked pending was then left by an earlier instance of the pass that
	// was killed between the mark and the copy, and no writer is at work on it:
	// it is settled at once instead of waiting out the grace. Without it a
	// resumed instance finds those marks "in grace" for minutes, ends with names
	// pending and the window fails. The marks of a live platform keep their grace.
	WritersStopped bool
}

// run is what one pass shares between its projects.
type run struct {
	writersStopped bool
	workers        int
	projects       int
	slots          chan struct{}
	progress       *progress
}

func newRun(o PassOptions) *run {
	r := &run{writersStopped: o.WritersStopped, workers: o.ObjectWorkers, projects: o.ProjectWorkers, progress: &progress{started: time.Now()}}
	if r.workers <= 0 {
		r.workers = copyWorkers
	}
	if r.projects <= 0 {
		r.projects = 1
	}
	r.slots = make(chan struct{}, r.workers)
	return r
}

// acquire takes one of the object slots that all projects share.
func (r *run) acquire(ctx context.Context) error {
	select {
	case r.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (r *run) release() { <-r.slots }

// PassWith is Pass with options.
func (s *Set) PassWith(ctx context.Context, o PassOptions) error {
	r := newRun(o)
	if o.ProgressEvery > 0 {
		stop := r.progress.report(ctx, s.logger, o.ProgressEvery, o.ExpectedObjects)
		defer stop()
	}
	var failures []error
	names := make([]string, 0, len(s.stores))
	for _, one := range s.stores {
		names = append(names, one.name)
		if err := one.pass(ctx, r); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", one.name, err))
		}
	}
	if s.mode == ModeCopy && ctx.Err() == nil {
		// A bucket that is no longer configured: its state means nothing now.
		if _, err := s.pool.Exec(ctx, `
WITH copies AS (DELETE FROM elitea_storage.guid_copies WHERE store <> ALL($1::text[])),
     projects AS (DELETE FROM elitea_storage.guid_projects WHERE store <> ALL($1::text[]))
DELETE FROM elitea_storage.guid_stores WHERE store <> ALL($1::text[])`, names); err != nil {
			failures = append(failures, err)
		}
	}
	if o.ProgressEvery > 0 {
		r.progress.logNow(ctx, s.logger, "guid copies: pass ended", o.ExpectedObjects)
	}
	return errors.Join(failures...)
}

/* ── progress ──────────────────────────────────────────────────────────── */

// progress counts what a pass has done, for the line that tells an operator how
// fast the window goes.
type progress struct {
	started time.Time
	objects atomic.Int64 // names compared
	bytes   atomic.Int64
	changed atomic.Int64 // copies made, replaced or deleted
}

func (p *progress) add(objects, bytes int64) {
	if p != nil {
		p.objects.Add(objects)
		p.bytes.Add(bytes)
	}
}

func (p *progress) addChanged(n int64) {
	if p != nil {
		p.changed.Add(n)
	}
}

// remaining estimates the time that is left from the average speed so far.
// It is zero when nothing is known.
func remaining(done, expected int64, elapsed time.Duration) time.Duration {
	if expected <= done || done <= 0 || elapsed <= 0 {
		return 0
	}
	return time.Duration(float64(elapsed) * float64(expected-done) / float64(done))
}

func (p *progress) logNow(ctx context.Context, logger *slog.Logger, message string, expected int64) {
	elapsed := time.Since(p.started)
	done := p.objects.Load()
	attrs := []any{"objects", done, "changed", p.changed.Load(), "bytes", p.bytes.Load(), "seconds", int64(elapsed.Seconds())}
	if elapsed > 0 {
		attrs = append(attrs, "objects_per_second", int64(float64(done)/elapsed.Seconds()))
	}
	if left := remaining(done, expected, elapsed); left > 0 {
		attrs = append(attrs, "estimated_seconds_left", int64(left.Seconds()))
	}
	logger.InfoContext(ctx, message, attrs...)
}

// report logs a line every interval until the returned stop is called.
func (p *progress) report(ctx context.Context, logger *slog.Logger, every time.Duration, expected int64) (stop func()) {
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
				p.logNow(ctx, logger, "guid copies: pass running", expected)
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

type project struct {
	id   int64
	guid uuid.UUID
}

func (s *store) pass(ctx context.Context, r *run) error {
	if _, err := s.set.pool.Exec(ctx, `UPDATE elitea_storage.guid_stores SET pass_started_at = clock_timestamp() WHERE store = $1`, s.name); err != nil {
		return err
	}
	// The copies of a project that is gone, or whose number another project
	// has now, and with the setting `remove` all of them.
	stale, err := s.projects(ctx, `
SELECT p.project_id, p.guid FROM elitea_storage.guid_projects AS p
 WHERE p.store = $1 AND ($2 OR NOT EXISTS (SELECT 1 FROM centry.project WHERE id = p.project_id AND uuid = p.guid))
 ORDER BY p.project_id`, s.name, s.set.mode == ModeRemove)
	if err != nil {
		return err
	}
	var failures []error
	for _, one := range stale {
		if err := s.purge(ctx, one); err != nil {
			failures = append(failures, fmt.Errorf("remove the copies of project %d: %w", one.id, err))
		}
	}
	if s.set.mode == ModeCopy {
		live, err := s.projects(ctx, `SELECT id, uuid FROM centry.project ORDER BY id`)
		if err != nil {
			return err
		}
		// Projects run side by side up to r.projects; the objects of all of them
		// share r.workers slots.
		var mu sync.Mutex
		group, groupCtx := errgroup.WithContext(ctx)
		group.SetLimit(r.projects)
		for _, one := range live {
			if err := ctx.Err(); err != nil {
				_ = group.Wait()
				return context.Cause(ctx)
			}
			group.Go(func() error {
				if err := s.sync(groupCtx, one, r); err != nil {
					mu.Lock()
					failures = append(failures, fmt.Errorf("project %d: %w", one.id, err))
					mu.Unlock()
				}
				return nil // one project's failure does not stop the others
			})
		}
		_ = group.Wait()
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
	}
	if err := errors.Join(failures...); err != nil {
		return err
	}
	if s.set.mode == ModeRemove {
		_, err = s.set.pool.Exec(ctx, `DELETE FROM elitea_storage.guid_stores WHERE store = $1`, s.name)
		return err
	}
	_, err = s.set.pool.Exec(ctx, `UPDATE elitea_storage.guid_stores SET pass_finished_at = clock_timestamp() WHERE store = $1`, s.name)
	return err
}

func (s *store) projects(ctx context.Context, query string, args ...any) ([]project, error) {
	rows, err := s.set.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (project, error) {
		var p project
		return p, row.Scan(&p.id, &p.guid)
	})
}

// purge deletes every copy of a project and then its state.
func (s *store) purge(ctx context.Context, p project) error {
	old, err := storage.NewPreSwitchProjectRef(fmt.Sprint(p.id))
	if err != nil {
		return err
	}
	if _, err := s.deleteAll(ctx, old.WithProjectGUID(p.guid)); err != nil {
		return err
	}
	_, err = s.set.pool.Exec(ctx, `
WITH copies AS (DELETE FROM elitea_storage.guid_copies WHERE store = $1 AND project_id = $2)
DELETE FROM elitea_storage.guid_projects WHERE store = $1 AND project_id = $2 AND guid = $3`, s.name, p.id, p.guid)
	return err
}

// deleteAll deletes every object under a project ref (a number or a GUID), in
// batches, and answers how many it deleted. It deletes through the store below
// the wrapper, so nothing is marked and no other name is touched.
func (s *store) deleteAll(ctx context.Context, project storage.ObjectRef) (int64, error) {
	listing := &listing{store: s, project: project}
	batch := []storage.ObjectRef{}
	var deleted int64
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		result, err := s.ObjectStore.DeleteBatch(ctx, batch)
		deleted += int64(len(result.Deleted))
		batch = batch[:0]
		if err == nil && len(result.Failed) > 0 {
			err = result.Failed[0].Err
		}
		return err
	}
	for {
		object, ok, err := listing.next(ctx)
		if err != nil {
			return deleted, err
		}
		if !ok {
			break
		}
		if batch = append(batch, project.Named(object.Key)); len(batch) == int(s.set.pageSize) {
			if err := flush(); err != nil {
				return deleted, err
			}
		}
	}
	return deleted, flush()
}

// tally counts what one comparison of a project found.
type tally struct {
	mu             sync.Mutex
	objects, bytes int64
	changed        int64 // copies made, replaced or deleted
	waiting        int64 // marks of writers that are still at work
	failed         int64
	firstErr       error
	failures       map[string]bool // the names that failed
	writersStopped bool            // see PassOptions.WritersStopped
	progress       *progress       // nil after the first round of a project
}

func (t *tally) hasFailed(name string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.failures[name]
}

func (t *tally) add(name string, changed bool, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if changed {
		t.changed++
		t.progress.addChanged(1)
	}
	if err != nil {
		t.failed++
		t.failures[name] = true
		if t.firstErr == nil {
			t.firstErr = err
		}
	}
}

func (t *tally) wait() {
	t.mu.Lock()
	t.waiting++
	t.mu.Unlock()
}

// sync compares the two lists of a project and settles each difference, until a
// comparison finds none.
func (s *store) sync(ctx context.Context, p project, r *run) error {
	if _, err := s.set.pool.Exec(ctx, `
INSERT INTO elitea_storage.guid_projects (store, project_id, guid)
SELECT $1, id, uuid FROM centry.project WHERE id = $2 AND uuid = $3 ON CONFLICT (store, project_id) DO NOTHING`, s.name, p.id, p.guid); err != nil {
		return err
	}
	var copied int64
	for round := 1; ; round++ {
		var started time.Time
		if err := s.set.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&started); err != nil {
			return err
		}
		t := &tally{failures: map[string]bool{}, writersStopped: r.writersStopped}
		if round == 1 {
			t.progress = r.progress // a later round looks at the same objects again
		}
		err := s.compare(ctx, p, t, r)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err == nil {
			err = t.firstErr
		}
		copied += t.changed
		clean := err == nil && t.changed == 0 && t.waiting == 0
		message := ""
		if err != nil {
			message = err.Error()
			if t.failed == 0 {
				t.failed = 1
			}
		}
		if _, saveErr := s.set.pool.Exec(ctx, `
UPDATE elitea_storage.guid_projects
   SET objects = $4, bytes = $5, copied = copied + $6, failed = $7, last_error = left($8, 500),
       clean_started_at = CASE WHEN $9 THEN $10 ELSE clean_started_at END, updated_at = clock_timestamp()
 WHERE store = $1 AND project_id = $2 AND guid = $3`,
			s.name, p.id, p.guid, t.objects, t.bytes, t.changed, t.failed, message, clean, started); saveErr != nil {
			return errors.Join(err, saveErr)
		}
		if err != nil || clean || t.changed == 0 || round == passRounds {
			if copied > 0 {
				s.set.logger.InfoContext(ctx, "guid copies: project copied", "store", s.name, "project_id", p.id,
					"objects", t.objects, "changed", copied, "equal", clean)
			}
			return err
		}
	}
}

// compare reads both lists side by side. Both are in the byte order of the
// names, so each name is met once and no list is held in memory.
func (s *store) compare(ctx context.Context, p project, t *tally, r *run) error {
	if err := s.settleOldMarks(ctx, p, t); err != nil {
		return err
	}
	old, err := storage.NewPreSwitchProjectRef(fmt.Sprint(p.id))
	if err != nil {
		return err
	}
	sources := &listing{store: s, project: old}
	copies := &listing{store: s, project: old.WithProjectGUID(p.guid)}
	twin, haveTwin, err := copies.next(ctx)
	if err != nil {
		return err
	}
	type pair struct {
		source, twin storage.ObjectInfo
	}
	for more := true; more; {
		// One page of names, each with the copy of the same name.
		pairs := make([]pair, 0, s.set.pageSize)
		names := make([]string, 0, s.set.pageSize)
		for len(pairs) < int(s.set.pageSize) {
			source, ok, err := sources.next(ctx)
			if err != nil {
				return err
			}
			if !ok {
				more = false
				break
			}
			t.objects++
			t.bytes += source.Size
			t.progress.add(1, source.Size)
			for haveTwin && twin.Key < source.Key {
				names = append(names, twin.Key)
				pairs = append(pairs, pair{twin: twin})
				if twin, haveTwin, err = copies.next(ctx); err != nil {
					return err
				}
			}
			next := pair{source: source}
			if haveTwin && twin.Key == source.Key {
				next.twin = twin
				if twin, haveTwin, err = copies.next(ctx); err != nil {
					return err
				}
			}
			names = append(names, source.Key)
			pairs = append(pairs, next)
		}
		for !more && haveTwin && len(pairs) < int(s.set.pageSize) {
			names = append(names, twin.Key)
			pairs = append(pairs, pair{twin: twin})
			if twin, haveTwin, err = copies.next(ctx); err != nil {
				return err
			}
		}
		more = more || haveTwin
		state, err := s.rows(ctx, p.id, names)
		if err != nil {
			return err
		}
		group, groupCtx := errgroup.WithContext(ctx)
		group.SetLimit(r.workers)
		for i, one := range pairs {
			stored := state[names[i]]
			if one.source.Key != "" && one.twin.Key != "" && !stored.pending && stored.agrees(one.source, one.twin) {
				continue
			}
			group.Go(func() error {
				if err := r.acquire(groupCtx); err != nil {
					return err
				}
				defer r.release()
				s.settle(groupCtx, p, names[i], stored, t)
				return groupCtx.Err()
			})
		}
		if err := group.Wait(); err != nil {
			return err
		}
	}
	return nil
}

// settle converges one name the comparison found different.
func (s *store) settle(ctx context.Context, p project, name string, r row, t *tally) {
	if t.hasFailed(name) {
		return // a mark and a list can both lead to the same name
	}
	if r.pending && !t.writersStopped && time.Since(r.markedAt) < s.set.pendingGrace {
		t.wait() // its writer is still at work
		return
	}
	m := mark{projectID: p.id, guid: p.guid, name: name, revision: r.revision}
	if r.revision == 0 {
		marks, err := s.mark(ctx, p.id, []string{name}, true)
		if err != nil {
			t.add(name, false, err)
			return
		}
		if len(marks) == 0 || marks[0].guid != p.guid {
			t.wait() // the project was deleted meanwhile
			return
		}
		m = marks[0]
	}
	changed, err := s.converge(ctx, m)
	t.add(name, changed, err)
}

// settleOldMarks settles the marks that no list leads to: the object and its
// copy are both gone, or the writer stopped before it stored anything.
func (s *store) settleOldMarks(ctx context.Context, p project, t *tally) error {
	after := ""
	for {
		rows, err := s.set.pool.Query(ctx, `
SELECT name FROM elitea_storage.guid_copies
 WHERE store = $1 AND project_id = $2 AND pending AND name > $3 ORDER BY name LIMIT $4`, s.name, p.id, after, s.set.pageSize)
		if err != nil {
			return err
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(names) == 0 {
			return nil
		}
		state, err := s.rows(ctx, p.id, names)
		if err != nil {
			return err
		}
		for _, name := range names {
			if r, ok := state[name]; ok && r.pending {
				s.settle(ctx, p, name, r, t)
			}
		}
		after = names[len(names)-1]
	}
}

/* ── listings ──────────────────────────────────────────────────────────── */

var errUnordered = errors.New("the store does not list names in byte order, so the two lists cannot be compared")

// listing iterates the names of a project, page by page.
type listing struct {
	store   *store
	project storage.ObjectRef
	page    []storage.ObjectInfo
	token   string
	last    string
	done    bool
}

func (l *listing) next(ctx context.Context) (storage.ObjectInfo, bool, error) {
	for len(l.page) == 0 {
		if l.done {
			return storage.ObjectInfo{}, false, nil
		}
		page, err := l.store.List(ctx, storage.ListQuery{Bucket: l.project, MaxKeys: l.store.set.pageSize, ContinuationToken: l.token})
		if err != nil {
			return storage.ObjectInfo{}, false, fmt.Errorf("list objects: %w", err)
		}
		l.page, l.token = page.Objects, page.NextContinuationToken
		l.done = !page.IsTruncated || page.NextContinuationToken == ""
	}
	object := l.page[0]
	l.page = l.page[1:]
	if object.Key <= l.last {
		return storage.ObjectInfo{}, false, errUnordered
	}
	l.last = object.Key
	return object, true, nil
}
