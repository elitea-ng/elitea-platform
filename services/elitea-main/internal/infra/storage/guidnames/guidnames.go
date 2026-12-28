// Package guidnames keeps a second copy of every project object under a name
// that holds the project's GUID in place of its number (issue 4471). It prepares
// the switch to GUIDs: the switch then changes the name in use and copies
// nothing. Until then every read uses the old name.
//
// A Set wraps each object store of the deployment (Wrap) and runs the background
// copy over them (Pass). The setting STORAGE_GUID_COPIES decides what they do:
//
//	off     nothing, the default. Only a deployment that has copies from an
//	        earlier setting still deletes both names of a deleted object.
//	copy    writes and deletes use both names; Pass copies what exists.
//	remove  Pass deletes the copies and their state.
//
// # The rule that keeps the two names equal
//
// Every writer marks the object in elitea_storage.guid_copies BEFORE it touches
// the old name, and clears the mark only after it has seen both names agree
// (converge). A process that stops in between leaves the mark, and Pass settles
// it. converge is the only code that writes a copy, it always reads the old name
// last, and it can run any number of times on any number of replicas.
//
// Bytes that a client stores with a presigned URL do not pass through this
// process. The next Pass copies them, and the project does not count as equal
// until a pass has started after the last such URL expired.
package guidnames

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// Mode is the value of the setting.
type Mode string

const (
	ModeOff    Mode = "off"
	ModeCopy   Mode = "copy"
	ModeRemove Mode = "remove"

	// ModeEnv is the one deployment setting.
	ModeEnv = "STORAGE_GUID_COPIES"
)

// ModeFromEnv reads the setting. Unset and empty are off.
func ModeFromEnv(lookup func(string) (string, bool)) (Mode, error) {
	switch value, _ := lookup(ModeEnv); Mode(value) {
	case "", ModeOff:
		return ModeOff, nil
	case ModeCopy, ModeRemove:
		return Mode(value), nil
	default:
		return "", fmt.Errorf("%s must be off, copy or remove (got %q)", ModeEnv, value)
	}
}

const (
	// writeWait is how long a write waits for its copy. A longer copy goes on
	// after the write has answered; its mark stays until it is done.
	writeWait = 2 * time.Second
	// convergeTimeout bounds one object.
	convergeTimeout = 30 * time.Minute
	convergeRounds  = 6
)

// Set is the object stores of one deployment and the setting they share.
type Set struct {
	pool   *pgxpool.Pool
	mode   Mode
	logger *slog.Logger
	stores []*store

	pendingGrace time.Duration
	pageSize     int32

	ignored sync.Once
}

// NewSet answers an empty set.
func NewSet(pool *pgxpool.Pool, mode Mode, logger *slog.Logger) *Set {
	if logger == nil {
		logger = slog.Default()
	}
	return &Set{pool: pool, mode: mode, logger: logger, pendingGrace: 5 * time.Minute, pageSize: 1000}
}

// Mode answers the setting.
func (s *Set) Mode() Mode { return s.mode }

// storeName names the physical bucket cfg selects, as the state tables do.
func storeName(cfg storage.Config) string {
	return cfg.Backend + ":" + cfg.Container + "/" + cfg.KeyPrefix
}

