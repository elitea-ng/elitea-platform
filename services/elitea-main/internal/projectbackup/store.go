package projectbackup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// DB is what the store needs of a pool or a transaction.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Job kinds and states of the journal.
const (
	KindBackup  = "backup"
	KindRestore = "restore"

	StateQueued    = "queued"
	StateRunning   = "running"
	StateSucceeded = "succeeded"
	// StatePartial ends a restore whose objects were written and whose later
	// parts (passwords and keys, members) failed. The report names the parts.
	StatePartial  = "partial"
	StateFailed   = "failed"
	StateCanceled = "canceled"

	TargetNewProject  = "new_project"
	TargetThisProject = "this_project"
)

// ErrInProgress means the project has a job that is queued or running.
var ErrInProgress = errors.New("projectbackup: a job of this project is running")

// ErrLimitReached means the project already keeps the most archives it may.
var ErrLimitReached = errors.New("projectbackup: the project keeps the most archives")

// ErrNotFound means no such job or archive in this project.
var ErrNotFound = errors.New("projectbackup: not found")

// Job is one row of the journal. SealedKey is held only while the job runs and
// it is never read back for display.
type Job struct {
	ID              string
	Project         string
	Kind            string
	State           string
	CreatedBy       string
	CreatedAt       time.Time
	StartedAt       *time.Time
	FinishedAt      *time.Time
	Attempts        int
	CancelRequested bool
	Categories      []string
	Encrypted       bool
	SealedKey       []byte
	ArchiveID       *string
	TargetMode      string
	TargetName      string
	TargetProject   *string
	ProgressDone    int
	ProgressTotal   int
	Report          json.RawMessage
	ErrorReason     string
	// AppliedAt is set in the transaction that wrote the objects of a restore.
	// A job that is taken again with it set never applies a second time.
	AppliedAt *time.Time
	// Applied is what the transaction and the steps after it recorded.
	Applied json.RawMessage
}

// Archive is one row of the archive table.
type Archive struct {
	ID         string
	Project    string
	Origin     string
	State      string
	CreatedBy  string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	ObjectKey  string
	Size       int64
	SHA256     string
	Encrypted  bool
	Categories []string
	Summary    json.RawMessage
}

// Store reads and writes the journal. All SQL names columns.
type Store struct{ db DB }

// NewStore builds a store on a pool.
func NewStore(db DB) *Store { return &Store{db: db} }

const jobColumns = `id::text, project_guid::text, kind, state, created_by::text, created_at, started_at, finished_at,
	attempts, cancel_requested, categories, encrypted, archive_id::text, COALESCE(target_mode, ''),
	COALESCE(target_name, ''), target_project_guid::text, progress_done, progress_total, report, COALESCE(error_reason, ''), applied_at, applied_report`

func scanJob(row pgx.Row) (Job, error) {
	var job Job
	err := row.Scan(&job.ID, &job.Project, &job.Kind, &job.State, &job.CreatedBy, &job.CreatedAt, &job.StartedAt, &job.FinishedAt,
		&job.Attempts, &job.CancelRequested, &job.Categories, &job.Encrypted, &job.ArchiveID, &job.TargetMode,
		&job.TargetName, &job.TargetProject, &job.ProgressDone, &job.ProgressTotal, &job.Report, &job.ErrorReason, &job.AppliedAt, &job.Applied)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	return job, err
}

// NewJob is what a request asks for.
type NewJob struct {
	// ID is chosen by the caller, because the sealed key is bound to it.
	ID         string
	Project    string
	Kind       string
	CreatedBy  string
	Categories []Category
	Encrypted  bool
	SealedKey  []byte
	ArchiveID  string
	TargetMode string
	TargetName string
	// TargetProject is the project that a restore into a new project writes to.
	TargetProject string
}

