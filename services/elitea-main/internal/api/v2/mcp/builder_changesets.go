package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const (
	// BuilderChangesetTTL is the lifetime of a proposed builder changeset.
	BuilderChangesetTTL = 30 * time.Minute

	// builderSweepBatchSize bounds how many expired changeset rows are swept per call.
	builderSweepBatchSize = 256

	// builderApplyLeaseTTL bounds how long an uncompleted apply lease blocks retry/takeover.
	builderApplyLeaseTTL = 60 * time.Second
)

var (
	// ErrChangesetNotFound reports a missing, expired, or foreign changeset.
	ErrChangesetNotFound = errors.New("builder changeset not found")
	// ErrChangesetNeedsConfirmation reports an unconfirmed destructive changeset.
	ErrChangesetNeedsConfirmation = errors.New("builder changeset requires user confirmation")
	// ErrChangesetAlreadyApplied reports a changeset already applied by an earlier caller.
	ErrChangesetAlreadyApplied = errors.New("builder changeset already applied")
	// ErrChangesetApplying reports a changeset currently leased by a concurrent apply.
	ErrChangesetApplying = errors.New("builder changeset is currently applying")
)

// BuilderChangeset mirrors `<tenant>.builder_changesets` (migration 0257).
type BuilderChangeset struct {
	ID              string                          `json:"id"`
	ProjectID       objectids.ProjectID             `json:"project_id"`
	UserID          int64                           `json:"user_id"`
	Fingerprint     string                          `json:"fingerprint"`
	EntityType      string                          `json:"entity_type"`
	Op              string                          `json:"op"`
	EntityID        *int64                          `json:"entity_id,omitempty"`
	VersionID       *objectids.ApplicationVersionID `json:"version_id,omitempty"`
	BeforeJSON      json.RawMessage                 `json:"before_json,omitempty"`
	AfterJSON       json.RawMessage                 `json:"after_json,omitempty"`
	RawSHA          string                          `json:"raw_sha,omitempty"`
	Destructive     bool                            `json:"destructive"`
	ConfirmedBy     *int64                          `json:"confirmed_by,omitempty"`
	ApplyingAt      *time.Time                      `json:"applying_at,omitempty"`
	ApplyingLeaseID string                          `json:"applying_lease_id,omitempty"`
	Applied         bool                            `json:"applied"`
	AppliedAt       *time.Time                      `json:"applied_at,omitempty"`
	CreatedAt       time.Time                       `json:"created_at"`
	ExpiresAt       time.Time                       `json:"expires_at"`
}

// BuilderChangesetStore persists and atomically leases/completes proposed builder changesets.
type BuilderChangesetStore interface {
	FindPendingByFingerprint(ctx context.Context, projectID objectids.ProjectID, userID int64, fingerprint string, now time.Time) (*BuilderChangeset, error)
	Put(ctx context.Context, cs BuilderChangeset) (BuilderChangeset, error)
	Get(ctx context.Context, projectID objectids.ProjectID, id string) (*BuilderChangeset, error)
	Confirm(ctx context.Context, projectID objectids.ProjectID, userID int64, id string, now time.Time) (bool, error)
	ClaimApply(ctx context.Context, projectID objectids.ProjectID, userID int64, id string, now time.Time) (*BuilderChangeset, error)
	CompleteApply(ctx context.Context, projectID objectids.ProjectID, userID int64, id, leaseID string, now time.Time) error
	ReleaseClaim(ctx context.Context, projectID objectids.ProjectID, userID int64, id, leaseID string) error
	SweepExpired(ctx context.Context, projectID objectids.ProjectID, now time.Time, limit int) (int64, error)
}

func newChangesetID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

// canonicalRevisionSHA256 computes a stable SHA-256 hex digest over normalized JSON.
func canonicalRevisionSHA256(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	var canonical any
	if err := json.Unmarshal(encoded, &canonical); err != nil {
		return "", err
	}
	normalized, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(normalized)
	return hex.EncodeToString(sum[:]), nil
}

// computeBuilderFingerprint computes the deterministic SHA-256 fingerprint for deduplication.
func computeBuilderFingerprint(entityType, op string, entityID *int64, versionID *objectids.ApplicationVersionID, beforeJSON, afterJSON json.RawMessage) (string, error) {
	var beforeVal, afterVal any
	if len(beforeJSON) > 0 {
		_ = json.Unmarshal(beforeJSON, &beforeVal)
	}
	if len(afterJSON) > 0 {
		_ = json.Unmarshal(afterJSON, &afterVal)
	}
	return canonicalRevisionSHA256(map[string]any{
		"entity_type": entityType,
		"op":          op,
		"entity_id":   entityID,
		"version_id":  versionID,
		"before":      beforeVal,
		"after":       afterVal,
	})
}