// Wrap adds a store to the set and returns the store the platform must use. With
// the setting off and no copies from an earlier setting it returns inner itself.
func (s *Set) Wrap(ctx context.Context, inner storage.ObjectStore, cfg storage.Config) (storage.ObjectStore, error) {
	name := storeName(cfg)
	if converted, err := Converted(ctx, s.pool); err != nil {
		return nil, fmt.Errorf("guid copies: read the project table: %w", err)
	} else if converted {
		// The switch is done: the objects under the GUID are the live files, the
		// project's number is gone, and the old names are only removed by
		// RemoveOldNames, which works on the raw store. An operator is told to set
		// copy before the upgrade, so the upgraded server starts with it: the
		// setting is ignored, and the mode goes to off so that no pass starts.
		if s.mode != ModeOff {
			s.ignored.Do(func() {
				s.logger.WarnContext(ctx, "guid copies: the switch to GUIDs is done and the setting is ignored: remove it",
					"setting", ModeEnv, "value", string(s.mode))
			})
			s.mode = ModeOff
		}
		return inner, nil
	}
	wrapped := &store{ObjectStore: inner, set: s, name: name, keyPrefix: cfg.KeyPrefix, countRunes: cfg.Backend == "azure"}
	if s.mode == ModeOff {
		var copies bool
		if err := s.pool.QueryRow(ctx, `
WITH known AS (UPDATE elitea_storage.guid_stores SET mode = 'off', updated_at = clock_timestamp() WHERE store = $1)
SELECT EXISTS (SELECT 1 FROM elitea_storage.guid_projects WHERE store = $1)`, name).Scan(&copies); isUndefinedTable(err) {
			return inner, nil // a database without shared 0408 has no copies
		} else if err != nil {
			return nil, fmt.Errorf("guid copies: read the state of %s: %w", name, err)
		}
		if !copies {
			return inner, nil
		}
		s.logger.WarnContext(ctx, "guid copies: the setting is off but copies exist: they grow stale and take space; "+
			"set "+ModeEnv+"=remove to delete them", "store", name)
	} else if _, err := s.pool.Exec(ctx, `
INSERT INTO elitea_storage.guid_stores (store, mode) VALUES ($1, $2)
ON CONFLICT (store) DO UPDATE SET mode = EXCLUDED.mode, updated_at = clock_timestamp()`, name, string(s.mode)); err != nil {
		return nil, fmt.Errorf("guid copies: register %s: %w", name, err)
	}
	s.stores = append(s.stores, wrapped)
	return wrapped, nil
}

// Converted reports whether the switch to GUIDs has run: centry.project.id is a
// uuid then, and no project has a number any more.
func Converted(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var kind string
	err := pool.QueryRow(ctx, `
SELECT COALESCE((SELECT data_type FROM information_schema.columns
                  WHERE table_schema = 'centry' AND table_name = 'project' AND column_name = 'id'), '')`).Scan(&kind)
	if err != nil {
		return false, err
	}
	return kind == "uuid", nil
}

func isUndefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

/* ── the wrapped store ─────────────────────────────────────────────────── */

// store is one object store. The embedded ObjectStore serves every read under
// the old name.
type store struct {
	storage.ObjectStore
	set        *Set
	name       string
	keyPrefix  string
	countRunes bool
}

// maxNameLength is the longest object name of every backend. S3 and Google Cloud
// Storage count bytes, Azure counts characters.
const maxNameLength = 1024

// ErrNameTooLong is the failure of an object whose name fits with the project's
// number and not with its GUID. It has no copy, and both lists cannot be equal
// until it is renamed or deleted.
var ErrNameTooLong = errors.New("guid copies: the name is too long with the GUID of the project; rename or delete the object")

// fits reports whether the store can hold the copy. It is asked before any
// request for the copy, because a store refuses even the delete of a name that is
// too long, and the delete of the object itself must work.
func (s *store) fits(m mark) bool {
	name := m.copy().StorageKey(s.keyPrefix)
	if s.countRunes {
		return utf8.RuneCountInString(name) <= maxNameLength
	}
	return len(name) <= maxNameLength
}

var (
	_ storage.ObjectCopier                 = (*store)(nil)
	_ storage.DefaultEncryptionVerifier    = (*store)(nil)
	_ storage.RetentionLifecycleConfigurer = (*store)(nil)
)

// Unwrap answers the store below.
func (s *store) Unwrap() storage.ObjectStore { return s.ObjectStore }

func (s *store) DefaultEncryptionConfirmed(ctx context.Context) (bool, error) {
	return storage.DefaultEncryptionConfirmed(ctx, s.ObjectStore)
}

func (s *store) ConfigureRetentionLifecycle(ctx context.Context) error {
	if configurer, ok := s.ObjectStore.(storage.RetentionLifecycleConfigurer); ok {
		return configurer.ConfigureRetentionLifecycle(ctx)
	}
	return nil
}

func (s *store) Put(ctx context.Context, ref storage.ObjectRef, body io.Reader, opts storage.PutOptions) (storage.ObjectInfo, error) {
	return s.write(ctx, ref, func() (storage.ObjectInfo, error) { return s.ObjectStore.Put(ctx, ref, body, opts) })
}

func (s *store) Copy(ctx context.Context, src, dst storage.ObjectRef) (storage.ObjectInfo, error) {
	return s.write(ctx, dst, func() (storage.ObjectInfo, error) { return storage.CopyObject(ctx, s.ObjectStore, src, dst) })
}