// CreateJob queues a job. The unique index refuses a second active job of the
// project, and so does this call, with ErrInProgress.
func (s *Store) CreateJob(ctx context.Context, in NewJob) (Job, error) {
	var archive any
	if in.ArchiveID != "" {
		archive = in.ArchiveID
	}
	var mode any
	if in.TargetMode != "" {
		mode = in.TargetMode
	}
	var name any
	if in.TargetName != "" {
		name = in.TargetName
	}
	var idArg any
	if in.ID != "" {
		idArg = in.ID
	}
	var targetProject any
	if in.TargetProject != "" {
		targetProject = in.TargetProject
	}
	var sealed any
	if len(in.SealedKey) > 0 {
		sealed = in.SealedKey
	}
	row := s.db.QueryRow(ctx, `
		INSERT INTO centry.project_backup_jobs
			(id, project_guid, kind, created_by, categories, encrypted, sealed_key, archive_id, target_mode, target_name, target_project_guid)
		VALUES (COALESCE($11::uuid, gen_random_uuid()), $1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING `+jobColumns,
		in.Project, in.Kind, in.CreatedBy, Names(in.Categories), in.Encrypted, sealed, archive, mode, name, targetProject, idArg)
	job, err := scanJob(row)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return Job{}, ErrInProgress
	}
	return job, err
}

// Job reads one job of a project.
func (s *Store) Job(ctx context.Context, project, id string) (Job, error) {
	return scanJob(s.db.QueryRow(ctx, `SELECT `+jobColumns+` FROM centry.project_backup_jobs WHERE project_guid = $1 AND id = $2`, project, id))
}