// computeFieldDiff computes sorted field-level changes between flat before and after state maps.
func computeFieldDiff(before, after map[string]any) []map[string]any {
	keysMap := make(map[string]struct{}, len(before))
	for k := range before {
		keysMap[k] = struct{}{}
	}
	for k := range after {
		keysMap[k] = struct{}{}
	}
	keys := make([]string, 0, len(keysMap))
	for k := range keysMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	diff := make([]map[string]any, 0)
	for _, k := range keys {
		bVal, bHas := before[k]
		aVal, aHas := after[k]
		bJSON, _ := json.Marshal(bVal)
		aJSON, _ := json.Marshal(aVal)
		if bHas == aHas && string(bJSON) == string(aJSON) {
			continue
		}
		diff = append(diff, map[string]any{
			"field":  k,
			"before": RedactSecretFields(bVal),
			"after":  RedactSecretFields(aVal),
		})
	}
	return diff
}

// MemoryBuilderChangesetStore is an in-memory concurrency-safe store matching Postgres semantics.
type MemoryBuilderChangesetStore struct {
	mu   sync.Mutex
	rows map[string]BuilderChangeset
}

// NewMemoryBuilderChangesetStore creates an empty in-memory changeset store.
func NewMemoryBuilderChangesetStore() *MemoryBuilderChangesetStore {
	return &MemoryBuilderChangesetStore{rows: make(map[string]BuilderChangeset)}
}

func (m *MemoryBuilderChangesetStore) FindPendingByFingerprint(_ context.Context, projectID objectids.ProjectID, userID int64, fingerprint string, now time.Time) (*BuilderChangeset, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, row := range m.rows {
		if row.ProjectID == projectID && row.UserID == userID && row.Fingerprint == fingerprint && !row.Applied && row.ExpiresAt.After(now) {
			cp := copyChangeset(row)
			return &cp, nil
		}
	}
	return nil, nil
}

func (m *MemoryBuilderChangesetStore) Put(_ context.Context, cs BuilderChangeset) (BuilderChangeset, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.rows[cs.ID]; ok {
		return copyChangeset(existing), nil
	}
	for _, row := range m.rows {
		if row.ProjectID == cs.ProjectID && row.UserID == cs.UserID && row.Fingerprint == cs.Fingerprint && !row.Applied && row.ExpiresAt.After(cs.CreatedAt) {
			return copyChangeset(row), nil
		}
	}
	m.rows[cs.ID] = copyChangeset(cs)
	return copyChangeset(cs), nil
}

func (m *MemoryBuilderChangesetStore) Get(_ context.Context, projectID objectids.ProjectID, id string) (*BuilderChangeset, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.rows[id]
	if !ok || row.ProjectID != projectID {
		return nil, nil
	}
	cp := copyChangeset(row)
	return &cp, nil
}

func (m *MemoryBuilderChangesetStore) Confirm(_ context.Context, projectID objectids.ProjectID, userID int64, id string, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.rows[id]
	if !ok || row.ProjectID != projectID || row.UserID != userID || row.Applied || !row.ExpiresAt.After(now) {
		return false, nil
	}
	uid := userID
	row.ConfirmedBy = &uid
	m.rows[id] = row
	return true, nil
}

func (m *MemoryBuilderChangesetStore) ClaimApply(_ context.Context, projectID objectids.ProjectID, userID int64, id string, now time.Time) (*BuilderChangeset, error) {
	leaseID, err := newChangesetID()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.rows[id]
	if !ok || row.ProjectID != projectID || row.UserID != userID || !row.ExpiresAt.After(now) {
		return nil, ErrChangesetNotFound
	}
	if row.Applied {
		return nil, ErrChangesetAlreadyApplied
	}
	if row.Destructive && (row.ConfirmedBy == nil || *row.ConfirmedBy != userID) {
		return nil, ErrChangesetNeedsConfirmation
	}
	staleBefore := now.Add(-builderApplyLeaseTTL)
	if row.ApplyingAt != nil && row.ApplyingAt.After(staleBefore) {
		return nil, ErrChangesetApplying
	}
	t := now.UTC()
	row.ApplyingAt = &t
	row.ApplyingLeaseID = leaseID
	m.rows[id] = row
	cp := copyChangeset(row)
	return &cp, nil
}