func (s *store) CompleteMultipart(ctx context.Context, ref storage.ObjectRef, id storage.UploadID, parts []storage.Part) (storage.ObjectInfo, error) {
	return s.write(ctx, ref, func() (storage.ObjectInfo, error) { return s.ObjectStore.CompleteMultipart(ctx, ref, id, parts) })
}

// write runs one write of the old name and then brings the copy to it.
func (s *store) write(ctx context.Context, ref storage.ObjectRef, do func() (storage.ObjectInfo, error)) (storage.ObjectInfo, error) {
	projectID, ok := projectOf(ref)
	if !ok || s.set.mode != ModeCopy {
		return do()
	}
	marks, err := s.mark(ctx, projectID, []string{ref.InProject().Key()}, true)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	info, err := do()
	if len(marks) == 0 {
		return info, err // a project without a GUID: it is being created or gone
	}
	// After a failed write too: the store may hold the new bytes all the same.
	done := make(chan struct{})
	go func() {
		defer close(done)
		detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), convergeTimeout)
		defer cancel()
		if _, err := s.converge(detached, marks[0]); err != nil {
			s.set.logger.WarnContext(detached, "guid copies: an object was stored and its copy was not; the background copy repeats it",
				"store", s.name, "project_id", projectID, "err", err)
		}
	}()
	timer := time.NewTimer(writeWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-ctx.Done():
	}
	return info, err
}

func (s *store) PresignPut(ctx context.Context, ref storage.ObjectRef, ttl time.Duration, opts storage.PutOptions) (string, error) {
	if projectID, ok := projectOf(ref); ok && s.set.mode == ModeCopy {
		if err := s.expectUpload(ctx, projectID, ttl); err != nil {
			return "", err
		}
	}
	return s.ObjectStore.PresignPut(ctx, ref, ttl, opts)
}

// Delete deletes both names and answers nil only when both are gone: a caller
// that forgets the object must not leave its copy behind.
func (s *store) Delete(ctx context.Context, ref storage.ObjectRef) error {
	result, err := s.DeleteBatch(ctx, []storage.ObjectRef{ref})
	if err == nil && len(result.Failed) > 0 {
		err = result.Failed[0].Err
	}
	return err
}

// DeleteBatch deletes the old names first. A copy that is being made at the same
// time is then either deleted here, or by converge, which reads the old name
// after it has copied. An object whose copy could not be deleted is answered as
// failed: the caller repeats the delete, and so does the background copy.
func (s *store) DeleteBatch(ctx context.Context, refs []storage.ObjectRef) (storage.BatchResult, error) {
	type group struct {
		projectID int64
		refs      []storage.ObjectRef
	}
	groups := map[string]*group{}
	order := []string{}
	for _, ref := range refs {
		one, ok := groups[ref.ProjectID()]
		if !ok {
			projectID, _ := projectOf(ref)
			one = &group{projectID: projectID}
			groups[ref.ProjectID()] = one
			order = append(order, ref.ProjectID())
		}
		one.refs = append(one.refs, ref)
	}
	var result storage.BatchResult
	for _, scope := range order {
		one := groups[scope]
		outcome, err := s.deleteOf(ctx, one.projectID, one.refs)
		result.Deleted = append(result.Deleted, outcome.Deleted...)
		result.Failed = append(result.Failed, outcome.Failed...)
		if err != nil {
			return result, err
		}
	}
	return result, nil
}