// Jobs lists the jobs of one kind of a project, newest first.
func (s *Store) Jobs(ctx context.Context, project, kind string, limit int) ([]Job, error) {
	rows, err := s.db.Query(ctx, `SELECT `+jobColumns+` FROM centry.project_backup_jobs
		WHERE project_guid = $1 AND kind = $2 ORDER BY created_at DESC, id LIMIT $3`, project, kind, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

// Claim takes one job that is queued, or running with a lease that ran out, for
// owner, and returns it with its sealed key. The row is locked with SKIP LOCKED
// so two workers never take the same one.
func (s *Store) Claim(ctx context.Context, owner string, lease time.Duration) (Job, bool, error) {
	// A job that nobody can finish is ended first, so its key is gone before a
	// worker could take the job again.
	if _, err := s.EndStuck(ctx); err != nil {
		return Job{}, false, err
	}
	var id string
	var sealed []byte
	err := s.db.QueryRow(ctx, `
		UPDATE centry.project_backup_jobs SET
			state = 'running', lease_owner = $1, lease_until = clock_timestamp() + $2::interval,
			heartbeat_at = clock_timestamp(), started_at = COALESCE(started_at, clock_timestamp()),
			attempts = attempts + 1
		WHERE id = (
			SELECT id FROM centry.project_backup_jobs
			WHERE state = 'queued' OR (state = 'running' AND lease_until < clock_timestamp())
			ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id::text, sealed_key`, owner, fmt.Sprintf("%d seconds", int(lease.Seconds()))).Scan(&id, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	job, err := scanJob(s.db.QueryRow(ctx, `SELECT `+jobColumns+` FROM centry.project_backup_jobs WHERE id = $1`, id))
	if err != nil {
		return Job{}, false, err
	}
	if job.Kind == KindBackup && job.Attempts > 1 {
		// The earlier attempt died with an archive half made: it is ended here,
		// and the sweep removes its bytes.
		if _, err := s.db.Exec(ctx, `UPDATE centry.project_backup_archives SET state = 'failed'
			WHERE job_id = $1::uuid AND state = 'pending'`, id); err != nil {
			return Job{}, false, err
		}
	}
	job.SealedKey = sealed
	return job, true, nil
}

// Heartbeat renews the lease. It answers false when the job is no longer this
// worker's, and the cancel flag.
func (s *Store) Heartbeat(ctx context.Context, id, owner string, lease time.Duration, done, total int) (owned, cancel bool, err error) {
	err = s.db.QueryRow(ctx, `
		UPDATE centry.project_backup_jobs SET lease_until = clock_timestamp() + $3::interval,
			heartbeat_at = clock_timestamp(), progress_done = $4, progress_total = $5
		WHERE id = $1 AND lease_owner = $2 AND state = 'running'
		RETURNING cancel_requested`, id, owner, fmt.Sprintf("%d seconds", int(lease.Seconds())), done, total).Scan(&cancel)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	return err == nil, cancel, err
}

// RequestCancel sets the flag. A queued job ends at once. A restore that has
// written its definitions takes no flag: it finishes, and the caller sees that
// from AppliedAt.
func (s *Store) RequestCancel(ctx context.Context, project, id string) (Job, error) {
	if _, err := s.db.Exec(ctx, `
		UPDATE centry.project_backup_jobs SET cancel_requested = true,
			state = CASE WHEN state = 'queued' THEN 'canceled' ELSE state END,
			finished_at = CASE WHEN state = 'queued' THEN clock_timestamp() ELSE finished_at END,
			sealed_key = CASE WHEN state = 'queued' THEN NULL ELSE sealed_key END
		WHERE project_guid = $1 AND id = $2 AND state IN ('queued', 'running') AND applied_at IS NULL`, project, id); err != nil {
		return Job{}, err
	}
	return s.Job(ctx, project, id)
}

// Finish ends a job. The sealed key is deleted in the same statement. The
// reason is a fixed code, never text of the archive.
func (s *Store) Finish(ctx context.Context, id, owner, state, reason string, archiveID string, report any) error {
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	var archive any
	if archiveID != "" {
		archive = archiveID
	}
	_, err = s.db.Exec(ctx, `
		UPDATE centry.project_backup_jobs SET state = $3, error_reason = NULLIF($4, ''),
			archive_id = COALESCE($5::uuid, archive_id), report = $6::jsonb,
			finished_at = clock_timestamp(), lease_until = NULL, sealed_key = NULL
		WHERE id = $1 AND lease_owner = $2 AND state = 'running'`, id, owner, state, reason, archive, string(data))
	return err
}

// SetTarget records the project that a restore made.
func (s *Store) SetTarget(ctx context.Context, id, project string) error {
	_, err := s.db.Exec(ctx, `UPDATE centry.project_backup_jobs SET target_project_guid = $2 WHERE id = $1`, id, project)
	return err
}

// MarkAppliedSQL is the statement that marks a restore as applied. The sink
// runs it in the SAME transaction as the objects, with the job id and the
// report of the apply as JSON, so that no crash can leave objects without the
// marker. It changes nothing when the marker is set.
const MarkAppliedSQL = `UPDATE centry.project_backup_jobs SET applied_at = COALESCE(applied_at, clock_timestamp()),
	applied_report = CASE WHEN applied_at IS NULL THEN $2::jsonb ELSE applied_report END WHERE id = $1::uuid`

// MarkApplied is the same statement run on its own. A sink that wrote the
// marker itself makes this a no-op; a test sink that did not gets it here.
func (s *Store) MarkApplied(ctx context.Context, id string, report any) error {
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, MarkAppliedSQL, id, string(data))
	return err
}

// SaveApplied replaces the report of an applied job: the steps after the apply
// record what they did, so that a job that is taken again repeats none of them.
func (s *Store) SaveApplied(ctx context.Context, id string, report any) error {
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE centry.project_backup_jobs SET applied_report = $2::jsonb
		WHERE id = $1::uuid AND applied_at IS NOT NULL`, id, string(data))
	return err
}

// LinkArchive records which backup job makes an archive.
func (s *Store) LinkArchive(ctx context.Context, archiveID, jobID string) error {
	_, err := s.db.Exec(ctx, `UPDATE centry.project_backup_archives SET job_id = $2::uuid WHERE id = $1::uuid`, archiveID, jobID)
	return err
}

// ObjectKeyFor is where the bytes of an archive are stored. It depends on the
// id only, so a sweep removes the bytes of a row that never learned its key.
func ObjectKeyFor(archiveID string) string { return "archives/" + archiveID }

// DropSealedKeys removes the key of every job that is finished. It is a
// backstop for a crash between the end of a job and its Finish.
func (s *Store) DropSealedKeys(ctx context.Context) (int64, error) {
	tag, err := s.db.Exec(ctx, `UPDATE centry.project_backup_jobs SET sealed_key = NULL
		WHERE sealed_key IS NOT NULL AND state IN ('succeeded', 'partial', 'failed', 'canceled')`)
	return tag.RowsAffected(), err
}

const archiveColumns = `id::text, project_guid::text, origin, state, created_by::text, created_at, expires_at,
	COALESCE(object_key, ''), COALESCE(size_bytes, 0), COALESCE(sha256, ''), encrypted, categories, summary`

func scanArchive(row pgx.Row) (Archive, error) {
	var a Archive
	err := row.Scan(&a.ID, &a.Project, &a.Origin, &a.State, &a.CreatedBy, &a.CreatedAt, &a.ExpiresAt,
		&a.ObjectKey, &a.Size, &a.SHA256, &a.Encrypted, &a.Categories, &a.Summary)
	if errors.Is(err, pgx.ErrNoRows) {
		return Archive{}, ErrNotFound
	}
	return a, err
}

// CreateArchive adds a pending archive row. At most MaxKept rows of a project
// are live; the check and the insert are one statement under an advisory lock.
func (s *Store) CreateArchive(ctx context.Context, project, origin, person string, encrypted bool, categories []Category) (Archive, error) {
	// An upload is a preview for a restore: it does not use one of the kept
	// backups, it lives a day, and a project holds a few at once.
	keep, limit := KeepFor, MaxKept
	if origin == "upload" {
		keep, limit = UploadKeepFor, MaxUploads
	}
	row := s.db.QueryRow(ctx, `
		WITH locked AS (SELECT pg_advisory_xact_lock(hashtextextended('project_backup_archives:' || $1::uuid::text, 0))),
		live AS (SELECT count(*) AS n FROM centry.project_backup_archives, locked
			WHERE project_guid = $1::uuid AND origin = $2 AND state IN ('pending', 'ready') AND expires_at > clock_timestamp())
		INSERT INTO centry.project_backup_archives (project_guid, origin, state, created_by, expires_at, encrypted, categories)
		SELECT $1::uuid, $2, 'pending', $3::uuid, clock_timestamp() + $4::interval, $5, $6 FROM live WHERE live.n < $7
		RETURNING `+archiveColumns,
		project, origin, person, fmt.Sprintf("%d hours", int(keep.Hours())), encrypted, Names(categories), limit)
	archive, err := scanArchive(row)
	if errors.Is(err, ErrNotFound) {
		return Archive{}, ErrLimitReached
	}
	return archive, err
}

// ReadyArchive records the bytes of an archive that was stored.
func (s *Store) ReadyArchive(ctx context.Context, id, objectKey string, size int64, sha string, summary any) error {
	data, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE centry.project_backup_archives SET state = 'ready', object_key = $2, size_bytes = $3,
		sha256 = $4, summary = $5::jsonb WHERE id = $1 AND state = 'pending'`, id, objectKey, size, sha, string(data))
	return err
}

// FailArchive marks an archive that could not be made.
func (s *Store) FailArchive(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, `UPDATE centry.project_backup_archives SET state = 'failed' WHERE id = $1 AND state = 'pending'`, id)
	return err
}