func (m *MemoryBuilderChangesetStore) CompleteApply(_ context.Context, projectID objectids.ProjectID, userID int64, id, leaseID string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.rows[id]
	if !ok || row.ProjectID != projectID || row.UserID != userID {
		return ErrChangesetNotFound
	}
	if row.Applied {
		return nil
	}
	if row.ApplyingLeaseID != leaseID {
		return ErrChangesetApplying
	}
	t := now.UTC()
	row.Applied = true
	row.AppliedAt = &t
	row.ApplyingAt = nil
	row.ApplyingLeaseID = ""
	m.rows[id] = row
	return nil
}

func (m *MemoryBuilderChangesetStore) ReleaseClaim(_ context.Context, projectID objectids.ProjectID, userID int64, id, leaseID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.rows[id]
	if !ok || row.ProjectID != projectID || row.UserID != userID || row.Applied {
		return nil
	}
	if row.ApplyingLeaseID == leaseID {
		row.ApplyingAt = nil
		row.ApplyingLeaseID = ""
		m.rows[id] = row
	}
	return nil
}

func (m *MemoryBuilderChangesetStore) SweepExpired(_ context.Context, projectID objectids.ProjectID, now time.Time, limit int) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 {
		limit = builderSweepBatchSize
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

func copyChangeset(src BuilderChangeset) BuilderChangeset {
	cp := src
	if src.EntityID != nil {
		v := *src.EntityID
		cp.EntityID = &v
	}
	if src.VersionID != nil {
		v := *src.VersionID
		cp.VersionID = &v
	}
	if src.ConfirmedBy != nil {
		v := *src.ConfirmedBy
		cp.ConfirmedBy = &v
	}
	if src.ApplyingAt != nil {
		v := *src.ApplyingAt
		cp.ApplyingAt = &v
	}
	if src.AppliedAt != nil {
		v := *src.AppliedAt
		cp.AppliedAt = &v
	}
	cp.BeforeJSON = append(json.RawMessage(nil), src.BeforeJSON...)
	cp.AfterJSON = append(json.RawMessage(nil), src.AfterJSON...)
	return cp
}

// PostgresBuilderChangesetStore persists changesets in `<tenant>.builder_changesets`.
type PostgresBuilderChangesetStore struct {
	pool *pgxpool.Pool
}

// NewPostgresBuilderChangesetStore constructs a Postgres-backed changeset store.
func NewPostgresBuilderChangesetStore(pool *pgxpool.Pool) *PostgresBuilderChangesetStore {
	if pool == nil {
		return nil
	}
	return &PostgresBuilderChangesetStore{pool: pool}
}

func (s *PostgresBuilderChangesetStore) FindPendingByFingerprint(ctx context.Context, projectID objectids.ProjectID, userID int64, fingerprint string, now time.Time) (*BuilderChangeset, error) {
	schema, ok := projectSchema(strconv.FormatInt(projectID.Int64(), 10))
	if !ok {
		return nil, errors.New("invalid project id")
	}
	query := fmt.Sprintf(`
SELECT id, project_id, user_id, fingerprint, entity_type, op,
       entity_id, version_id, before_json, after_json, COALESCE(raw_sha, ''),
       destructive, confirmed_by, applying_at, COALESCE(applying_lease_id, ''),
       applied, applied_at, created_at, expires_at
FROM %s.builder_changesets
WHERE project_id = $1
  AND user_id = $2
  AND fingerprint = $3
  AND NOT applied
  AND expires_at > $4
ORDER BY created_at DESC
LIMIT 1`, schema)

	cs, err := scanChangesetRow(s.pool.QueryRow(ctx, query, projectID, userID, fingerprint, now.UTC()))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &cs, nil
}

func (s *PostgresBuilderChangesetStore) Put(ctx context.Context, cs BuilderChangeset) (BuilderChangeset, error) {
	schema, ok := projectSchema(strconv.FormatInt(cs.ProjectID.Int64(), 10))
	if !ok {
		return BuilderChangeset{}, errors.New("invalid project id")
	}
	var rawSHA any
	if cs.RawSHA != "" {
		rawSHA = cs.RawSHA
	}
	var beforeArg any
	if len(cs.BeforeJSON) > 0 {
		beforeArg = []byte(cs.BeforeJSON)
	}
	var afterArg any
	if len(cs.AfterJSON) > 0 {
		afterArg = []byte(cs.AfterJSON)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BuilderChangeset{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Deduplicate concurrent identical proposals atomically inside the insert transaction.
	selectExisting := fmt.Sprintf(`
SELECT id, project_id, user_id, fingerprint, entity_type, op,
       entity_id, version_id, before_json, after_json, COALESCE(raw_sha, ''),
       destructive, confirmed_by, applying_at, COALESCE(applying_lease_id, ''),
       applied, applied_at, created_at, expires_at
FROM %s.builder_changesets
WHERE project_id = $1 AND user_id = $2 AND fingerprint = $3 AND NOT applied AND expires_at > $4
ORDER BY created_at DESC
LIMIT 1`, schema)
	existing, err := scanChangesetRow(tx.QueryRow(ctx, selectExisting, cs.ProjectID, cs.UserID, cs.Fingerprint, cs.CreatedAt.UTC()))
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return BuilderChangeset{}, err
	}

	insertStmt := fmt.Sprintf(`
INSERT INTO %s.builder_changesets (
    id, project_id, user_id, fingerprint, entity_type, op,
    entity_id, version_id, before_json, after_json, raw_sha,
    destructive, confirmed_by, applied, created_at, expires_at
) VALUES (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9::jsonb, $10::jsonb, $11,
    $12, $13, FALSE, $14, $15
)
RETURNING id, project_id, user_id, fingerprint, entity_type, op,
          entity_id, version_id, before_json, after_json, COALESCE(raw_sha, ''),
          destructive, confirmed_by, applying_at, COALESCE(applying_lease_id, ''),
          applied, applied_at, created_at, expires_at`, schema)
	inserted, err := scanChangesetRow(tx.QueryRow(ctx, insertStmt,
		cs.ID, cs.ProjectID, cs.UserID, cs.Fingerprint, cs.EntityType, cs.Op,
		cs.EntityID, cs.VersionID, beforeArg, afterArg, rawSHA,
		cs.Destructive, cs.ConfirmedBy, cs.CreatedAt.UTC(), cs.ExpiresAt.UTC(),
	))
	if err != nil {
		return BuilderChangeset{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return BuilderChangeset{}, err
	}
	return inserted, nil
}

func (s *PostgresBuilderChangesetStore) Get(ctx context.Context, projectID objectids.ProjectID, id string) (*BuilderChangeset, error) {
	schema, ok := projectSchema(strconv.FormatInt(projectID.Int64(), 10))
	if !ok {
		return nil, errors.New("invalid project id")
	}
	stmt := fmt.Sprintf(`
SELECT id, project_id, user_id, fingerprint, entity_type, op,
       entity_id, version_id, before_json, after_json, COALESCE(raw_sha, ''),
       destructive, confirmed_by, applying_at, COALESCE(applying_lease_id, ''),
       applied, applied_at, created_at, expires_at
FROM %s.builder_changesets
WHERE id = $1 AND project_id = $2`, schema)
	cs, err := scanChangesetRow(s.pool.QueryRow(ctx, stmt, id, projectID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &cs, nil
}

func (s *PostgresBuilderChangesetStore) Confirm(ctx context.Context, projectID objectids.ProjectID, userID int64, id string, now time.Time) (bool, error) {
	schema, ok := projectSchema(strconv.FormatInt(projectID.Int64(), 10))
	if !ok {
		return false, errors.New("invalid project id")
	}
	stmt := fmt.Sprintf(`
UPDATE %s.builder_changesets
SET confirmed_by = $3
WHERE id = $1 AND project_id = $2 AND user_id = $3 AND NOT applied AND expires_at > $4`, schema)
	tag, err := s.pool.Exec(ctx, stmt, id, projectID, userID, now.UTC())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ClaimApply atomically acquires an applying lease on a pending, unexpired, confirmed changeset
// so concurrent duplicate builder_apply calls cannot race, while pre-mutation failures can release
// the lease and stale crashed leases (> builderApplyLeaseTTL) can be reclaimed.
func (s *PostgresBuilderChangesetStore) ClaimApply(ctx context.Context, projectID objectids.ProjectID, userID int64, id string, now time.Time) (*BuilderChangeset, error) {
	schema, ok := projectSchema(strconv.FormatInt(projectID.Int64(), 10))
	if !ok {
		return nil, errors.New("invalid project id")
	}
	leaseID, err := newChangesetID()
	if err != nil {
		return nil, err
	}
	nowUTC := now.UTC()
	staleBefore := nowUTC.Add(-builderApplyLeaseTTL)
	stmt := fmt.Sprintf(`
UPDATE %s.builder_changesets
SET applying_at = $5,
    applying_lease_id = $6
WHERE id = $1
  AND project_id = $2
  AND user_id = $3
  AND NOT applied
  AND expires_at > $4
  AND (NOT destructive OR confirmed_by = $3)
  AND (applying_at IS NULL OR applying_at <= $7)
RETURNING id, project_id, user_id, fingerprint, entity_type, op,
          entity_id, version_id, before_json, after_json, COALESCE(raw_sha, ''),
          destructive, confirmed_by, applying_at, COALESCE(applying_lease_id, ''),
          applied, applied_at, created_at, expires_at`, schema)
	claimed, err := scanChangesetRow(s.pool.QueryRow(ctx, stmt, id, projectID, userID, nowUTC, nowUTC, leaseID, staleBefore))
	if err == nil {
		return &claimed, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	current, getErr := s.Get(ctx, projectID, id)
	if getErr != nil {
		return nil, getErr
	}
	if current == nil || current.UserID != userID || !current.ExpiresAt.After(now) {
		return nil, ErrChangesetNotFound
	}
	if current.Applied {
		return nil, ErrChangesetAlreadyApplied
	}
	if current.Destructive && (current.ConfirmedBy == nil || *current.ConfirmedBy != userID) {
		return nil, ErrChangesetNeedsConfirmation
	}
	return nil, ErrChangesetApplying
}

// CompleteApply marks the changeset applied and records applied_at under the matching lease.
func (s *PostgresBuilderChangesetStore) CompleteApply(ctx context.Context, projectID objectids.ProjectID, userID int64, id, leaseID string, now time.Time) error {
	schema, ok := projectSchema(strconv.FormatInt(projectID.Int64(), 10))
	if !ok {
		return errors.New("invalid project id")
	}
	stmt := fmt.Sprintf(`
UPDATE %s.builder_changesets
SET applied = TRUE,
    applied_at = $5,
    applying_at = NULL,
    applying_lease_id = NULL
WHERE id = $1
  AND project_id = $2
  AND user_id = $3
  AND applying_lease_id = $4
  AND NOT applied`, schema)
	tag, err := s.pool.Exec(ctx, stmt, id, projectID, userID, leaseID, now.UTC())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		current, getErr := s.Get(ctx, projectID, id)
		if getErr == nil && current != nil && current.Applied {
			return nil
		}
		return ErrChangesetApplying
	}
	return nil
}

// ReleaseClaim clears a pre-mutation applying lease so retryable failures remain pending.
func (s *PostgresBuilderChangesetStore) ReleaseClaim(ctx context.Context, projectID objectids.ProjectID, userID int64, id, leaseID string) error {
	schema, ok := projectSchema(strconv.FormatInt(projectID.Int64(), 10))
	if !ok {
		return errors.New("invalid project id")
	}
	stmt := fmt.Sprintf(`
UPDATE %s.builder_changesets
SET applying_at = NULL,
    applying_lease_id = NULL
WHERE id = $1
  AND project_id = $2
  AND user_id = $3
  AND applying_lease_id = $4
  AND NOT applied`, schema)
	_, err := s.pool.Exec(ctx, stmt, id, projectID, userID, leaseID)
	return err
}

// SweepExpired deletes at most `limit` expired changesets to keep table growth bounded.
func (s *PostgresBuilderChangesetStore) SweepExpired(ctx context.Context, projectID objectids.ProjectID, now time.Time, limit int) (int64, error) {
	schema, ok := projectSchema(strconv.FormatInt(projectID.Int64(), 10))
	if !ok {
		return 0, errors.New("invalid project id")
	}
	if limit <= 0 || limit > builderSweepBatchSize {
		limit = builderSweepBatchSize
	}
	stmt := fmt.Sprintf(`
DELETE FROM %s.builder_changesets
WHERE id IN (
    SELECT id FROM %s.builder_changesets
    WHERE project_id = $1 AND expires_at <= $2
    ORDER BY expires_at ASC
    LIMIT $3
)`, schema, schema)
	tag, err := s.pool.Exec(ctx, stmt, projectID, now.UTC(), limit)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func scanChangesetRow(row pgx.Row) (BuilderChangeset, error) {
	var (
		cs        BuilderChangeset
		beforeRaw []byte
		afterRaw  []byte
	)
	err := row.Scan(
		&cs.ID, &cs.ProjectID, &cs.UserID, &cs.Fingerprint, &cs.EntityType, &cs.Op,
		&cs.EntityID, &cs.VersionID, &beforeRaw, &afterRaw, &cs.RawSHA,
		&cs.Destructive, &cs.ConfirmedBy, &cs.ApplyingAt, &cs.ApplyingLeaseID,
		&cs.Applied, &cs.AppliedAt, &cs.CreatedAt, &cs.ExpiresAt,
	)
	if err != nil {
		return BuilderChangeset{}, err
	}
	if len(beforeRaw) > 0 {
		cs.BeforeJSON = json.RawMessage(beforeRaw)
	}
	if len(afterRaw) > 0 {
		cs.AfterJSON = json.RawMessage(afterRaw)
	}
	return cs, nil
}