// deleteOf deletes objects of one project, or of the platform (project 0).
func (s *store) deleteOf(ctx context.Context, projectID int64, refs []storage.ObjectRef) (storage.BatchResult, error) {
	names := make([]string, len(refs))
	for i, ref := range refs {
		names[i] = ref.InProject().Key()
	}
	var marks []mark
	if projectID != 0 {
		var err error
		if marks, err = s.mark(ctx, projectID, names, s.set.mode == ModeCopy); err != nil {
			return storage.BatchResult{}, err
		}
	}
	outcome, err := s.ObjectStore.DeleteBatch(ctx, refs)
	if err != nil || len(marks) == 0 {
		return outcome, err // a mark that stays is settled by the background copy
	}
	kept := map[string]bool{}
	for _, failed := range outcome.Failed {
		kept[failed.Key] = true
	}
	gone, twins := []mark{}, []storage.ObjectRef{}
	keys := map[string]string{} // name inside the project -> the caller's key
	for i, ref := range refs {
		keys[names[i]] = ref.Key()
	}
	for _, m := range marks {
		if !kept[keys[m.name]] {
			gone = append(gone, m)
			if s.fits(m) {
				twins = append(twins, m.copy())
			}
		}
	}
	if len(gone) == 0 {
		return outcome, nil
	}
	var copies storage.BatchResult
	if len(twins) > 0 {
		copies, err = s.ObjectStore.DeleteBatch(ctx, twins)
	}
	failed := map[string]error{}
	for _, one := range copies.Failed {
		failed[one.Key] = one.Err
	}
	left := map[string]error{} // by the caller's key
	settled := gone[:0]
	for _, m := range gone {
		cause, found := failed[m.name]
		if err != nil {
			cause, found = err, true
		}
		if found {
			left[keys[m.name]] = fmt.Errorf("guid copies: delete the copy: %w", cause)
			continue
		}
		settled = append(settled, m)
	}
	if len(left) > 0 {
		deleted := outcome.Deleted[:0]
		for _, key := range outcome.Deleted {
			if _, not := left[key]; !not {
				deleted = append(deleted, key)
			}
		}
		outcome.Deleted = deleted
		for key, cause := range left {
			outcome.Failed = append(outcome.Failed, storage.BatchError{Key: key, Err: cause})
		}
	}
	if len(settled) == 0 {
		return outcome, nil
	}
	lost, err := s.forget(ctx, settled)
	for _, m := range lost {
		// Somebody wrote the name again in the meantime, and the delete above
		// may have hit the new copy.
		if _, convergeErr := s.reconverge(ctx, m); convergeErr != nil {
			err = errors.Join(err, convergeErr)
		}
	}
	if err != nil {
		s.set.logger.WarnContext(ctx, "guid copies: both names are deleted and the mark was not cleared; the background copy clears it",
			"store", s.name, "project_id", projectID, "err", err)
	}
	return outcome, nil
}

/* ── marks ─────────────────────────────────────────────────────────────── */

// mark is one object of a project and the revision of its row.
type mark struct {
	projectID int64
	guid      uuid.UUID
	name      string // inside the project: b/<bucket>/o/<key>
	revision  int64
}

func (m mark) old() storage.ObjectRef {
	project, _ := storage.NewPreSwitchProjectRef(fmt.Sprint(m.projectID))
	return project.Named(m.name)
}

func (m mark) copy() storage.ObjectRef { return m.old().WithProjectGUID(m.guid) }

// projectOf answers the project number of a ref, and false for the objects of
// the platform, whose names hold no number.
func projectOf(ref storage.ObjectRef) (int64, bool) {
	if ref.ProjectID() == storage.PlatformScopeID {
		return 0, false
	}
	// A whole number and nothing else: Sscan reads "31c3ce65-..." as 31.
	id, err := strconv.ParseInt(ref.ProjectID(), 10, 64)
	if err != nil || strconv.FormatInt(id, 10) != ref.ProjectID() {
		return 0, false
	}
	return id, true
}

// mark records that the names are about to change and answers their marks. It
// answers none for a project that has no GUID. A deleted project still has the
// one its copies are under. Without create it marks only for a project that has
// copies.
func (s *store) mark(ctx context.Context, projectID int64, names []string, create bool) ([]mark, error) {
	rows, err := s.set.pool.Query(ctx, `
WITH project AS (
    SELECT COALESCE((SELECT uuid FROM centry.project WHERE id = $2),
                    (SELECT guid FROM elitea_storage.guid_projects WHERE store = $1 AND project_id = $2)) AS guid
), known AS (
    INSERT INTO elitea_storage.guid_projects (store, project_id, guid)
    SELECT $1, $2, guid FROM project WHERE guid IS NOT NULL AND $4
    ON CONFLICT (store, project_id) DO NOTHING
), marked AS (
    INSERT INTO elitea_storage.guid_copies AS c (store, project_id, name)
    SELECT $1, $2, name FROM project, (SELECT DISTINCT unnest($3::text[]) AS name ORDER BY 1) AS wanted
     WHERE guid IS NOT NULL
       AND ($4 OR EXISTS (SELECT 1 FROM elitea_storage.guid_projects WHERE store = $1 AND project_id = $2))
    ON CONFLICT (store, project_id, name) DO UPDATE
       SET revision = c.revision + 1, pending = true, marked_at = clock_timestamp()
    RETURNING c.name, c.revision
)
SELECT marked.name, marked.revision, project.guid FROM marked, project`, s.name, projectID, names, create)
	if err != nil {
		return nil, fmt.Errorf("guid copies: mark: %w", err)
	}
	marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mark, error) {
		m := mark{projectID: projectID}
		return m, row.Scan(&m.name, &m.revision, &m.guid)
	})
	if err != nil {
		return nil, fmt.Errorf("guid copies: mark: %w", err)
	}
	return marks, nil
}

