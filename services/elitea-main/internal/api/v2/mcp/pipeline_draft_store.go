package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const (
	// PipelineDraftTTL is the inactivity lifetime of a stateful pipeline draft session.
	PipelineDraftTTL = 1 * time.Hour

	// MaxPipelineDraftRevision bounds how many CAS revisions a single draft may advance.
	MaxPipelineDraftRevision = 10_000

	// MaxPipelineDraftDocBytes bounds serialized draft JSONB state well below PostgreSQL TOAST limits.
	MaxPipelineDraftDocBytes = 768 * 1024

	// pipelineDraftSweepBatchSize bounds expired draft rows deleted per sweep.
	pipelineDraftSweepBatchSize = 256
)

var (
	// ErrDraftNotFound reports a missing, expired, or foreign-owned draft session.
	ErrDraftNotFound = errors.New("pipeline draft session not found")
	// ErrDraftRevisionConflict reports an optimistic CAS mismatch on expected_revision.
	ErrDraftRevisionConflict = errors.New("pipeline draft revision conflict")
	// ErrDraftRevisionLimit reports a draft session that reached MaxPipelineDraftRevision.
	ErrDraftRevisionLimit = errors.New("pipeline draft revision limit reached")
	// ErrDraftTooLarge reports a draft JSON payload exceeding MaxPipelineDraftDocBytes.
	ErrDraftTooLarge = errors.New("pipeline draft document exceeds byte limit")
)

// PipelineDraftSession mirrors `<tenant>.pipeline_draft_sessions` (migration 0258).
type PipelineDraftSession struct {
	ID            string                          `json:"id"`
	ProjectID     objectids.ProjectID             `json:"project_id"`
	UserID        objectids.UserID                `json:"user_id"`
	Revision      int                             `json:"revision"`
	DocJSON       json.RawMessage                 `json:"doc_json"`
	TriggerType   string                          `json:"trigger_type"`
	ApplicationID *objectids.ApplicationID        `json:"application_id,omitempty"`
	VersionID     *objectids.ApplicationVersionID `json:"version_id,omitempty"`
	CreatedAt     time.Time                       `json:"created_at"`
	UpdatedAt     time.Time                       `json:"updated_at"`
	ExpiresAt     time.Time                       `json:"expires_at"`
}

// PipelineDraftStore persists and atomically updates tenant-scoped pipeline draft sessions.
type PipelineDraftStore interface {
	Create(ctx context.Context, session PipelineDraftSession) (PipelineDraftSession, error)
	Get(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID, draftID string, now time.Time) (*PipelineDraftSession, error)
	CompareAndSwap(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID, draftID string, expectedRevision int, nextDoc json.RawMessage, now time.Time) (*PipelineDraftSession, error)
	CompareAndSwapWithTarget(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID, draftID string, expectedRevision int, nextDoc json.RawMessage, applicationID *objectids.ApplicationID, versionID *objectids.ApplicationVersionID, now time.Time) (*PipelineDraftSession, error)
	SweepExpired(ctx context.Context, projectID objectids.ProjectID, now time.Time, limit int) (int64, error)
}

func validDraftID(raw string) (string, bool) {
	parsed, err := uuid.Parse(raw)
	if err != nil {
		return "", false
	}
	return parsed.String(), true
}

func copyDraftSession(src PipelineDraftSession) PipelineDraftSession {
	cp := src
	if src.ApplicationID != nil {
		v := *src.ApplicationID
		cp.ApplicationID = &v
	}
	if src.VersionID != nil {
		v := *src.VersionID
		cp.VersionID = &v
	}
	cp.DocJSON = append(json.RawMessage(nil), src.DocJSON...)
	return cp
}

// MemoryPipelineDraftStore is a concurrency-safe in-memory draft store matching Postgres semantics.
type MemoryPipelineDraftStore struct {
	mu   sync.Mutex
	rows map[string]PipelineDraftSession
}