// Archive reads one archive of a project that is not deleted.
func (s *Store) Archive(ctx context.Context, project, id string) (Archive, error) {
	return scanArchive(s.db.QueryRow(ctx, `SELECT `+archiveColumns+` FROM centry.project_backup_archives
		WHERE project_guid = $1 AND id = $2 AND state <> 'deleted'`, project, id))
}

// Archives lists the live archives of a project that a backup made.
func (s *Store) Archives(ctx context.Context, project string) ([]Archive, error) {
	rows, err := s.db.Query(ctx, `SELECT `+archiveColumns+` FROM centry.project_backup_archives
		WHERE project_guid = $1 AND origin = 'backup' AND state <> 'deleted' ORDER BY created_at DESC LIMIT $2`, project, MaxKept*2)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Archive
	for rows.Next() {
		archive, err := scanArchive(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, archive)
	}
	return out, rows.Err()
}

// DeleteArchive marks an archive deleted and returns its object key so the
// caller can remove the bytes.
func (s *Store) DeleteArchive(ctx context.Context, project, id string) (string, error) {
	var key string
	err := s.db.QueryRow(ctx, `UPDATE centry.project_backup_archives SET state = 'deleted'
		WHERE project_guid = $1 AND id = $2 AND state <> 'deleted' RETURNING COALESCE(object_key, '')`, project, id).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return key, err
}