// forget removes the rows of objects that are gone under both names. It answers
// the marks that a later writer has replaced.
func (s *store) forget(ctx context.Context, marks []mark) ([]mark, error) {
	names, revisions := make([]string, len(marks)), make([]int64, len(marks))
	for i, m := range marks {
		names[i], revisions[i] = m.name, m.revision
	}
	rows, err := s.set.pool.Query(ctx, `
DELETE FROM elitea_storage.guid_copies AS c USING unnest($3::text[], $4::bigint[]) AS gone(name, revision)
 WHERE c.store = $1 AND c.project_id = $2 AND c.name = gone.name AND c.revision = gone.revision
RETURNING c.name`, s.name, marks[0].projectID, names, revisions)
	if err != nil {
		return nil, fmt.Errorf("guid copies: clear marks: %w", err)
	}
	cleared, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("guid copies: clear marks: %w", err)
	}
	var lost []mark
	for _, m := range marks {
		if !slices.Contains(cleared, m.name) {
			lost = append(lost, m)
		}
	}
	return lost, nil
}

// expectUpload records until when a client can store bytes this process does not
// see.
func (s *store) expectUpload(ctx context.Context, projectID int64, ttl time.Duration) error {
	if _, err := s.set.pool.Exec(ctx, `
INSERT INTO elitea_storage.guid_projects AS p (store, project_id, guid, uploads_until)
SELECT $1, $2::bigint, uuid, clock_timestamp() + $3::interval FROM centry.project WHERE id = $2::bigint
ON CONFLICT (store, project_id) DO UPDATE SET uploads_until = GREATEST(p.uploads_until, EXCLUDED.uploads_until)`,
		s.name, projectID, ttl); err != nil {
		return fmt.Errorf("guid copies: record an upload: %w", err)
	}
	return nil
}

/* ── converge ──────────────────────────────────────────────────────────── */

// row is the state of one object at its last agreement.
type row struct {
	revision       int64
	pending        bool
	markedAt       time.Time
	sourceETag     string
	sourceModified time.Time
	copyETag       string
}

// agrees reports that the row describes exactly these two versions.
func (r row) agrees(source, twin storage.ObjectInfo) bool {
	return r.sourceETag != "" && r.copyETag != "" &&
		r.sourceETag == etag(source) && r.sourceModified.Equal(seconds(source.LastModified)) && r.copyETag == etag(twin)
}

// etag and seconds make the values of a HEAD and of a listing comparable: one
// quotes the ETag and rounds the time, the other may not.
func etag(info storage.ObjectInfo) string { return strings.Trim(info.ETag, `"`) }

func seconds(t time.Time) time.Time { return t.UTC().Truncate(time.Second) }

// converge makes the copy equal to the object, or deletes it when the object is
// gone, and clears the mark. It reports whether the copy had to change.
//
// The old name is read again after each change of the copy: a write or a delete
// that ran in the meantime is seen there, and converge starts again. The mark is
// cleared only at its own revision. When another writer has replaced it and is
// still at work, that writer finishes; when it has finished, this call may have
// undone its copy, so it marks the object again and starts again.
func (s *store) converge(ctx context.Context, m mark) (bool, error) {
	changed := false
	for range convergeRounds {
		stable, wrote, err := s.convergeOnce(ctx, m)
		changed = changed || wrote
		if err != nil {
			return changed, err
		}
		if !stable {
			continue
		}
		state, err := s.rows(ctx, m.projectID, []string{m.name})
		if err != nil {
			return changed, err
		}
		if now, ok := state[m.name]; (ok && (now.pending || now.revision == m.revision)) || (!ok && !wrote) {
			return changed, nil
		}
		marks, err := s.mark(ctx, m.projectID, []string{m.name}, false)
		if err != nil || len(marks) == 0 || marks[0].guid != m.guid {
			return changed, err
		}
		m = marks[0]
	}
	return changed, errors.New("guid copies: the object changed during every attempt to copy it")
}