// NewMemoryPipelineDraftStore constructs an empty in-memory pipeline draft store.
func NewMemoryPipelineDraftStore() *MemoryPipelineDraftStore {
	return &MemoryPipelineDraftStore{rows: make(map[string]PipelineDraftSession)}
}

func (m *MemoryPipelineDraftStore) Create(_ context.Context, session PipelineDraftSession) (PipelineDraftSession, error) {
	id, ok := validDraftID(session.ID)
	if !ok {
		return PipelineDraftSession{}, errors.New("invalid draft id")
	}
	if len(session.DocJSON) > MaxPipelineDraftDocBytes {
		return PipelineDraftSession{}, ErrDraftTooLarge
	}
	session.ID = id
	if session.Revision <= 0 {
		session.Revision = 1
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.rows[id]; exists {
		return PipelineDraftSession{}, errors.New("duplicate draft id")
	}
	m.rows[id] = copyDraftSession(session)
	return copyDraftSession(session), nil
}

func (m *MemoryPipelineDraftStore) Get(_ context.Context, projectID objectids.ProjectID, userID objectids.UserID, draftID string, now time.Time) (*PipelineDraftSession, error) {
	id, ok := validDraftID(draftID)
	if !ok {
		return nil, ErrDraftNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	row, found := m.rows[id]
	if !found || row.ProjectID != projectID || row.UserID != userID || !row.ExpiresAt.After(now) {
		return nil, ErrDraftNotFound
	}
	cp := copyDraftSession(row)
	return &cp, nil
}

func (m *MemoryPipelineDraftStore) CompareAndSwap(
	ctx context.Context,
	projectID objectids.ProjectID, userID objectids.UserID,
	draftID string,
	expectedRevision int,
	nextDoc json.RawMessage,
	now time.Time,
) (*PipelineDraftSession, error) {
	return m.CompareAndSwapWithTarget(ctx, projectID, userID, draftID, expectedRevision, nextDoc, nil, nil, now)
}

func (m *MemoryPipelineDraftStore) CompareAndSwapWithTarget(
	_ context.Context,
	projectID objectids.ProjectID, userID objectids.UserID,
	draftID string,
	expectedRevision int,
	nextDoc json.RawMessage,
	applicationID *objectids.ApplicationID, versionID *objectids.ApplicationVersionID,
	now time.Time,
) (*PipelineDraftSession, error) {
	id, ok := validDraftID(draftID)
	if !ok {
		return nil, ErrDraftNotFound
	}
	if len(nextDoc) > MaxPipelineDraftDocBytes {
		return nil, ErrDraftTooLarge
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	row, found := m.rows[id]
	if !found || row.ProjectID != projectID || row.UserID != userID || !row.ExpiresAt.After(now) {
		return nil, ErrDraftNotFound
	}
	if row.Revision >= MaxPipelineDraftRevision {
		return nil, ErrDraftRevisionLimit
	}
	if row.Revision != expectedRevision {
		return nil, ErrDraftRevisionConflict
	}
	row.Revision++
	row.DocJSON = append(json.RawMessage(nil), nextDoc...)
	if applicationID != nil && applicationID.Valid() {
		v := *applicationID
		row.ApplicationID = &v
	}
	if versionID != nil && versionID.Valid() {
		v := *versionID
		row.VersionID = &v
	}
	row.UpdatedAt = now.UTC()
	row.ExpiresAt = now.UTC().Add(PipelineDraftTTL)
	m.rows[id] = row
	cp := copyDraftSession(row)
	return &cp, nil
}

func (m *MemoryPipelineDraftStore) SweepExpired(_ context.Context, projectID objectids.ProjectID, now time.Time, limit int) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 {
		limit = pipelineDraftSweepBatchSize
	}
	var swept int64
	for id, row := range m.rows {
		if row.ProjectID == projectID && !row.ExpiresAt.After(now) {
			delete(m.rows, id)
			swept++
			if int(swept) >= limit {
				break
			}
		}
	}
	return swept, nil
}

// PostgresPipelineDraftStore persists draft sessions in `<tenant>.pipeline_draft_sessions`.
type PostgresPipelineDraftStore struct {
	pool *pgxpool.Pool
}

// NewPostgresPipelineDraftStore constructs a Postgres-backed pipeline draft store.
func NewPostgresPipelineDraftStore(pool *pgxpool.Pool) *PostgresPipelineDraftStore {
	if pool == nil {
		return nil
	}
	return &PostgresPipelineDraftStore{pool: pool}
}

func (s *PostgresPipelineDraftStore) Create(ctx context.Context, session PipelineDraftSession) (PipelineDraftSession, error) {
	schema, ok := projectSchema(session.ProjectID.String())
	if !ok {
		return PipelineDraftSession{}, errors.New("invalid project id")
	}
	id, ok := validDraftID(session.ID)
	if !ok {
		return PipelineDraftSession{}, errors.New("invalid draft id")
	}
	if len(session.DocJSON) > MaxPipelineDraftDocBytes {
		return PipelineDraftSession{}, ErrDraftTooLarge
	}
	if session.Revision <= 0 {
		session.Revision = 1
	}
	query := fmt.Sprintf(`
INSERT INTO %s.pipeline_draft_sessions (
    id, project_id, user_id, revision, doc_json, trigger_type,
    application_id, version_id, created_at, updated_at, expires_at
)
VALUES ($1::uuid, $2, $3, $4, $5::jsonb, $6, $7, $8, $9, $10, $11)
RETURNING id::text, project_id, user_id, revision, doc_json, trigger_type,
          application_id, version_id, created_at, updated_at, expires_at`, schema)

	row := s.pool.QueryRow(ctx, query,
		id,
		session.ProjectID,
		session.UserID,
		session.Revision,
		[]byte(session.DocJSON),
		session.TriggerType,
		session.ApplicationID,
		session.VersionID,
		session.CreatedAt.UTC(),
		session.UpdatedAt.UTC(),
		session.ExpiresAt.UTC(),
	)
	return scanPipelineDraftSession(row)
}

func (s *PostgresPipelineDraftStore) Get(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID, draftID string, now time.Time) (*PipelineDraftSession, error) {
	schema, ok := projectSchema(projectID.String())
	if !ok {
		return nil, errors.New("invalid project id")
	}
	id, ok := validDraftID(draftID)
	if !ok {
		return nil, ErrDraftNotFound
	}
	query := fmt.Sprintf(`
SELECT id::text, project_id, user_id, revision, doc_json, trigger_type,
       application_id, version_id, created_at, updated_at, expires_at
FROM %s.pipeline_draft_sessions
WHERE id = $1::uuid
  AND project_id = $2
  AND user_id = $3
  AND expires_at > $4`, schema)

	sess, err := scanPipelineDraftSession(s.pool.QueryRow(ctx, query, id, projectID, userID, now.UTC()))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrDraftNotFound
	}
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

func (s *PostgresPipelineDraftStore) CompareAndSwap(
	ctx context.Context,
	projectID objectids.ProjectID, userID objectids.UserID,
	draftID string,
	expectedRevision int,
	nextDoc json.RawMessage,
	now time.Time,
) (*PipelineDraftSession, error) {
	return s.CompareAndSwapWithTarget(ctx, projectID, userID, draftID, expectedRevision, nextDoc, nil, nil, now)
}

func (s *PostgresPipelineDraftStore) CompareAndSwapWithTarget(
	ctx context.Context,
	projectID objectids.ProjectID, userID objectids.UserID,
	draftID string,
	expectedRevision int,
	nextDoc json.RawMessage,
	applicationID *objectids.ApplicationID, versionID *objectids.ApplicationVersionID,
	now time.Time,
) (*PipelineDraftSession, error) {
	schema, ok := projectSchema(projectID.String())
	if !ok {
		return nil, errors.New("invalid project id")
	}
	id, ok := validDraftID(draftID)
	if !ok {
		return nil, ErrDraftNotFound
	}
	if len(nextDoc) > MaxPipelineDraftDocBytes {
		return nil, ErrDraftTooLarge
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if applicationID != nil && !applicationID.Valid() {
		applicationID = nil
	}
	if versionID != nil && !versionID.Valid() {
		versionID = nil
	}
	nowUTC := now.UTC()
	nextExpiry := nowUTC.Add(PipelineDraftTTL)
	updateQuery := fmt.Sprintf(`
UPDATE %s.pipeline_draft_sessions
SET doc_json = $1::jsonb,
    revision = revision + 1,
    application_id = COALESCE($2::uuid, application_id),
    version_id = COALESCE($3::uuid, version_id),
    updated_at = $4,
    expires_at = $5
WHERE id = $6::uuid
  AND project_id = $7
  AND user_id = $8
  AND revision = $9
  AND revision < $10
  AND expires_at > $4
RETURNING id::text, project_id, user_id, revision, doc_json, trigger_type,
          application_id, version_id, created_at, updated_at, expires_at`, schema)

	updated, err := scanPipelineDraftSession(tx.QueryRow(ctx, updateQuery,
		[]byte(nextDoc),
		applicationID,
		versionID,
		nowUTC,
		nextExpiry,
		id,
		projectID,
		userID,
		expectedRevision,
		MaxPipelineDraftRevision,
	))
	if err == nil {
		if commitErr := tx.Commit(ctx); commitErr != nil {
			return nil, commitErr
		}
		return &updated, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	var currentRev int
	var expiresAt time.Time
	checkQuery := fmt.Sprintf(`
SELECT revision, expires_at
FROM %s.pipeline_draft_sessions
WHERE id = $1::uuid AND project_id = $2 AND user_id = $3`, schema)
	if checkErr := tx.QueryRow(ctx, checkQuery, id, projectID, userID).Scan(&currentRev, &expiresAt); checkErr != nil {
		if errors.Is(checkErr, pgx.ErrNoRows) {
			return nil, ErrDraftNotFound
		}
		return nil, checkErr
	}
	if !expiresAt.After(nowUTC) {
		return nil, ErrDraftNotFound
	}
	if currentRev >= MaxPipelineDraftRevision {
		return nil, ErrDraftRevisionLimit
	}
	return nil, ErrDraftRevisionConflict
}

func (s *PostgresPipelineDraftStore) SweepExpired(ctx context.Context, projectID objectids.ProjectID, now time.Time, limit int) (int64, error) {
	schema, ok := projectSchema(projectID.String())
	if !ok {
		return 0, errors.New("invalid project id")
	}
	if limit <= 0 || limit > pipelineDraftSweepBatchSize {
		limit = pipelineDraftSweepBatchSize
	}
	query := fmt.Sprintf(`
WITH doomed AS (
    SELECT id
    FROM %s.pipeline_draft_sessions
    WHERE project_id = $1
      AND expires_at <= $2
    ORDER BY expires_at ASC
    LIMIT $3
)
DELETE FROM %s.pipeline_draft_sessions AS d
USING doomed
WHERE d.id = doomed.id`, schema, schema)

	tag, err := s.pool.Exec(ctx, query, projectID, now.UTC(), limit)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func scanPipelineDraftSession(row pgx.Row) (PipelineDraftSession, error) {
	var sess PipelineDraftSession
	var docBytes []byte
	err := row.Scan(
		&sess.ID,
		&sess.ProjectID,
		&sess.UserID,
		&sess.Revision,
		&docBytes,
		&sess.TriggerType,
		&sess.ApplicationID,
		&sess.VersionID,
		&sess.CreatedAt,
		&sess.UpdatedAt,
		&sess.ExpiresAt,
	)
	if err != nil {
		return PipelineDraftSession{}, err
	}
	sess.DocJSON = append(json.RawMessage(nil), docBytes...)
	return sess, nil
}
