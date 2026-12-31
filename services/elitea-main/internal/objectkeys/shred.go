package objectkeys

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// settleMargin is added to the TTL of the key cache for the clocks.
const settleMargin = time.Minute

// Shred is the record of one destruction, as elitea_storage.key_shreds holds it.
// It holds no key material.
type Shred struct {
	// ID is the id of the row.
	ID      string
	Project objectids.ProjectID
	// Versions are the key versions that were destroyed.
	Versions   []int32
	ShreddedAt time.Time
}

// Evidence writes the record of a destruction outside the database: an object in
// the bucket and an audit event. It must be safe to repeat: the step that calls it
// runs again after a crash. It must never hold or log key material, and it has
// none to hold.
type Evidence interface {
	Record(ctx context.Context, shred Shred) error
}

// Shredder destroys the keys of a deleted project. It is the last step of the
// project delete (projectprovisioning, step key_shred).
type Shredder struct {
	db       DB
	evidence Evidence
	settle   time.Duration
}

// NewShredder builds the shredder over the platform database. evidence may be
// nil: the destruction is then recorded in the database only. ttl is the longest
// time that a process holds an opened key in memory (Options.CacheTTL of the
// store, DefaultTTL by default): a destruction is recorded as finished
// (key_shreds.finished_at) only after it, so that "finished" means that no
// process can open an object of the project any more.
func NewShredder(db DB, evidence Evidence, ttl time.Duration) (*Shredder, error) {
	if db == nil {
		return nil, errors.New("objectkeys: a database is required")
	}
	if ttl <= 0 || ttl > MaxTTL {
		return nil, fmt.Errorf("objectkeys: the TTL of the key cache must be positive and at most %s", MaxTTL)
	}
	return &Shredder{db: db, evidence: evidence, settle: ttl + settleMargin}, nil
}

// shredSQL destroys every key of the project and writes the row of the record, in
// one statement, so in one transaction: a crash leaves both or neither. It does
// nothing while a project row with the id exists. That is the guard against a
// project that was restored, or made again with the same id: its keys are its own
// and the delete that this statement belongs to is over (the journal supersedes
// it, and Provision refuses an id with an open journal row).
//
// No row comes back when there was no key, and then no record is written: a
// project that never had a key was never encrypted.
const shredSQL = `
WITH absent AS (
    SELECT NOT EXISTS (SELECT 1 FROM centry.project WHERE id = $1) AS ok
), destroyed AS (
    DELETE FROM elitea_storage.project_keys AS k
     USING absent
     WHERE k.project_guid = $1 AND absent.ok
    RETURNING k.version
), ledger AS (
    INSERT INTO elitea_storage.key_shreds (project_guid, versions)
    SELECT $1, array_agg(version ORDER BY version) FROM destroyed HAVING count(*) > 0
    RETURNING id::text, versions, shredded_at
)
SELECT id, versions, shredded_at FROM ledger`

// owedSQL is the rows whose record outside the database is still owed.
const owedSQL = `
SELECT id::text, versions, shredded_at
  FROM elitea_storage.key_shreds
 WHERE project_guid = $1 AND evidence_at IS NULL
 ORDER BY shredded_at
 LIMIT 1`

// ShredProject destroys the keys of project, and writes the record of it, in the
// database and outside it. It reports how many versions were destroyed by this
// call and how many records it wrote. It is repeatable: a crash after the
// destruction is made good by the next call, which writes the record that is
// still owed, and a call for a project that has nothing owed does nothing.
//
// It refuses while a project with the id exists (it destroys nothing then).
func (s *Shredder) ShredProject(ctx context.Context, project objectids.ProjectID) (destroyed, recorded int, err error) {
	if !project.Valid() {
		return 0, 0, errors.New("objectkeys: a project id is required to destroy its keys")
	}
	var found Shred
	switch err := s.db.QueryRow(ctx, shredSQL, project).Scan(&found.ID, &found.Versions, &found.ShreddedAt); {
	case errors.Is(err, pgx.ErrNoRows), missingTable(err):
		// No key, or the keys are not there at all: nothing to destroy.
	case err != nil:
		return 0, 0, fmt.Errorf("objectkeys: destroy the keys of a project: %w", err)
	default:
		destroyed = len(found.Versions)
	}
	for {
		shred := Shred{Project: project}
		err := s.db.QueryRow(ctx, owedSQL, project).Scan(&shred.ID, &shred.Versions, &shred.ShreddedAt)
		if errors.Is(err, pgx.ErrNoRows) || missingTable(err) {
			return destroyed, recorded, nil
		}
		if err != nil {
			return destroyed, recorded, fmt.Errorf("objectkeys: read the destructions that are owed a record: %w", err)
		}
		if s.evidence != nil {
			if err := s.evidence.Record(ctx, shred); err != nil {
				return destroyed, recorded, fmt.Errorf("objectkeys: record the destruction of the keys of a project: %w", err)
			}
		}
		if _, err := s.db.Exec(ctx, `UPDATE elitea_storage.key_shreds SET evidence_at = clock_timestamp() WHERE id = $1::uuid AND evidence_at IS NULL`, shred.ID); err != nil {
			return destroyed, recorded, fmt.Errorf("objectkeys: mark the record of a destruction: %w", err)
		}
		recorded++
	}
}

// FinishSettled sets finished_at on the destructions whose record is written and
// whose settle time (the TTL of the key cache and a minute) is over. It returns how many it finished. The
// project delete reconciler calls it on every pass.
func (s *Shredder) FinishSettled(ctx context.Context) (int64, error) {
	tag, err := s.db.Exec(ctx, `
UPDATE elitea_storage.key_shreds
   SET finished_at = clock_timestamp()
 WHERE finished_at IS NULL
   AND evidence_at IS NOT NULL
   AND shredded_at <= clock_timestamp() - make_interval(secs => $1::float8)`, s.settle.Seconds())
	if err != nil {
		if missingTable(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("objectkeys: finish the destructions that have settled: %w", err)
	}
	return tag.RowsAffected(), nil
}

// missingTable: the table of an older database, which has no keys.
func missingTable(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && (refused.Code == "42P01" || refused.Code == "3F000")
}