// reconverge marks an object again and converges it.
func (s *store) reconverge(ctx context.Context, m mark) (bool, error) {
	marks, err := s.mark(ctx, m.projectID, []string{m.name}, false)
	if err != nil || len(marks) == 0 {
		return false, err
	}
	return s.converge(ctx, marks[0])
}

// convergeOnce is one attempt. stable is false when the object changed during
// it.
func (s *store) convergeOnce(ctx context.Context, m mark) (stable, wrote bool, err error) {
	source, err := s.Stat(ctx, m.old())
	if !s.fits(m) {
		if errors.Is(err, storage.ErrNotFound) {
			_, err := s.forget(ctx, []mark{m})
			return true, false, err
		}
		return false, false, errors.Join(ErrNameTooLong, err)
	}
	if errors.Is(err, storage.ErrNotFound) {
		if _, err := s.Stat(ctx, m.copy()); err == nil {
			wrote = true
		} else if !errors.Is(err, storage.ErrNotFound) {
			return false, false, err
		}
		if err := s.ObjectStore.Delete(ctx, m.copy()); err != nil && !errors.Is(err, storage.ErrNotFound) {
			return false, wrote, err
		}
		if _, err := s.Stat(ctx, m.old()); !errors.Is(err, storage.ErrNotFound) {
			return false, wrote, err
		}
		_, err := s.forget(ctx, []mark{m})
		return true, wrote, err
	}
	if err != nil {
		return false, false, err
	}
	state, err := s.rows(ctx, m.projectID, []string{m.name})
	if err != nil {
		return false, false, err
	}
	twin, err := s.Stat(ctx, m.copy())
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return false, false, err
	}
	if err != nil || !state[m.name].agrees(source, twin) {
		wrote = true
		twin, err = s.duplicate(ctx, m)
		if errors.Is(err, storage.ErrNotFound) {
			return false, true, nil
		}
		if err != nil {
			return false, true, err
		}
		after, err := s.Stat(ctx, m.old())
		if errors.Is(err, storage.ErrNotFound) {
			return false, true, nil
		}
		if err != nil {
			return false, true, err
		}
		if etag(after) != etag(source) || !after.LastModified.Equal(source.LastModified) {
			return false, true, nil
		}
	}
	if _, err := s.set.pool.Exec(ctx, `
UPDATE elitea_storage.guid_copies SET pending = false, source_etag = $5, source_modified = $6, copy_etag = $7
 WHERE store = $1 AND project_id = $2 AND name = $3 AND revision = $4`,
		s.name, m.projectID, m.name, m.revision, etag(source), seconds(source.LastModified), etag(twin)); err != nil {
		return false, wrote, fmt.Errorf("guid copies: clear a mark: %w", err)
	}
	return true, wrote, nil
}

// duplicate copies the object inside the store. Only a store that cannot do that
// for this object sends the bytes through this process.
func (s *store) duplicate(ctx context.Context, m mark) (storage.ObjectInfo, error) {
	info, err := storage.CopyObject(ctx, s.ObjectStore, m.old(), m.copy())
	if errors.Is(err, storage.ErrNotSupported) {
		var body io.ReadCloser
		if body, info, err = s.Get(ctx, m.old(), nil); err != nil {
			return info, err
		}
		defer func() { _ = body.Close() }()
		info, err = s.ObjectStore.Put(ctx, m.copy(), body, storage.PutOptions{ContentType: info.ContentType, ContentLength: info.Size})
	}
	if err == nil && etag(info) == "" {
		return s.Stat(ctx, m.copy())
	}
	return info, err
}

func (s *store) rows(ctx context.Context, projectID int64, names []string) (map[string]row, error) {
	found, err := s.set.pool.Query(ctx, `
SELECT name, revision, pending, marked_at, source_etag, COALESCE(source_modified, 'epoch'), copy_etag
  FROM elitea_storage.guid_copies WHERE store = $1 AND project_id = $2 AND name = ANY($3::text[])`, s.name, projectID, names)
	if err != nil {
		return nil, fmt.Errorf("guid copies: read marks: %w", err)
	}
	state := make(map[string]row, len(names))
	var (
		name string
		r    row
	)
	if _, err := pgx.ForEachRow(found, []any{&name, &r.revision, &r.pending, &r.markedAt, &r.sourceETag, &r.sourceModified, &r.copyETag}, func() error {
		state[name] = r
		return nil
	}); err != nil {
		return nil, fmt.Errorf("guid copies: read marks: %w", err)
	}
	return state, nil
}
