package guidnames

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
func (s *Set) Pass(ctx context.Context) error {
	var failures []error
	names := make([]string, 0, len(s.stores))
	for _, one := range s.stores {
		names = append(names, one.name)
		if err := one.pass(ctx); err != nil {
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
	return errors.Join(failures...)
}

type project struct {
	id   int64
	guid uuid.UUID
}

func (s *store) pass(ctx context.Context) error {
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
		for _, one := range live {
			if err := ctx.Err(); err != nil {
				return context.Cause(ctx)
			}
			if err := s.sync(ctx, one); err != nil {
				failures = append(failures, fmt.Errorf("project %d: %w", one.id, err))
			}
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
	old, err := storage.NewProjectRef(fmt.Sprint(p.id))
	if err != nil {
		return err
	}
	copies := old.WithProjectGUID(p.guid)
	listing := &listing{store: s, project: copies}
	batch := []storage.ObjectRef{}
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		result, err := s.ObjectStore.DeleteBatch(ctx, batch)
		batch = batch[:0]
		if err == nil && len(result.Failed) > 0 {
			err = result.Failed[0].Err
		}
		return err
	}
	for {
		object, ok, err := listing.next(ctx)
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		if batch = append(batch, copies.Named(object.Key)); len(batch) == int(s.set.pageSize) {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}
	_, err = s.set.pool.Exec(ctx, `
WITH copies AS (DELETE FROM elitea_storage.guid_copies WHERE store = $1 AND project_id = $2)
DELETE FROM elitea_storage.guid_projects WHERE store = $1 AND project_id = $2 AND guid = $3`, s.name, p.id, p.guid)
	return err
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
func (s *store) sync(ctx context.Context, p project) error {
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
		t := &tally{failures: map[string]bool{}}
		err := s.compare(ctx, p, t)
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
func (s *store) compare(ctx context.Context, p project, t *tally) error {
	if err := s.settleOldMarks(ctx, p, t); err != nil {
		return err
	}
	old, err := storage.NewProjectRef(fmt.Sprint(p.id))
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
		state, err := s.rows(ctx, objectids.ProjectIDFromInt64(p.id), names)
		if err != nil {
			return err
		}
		group, groupCtx := errgroup.WithContext(ctx)
		group.SetLimit(copyWorkers)
		for i, one := range pairs {
			r := state[names[i]]
			if one.source.Key != "" && one.twin.Key != "" && !r.pending && r.agrees(one.source, one.twin) {
				continue
			}
			group.Go(func() error {
				s.settle(groupCtx, p, names[i], r, t)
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
	if r.pending && time.Since(r.markedAt) < s.set.pendingGrace {
		t.wait() // its writer is still at work
		return
	}
	m := mark{projectID: objectids.ProjectIDFromInt64(p.id), guid: p.guid, name: name, revision: r.revision}
	if r.revision == 0 {
		marks, err := s.mark(ctx, objectids.ProjectIDFromInt64(p.id), []string{name}, true)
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
		state, err := s.rows(ctx, objectids.ProjectIDFromInt64(p.id), names)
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