// Expired marks the archives past their time deleted and returns them.
func (s *Store) Expired(ctx context.Context, limit int) ([]Archive, error) {
	// An archive that a queued or running job reads is never taken (the delete
	// of a preview refuses it the same way). A failed archive goes at once, and
	// so does a ready backup whose job did not succeed.
	rows, err := s.db.Query(ctx, `UPDATE centry.project_backup_archives SET state = 'deleted'
		WHERE id IN (SELECT a.id FROM centry.project_backup_archives a
			WHERE ((a.state IN ('pending', 'ready', 'failed') AND a.expires_at < clock_timestamp())
				OR a.state = 'failed'
				OR (a.origin = 'backup' AND a.state = 'ready' AND a.job_id IS NOT NULL AND EXISTS (
					SELECT 1 FROM centry.project_backup_jobs j WHERE j.id = a.job_id AND j.state IN ('failed', 'canceled'))))
			AND NOT EXISTS (SELECT 1 FROM centry.project_backup_jobs r
				WHERE r.archive_id = a.id AND r.state IN ('queued', 'running'))
			LIMIT $1 FOR UPDATE OF a SKIP LOCKED)
		RETURNING `+archiveColumns, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Archive
	for rows.Next() {
		archive, err := scanArchive(rows)
		if err != nil {
			return nil, err
		}
		archive.ObjectKey = ObjectKeyFor(archive.ID)
		out = append(out, archive)
	}
	return out, rows.Err()
}

// ReadyUploaded marks an uploaded archive as stored. The summary is empty: the
// manifest of the file is read when it is previewed.
func (s *Store) ReadyUploaded(ctx context.Context, id, objectKey string, size int64, sha string, encrypted bool) error {
	_, err := s.db.Exec(ctx, `UPDATE centry.project_backup_archives SET state = 'ready', object_key = $2, size_bytes = $3,
		sha256 = $4, encrypted = $5 WHERE id = $1 AND state = 'pending' AND origin = 'upload'`, id, objectKey, size, sha, encrypted)
	return err
}

// Attempt counts one try of a person to open an encrypted archive and answers
// whether it is within the limit of max tries in the window. The count is in
// the database, so it holds across replicas. The try is written first and then
// counted, so two tries at the same moment can both be refused but never both
// let through past the limit. A refused try is taken back. An error is returned
// as an error: the caller refuses, never allows.
func (s *Store) Attempt(ctx context.Context, person string, max int, window time.Duration) (bool, error) {
	span := fmt.Sprintf("%d seconds", int(window.Seconds()))
	if _, err := s.db.Exec(ctx, `DELETE FROM centry.project_backup_attempts WHERE person = $1::uuid AND at < clock_timestamp() - $2::interval`, person, span); err != nil {
		return false, err
	}
	var id string
	if err := s.db.QueryRow(ctx, `INSERT INTO centry.project_backup_attempts (person) VALUES ($1::uuid) RETURNING id::text`, person).Scan(&id); err != nil {
		return false, err
	}
	var used int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM centry.project_backup_attempts WHERE person = $1::uuid`, person).Scan(&used); err != nil {
		return false, err
	}
	if used > max {
		_, err := s.db.Exec(ctx, `DELETE FROM centry.project_backup_attempts WHERE id = $1::uuid`, id)
		return false, err
	}
	return true, nil
}

// MaxJobAge is how long a job may stay unfinished. A job older than this ends
// as failed, and its sealed key is deleted with it.
const MaxJobAge = 24 * time.Hour

// MaxAttempts is how often a job may be taken. A job whose worker keeps dying
// ends as failed after this many tries.
const MaxAttempts = 5

// EndStuck ends the jobs that cannot go on, and deletes their sealed keys in
// the same statement:
//
//   - a running job that was cancelled and whose worker died (the lease ran
//     out) ends as canceled, and is not resumed;
//   - a job older than MaxJobAge, or taken MaxAttempts times, ends as failed.
//
// It is the cleanup for a crash: the key of a job never outlives the job.
func (s *Store) EndStuck(ctx context.Context) (int64, error) {
	// A job whose lease is still valid has a live worker and is never ended
	// here, however old it is or however often it was taken. A restore that
	// was applied ends as partial, with the report of what was written.
	tag, err := s.db.Exec(ctx, `
		UPDATE centry.project_backup_jobs SET
			state = CASE WHEN applied_at IS NOT NULL THEN 'partial' WHEN cancel_requested THEN 'canceled' ELSE 'failed' END,
			error_reason = CASE WHEN applied_at IS NOT NULL OR NOT cancel_requested THEN 'expired' ELSE NULL END,
			report = CASE WHEN applied_at IS NOT NULL THEN COALESCE(applied_report, report) ELSE report END,
			finished_at = clock_timestamp(), lease_until = NULL, sealed_key = NULL
		WHERE state IN ('queued', 'running')
			AND (state = 'queued' OR lease_until IS NULL OR lease_until < clock_timestamp())
			AND ((state = 'running' AND cancel_requested)
				OR created_at < clock_timestamp() - $1::interval
				OR attempts >= $2)`, fmt.Sprintf("%d hours", int(MaxJobAge.Hours())), MaxAttempts)
	return tag.RowsAffected(), err
}

// JobRetention is how long a finished job row (and a deleted archive row) is
// kept: the list of restores and the report of a restore reach back this far.
const JobRetention = 90 * 24 * time.Hour

// DeleteOldRows removes finished jobs and deleted archives older than
// JobRetention. It answers how many rows it removed.
func (s *Store) DeleteOldRows(ctx context.Context) (int64, error) {
	span := fmt.Sprintf("%d hours", int(JobRetention.Hours()))
	jobs, err := s.db.Exec(ctx, `DELETE FROM centry.project_backup_jobs
		WHERE state IN ('succeeded', 'partial', 'failed', 'canceled') AND finished_at < clock_timestamp() - $1::interval`, span)
	if err != nil {
		return 0, err
	}
	archives, err := s.db.Exec(ctx, `DELETE FROM centry.project_backup_archives
		WHERE state = 'deleted' AND created_at < clock_timestamp() - $1::interval`, span)
	return jobs.RowsAffected() + archives.RowsAffected(), err
}

// AbandonedTarget is a project that a restore into a new project made and that
// nothing was ever applied to.
type AbandonedTarget struct{ Job, Project string }

// AbandonedTargets lists the projects that ended jobs of a restore into a new
// project still hold with nothing applied: the job failed, was cancelled or
// expired before the transaction of the objects. A job that applied keeps its
// project.
func (s *Store) AbandonedTargets(ctx context.Context, limit int) ([]AbandonedTarget, error) {
	rows, err := s.db.Query(ctx, `SELECT id::text, target_project_guid::text FROM centry.project_backup_jobs
		WHERE kind = 'restore' AND target_mode = 'new_project' AND target_project_guid IS NOT NULL
			AND applied_at IS NULL AND state IN ('failed', 'canceled') ORDER BY finished_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AbandonedTarget
	for rows.Next() {
		var a AbandonedTarget
		if err := rows.Scan(&a.Job, &a.Project); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// UploadKeepFor is how long an uploaded archive (a restore preview) is kept.
const UploadKeepFor = 24 * time.Hour

// MaxUploads is how many uploaded archives a project holds at once.
const MaxUploads = 5

// PersonName reads the display name of a person for a list, or the e-mail address
// when there is no name. It answers an empty text when the account is gone.
func (s *Store) PersonName(ctx context.Context, person string) string {
	var name string
	if err := s.db.QueryRow(ctx, `SELECT COALESCE(NULLIF(name, ''), email, '') FROM public.auth_core__user WHERE id = $1::uuid`, person).Scan(&name); err != nil {
		return ""
	}
	return name
}

// ProjectName reads the name of a project, for the name of a download. It answers
// an empty text when the project has none or cannot be read.
func (s *Store) ProjectName(ctx context.Context, project string) string {
	var name string
	if err := s.db.QueryRow(ctx, `SELECT COALESCE(name, '') FROM centry.project WHERE id = $1::uuid`, project).Scan(&name); err != nil {
		return ""
	}
	return name
}

// HasActiveJob says whether the project has a job that is queued or running.
func (s *Store) HasActiveJob(ctx context.Context, project string) (bool, error) {
	var n int
	err := s.db.QueryRow(ctx, `SELECT count(*) FROM centry.project_backup_jobs WHERE project_guid = $1::uuid AND state IN ('queued', 'running')`, project).Scan(&n)
	return n > 0, err
}

// ArchiveInUse says whether a queued or running job reads the archive.
func (s *Store) ArchiveInUse(ctx context.Context, id string) (bool, error) {
	var n int
	err := s.db.QueryRow(ctx, `SELECT count(*) FROM centry.project_backup_jobs WHERE archive_id = $1::uuid AND state IN ('queued', 'running')`, id).Scan(&n)
	return n > 0, err
}

// RestoreSource says where the archive of a restore came from.
type RestoreSource struct {
	// Origin is "backup" (a kept backup of this project) or "upload".
	Origin    string
	CreatedAt time.Time
	// BackupID is the backup job that made a kept archive; "" for an upload.
	BackupID string
}

// RestoreSources answers the source of the archives of some restores, deleted
// archives included: the row stays after the bytes are gone.
func (s *Store) RestoreSources(ctx context.Context, project string, archiveIDs []string) (map[string]RestoreSource, error) {
	out := map[string]RestoreSource{}
	if len(archiveIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT a.id::text, a.origin, a.created_at,
			COALESCE((SELECT j.id::text FROM centry.project_backup_jobs j WHERE j.archive_id = a.id AND j.kind = 'backup' LIMIT 1), '')
		FROM centry.project_backup_archives a WHERE a.project_guid = $1::uuid AND a.id = ANY($2::uuid[])`, project, archiveIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var source RestoreSource
		if err := rows.Scan(&id, &source.Origin, &source.CreatedAt, &source.BackupID); err != nil {
			return nil, err
		}
		out[id] = source
	}
	return out, rows.Err()
}

// SaveLedger records, before the first write of a restore, what the job is about
// to put outside the transaction of the objects (saved credentials and the values
// of toolkits), so that a job that does not finish can be cleaned up. It holds
// names only. The apply replaces it with the report.
func (s *Store) SaveLedger(ctx context.Context, id string, led any) error {
	data, err := json.Marshal(map[string]any{ledgerKey: led})
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE centry.project_backup_jobs SET applied_report = $2::jsonb
		WHERE id = $1::uuid AND applied_at IS NULL`, id, string(data))
	return err
}

// ClearLedger forgets the ledger of a job that was cleaned up.
func (s *Store) ClearLedger(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, `UPDATE centry.project_backup_jobs SET applied_report = NULL
		WHERE id = $1::uuid AND applied_at IS NULL`, id)
	return err
}

// ledgerOf reads the ledger of a job that was never applied.
func ledgerOf(job Job) (ledger, bool) {
	var holder struct {
		Ledger *ledger `json:"credential_ledger"`
	}
	if job.AppliedAt != nil || len(job.Applied) == 0 || json.Unmarshal(job.Applied, &holder) != nil || holder.Ledger == nil {
		return ledger{}, false
	}
	return *holder.Ledger, true
}

// AbandonedLedgers lists the restores into an existing project that ended
// without applying and still hold a ledger: what they wrote must be removed. A
// restore into a new project loses its project whole, so none is listed.
func (s *Store) AbandonedLedgers(ctx context.Context, limit int) ([]Job, error) {
	rows, err := s.db.Query(ctx, `SELECT `+jobColumns+` FROM centry.project_backup_jobs
		WHERE kind = 'restore' AND target_mode = 'this_project' AND applied_at IS NULL
			AND state IN ('failed', 'canceled') AND applied_report ? 'credential_ledger'
		ORDER BY finished_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	return out, rows.Err()
}
