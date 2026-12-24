package indexregistry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	indexingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexing"
	indexmetaapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexmeta"
)

// Store is the persistence the Service needs. The Postgres implementation is
// infra/db/repos.IndexRegistryRepository.
type Store interface {
	// List returns the live rows of one toolkit, newest created first
	// (created_at DESC, index_id DESC).
	List(ctx context.Context, projectID objectids.ProjectID, toolkitID objectids.ToolkitID) ([]Row, error)
	// FindByName returns the live row of one index name.
	FindByName(ctx context.Context, projectID objectids.ProjectID, toolkitID objectids.ToolkitID, name string) (Row, bool, error)
	// SaveConfiguration replaces index_configuration and touches nothing else.
	// ErrNotFound when the index has no live row.
	SaveConfiguration(ctx context.Context, projectID objectids.ProjectID, toolkitID objectids.ToolkitID, name string, configuration []byte) error
	// MarkDeleted tombstones the live row with this index id and returns it.
	// ErrNotFound when there is none; ErrActiveRun when its run is active (its
	// execution job is not terminal).
	MarkDeleted(ctx context.Context, projectID objectids.ProjectID, toolkitID objectids.ToolkitID, indexID string) (Row, error)
	// PurgeDeleted removes a tombstone and its documents. It is only called
	// once the vector store has deleted the index's points.
	PurgeDeleted(ctx context.Context, indexID string) error
}

// RouteVectorDeleteBudget bounds the index delete route's own, best-effort
// attempt to delete the index's vectors inside the user's request. Any failure
// or timeout leaves the tombstone to the sweeper, so the request answers in
// at most this plus its database work; the vector client's call timeout (tens
// of seconds, for the sweeper) never reaches a user.
const RouteVectorDeleteBudget = 3 * time.Second

// Service serves the index metadata routes (list, exact read, delete,
// configuration save) in the indexmeta request and response types, from the
// registry. It replaced the per-project pgvector services, which #1359
// removed. The saved toolkit is still resolved first, so a caller can only
// reach the indexes of a toolkit it can see; the toolkit's retired
// pgvector_configuration is not needed.
type Service struct {
	toolkits  indexingapp.CurrentToolkitReader
	store     Store
	schedules indexmetaapp.ScheduleCleaner
	vectors   indexingapp.IndexVectorDeleter
	report    func(error)
}

func NewService(
	toolkits indexingapp.CurrentToolkitReader,
	store Store,
	schedules indexmetaapp.ScheduleCleaner,
	vectors indexingapp.IndexVectorDeleter,
	report func(error),
) (*Service, error) {
	if toolkits == nil || store == nil || schedules == nil || vectors == nil || report == nil {
		return nil, errors.New("index registry service dependencies are required")
	}
	return &Service{
		toolkits: toolkits, store: store, schedules: schedules, vectors: vectors, report: report,
	}, nil
}

func validRequest(request indexmetaapp.Request) (projectID objectids.ProjectID, actorID int32, toolkitID objectids.ToolkitID, ok bool) {
	if request.ProjectID <= 0 || request.ProjectID > math.MaxInt32 ||
		request.ActorUserID <= 0 || request.ActorUserID > math.MaxInt32 ||
		request.ToolkitID <= 0 || request.ToolkitID > math.MaxInt32 {
		return 0, 0, 0, false
	}
	return request.ProjectID, int32(request.ActorUserID), request.ToolkitID, true
}

// requireToolkit is the visibility check the retired pgvector path's
// ResolveCurrentTarget made before it looked for a pgvector reference. The
// registry needs no reference, but a toolkit the actor cannot see must still
// answer exactly as it did.
func (s *Service) requireToolkit(ctx context.Context, projectID objectids.ProjectID, actorID int32, toolkitID objectids.ToolkitID) error {
	toolkit, found, err := s.toolkits.GetCurrentToolkit(ctx, projectID, actorID, toolkitID)
	if err != nil {
		return dependencyError(ctx, indexmetaapp.ErrCurrentIndexMetaUnavailable, err)
	}
	if !found {
		return indexmetaapp.ErrCurrentIndexMetaToolkitMissing
	}
	return checkSnapshot(toolkit, toolkitID)
}

func checkSnapshot(toolkit indexingapp.CurrentToolkitSnapshot, toolkitID objectids.ToolkitID) error {
	if toolkit.ID != toolkitID || toolkit.ID <= 0 || toolkit.Type == "" ||
		strings.ContainsAny(toolkit.Type, "\x00\r\n") {
		return indexmetaapp.ErrCurrentIndexMetaTargetMissing
	}
	return nil
}

// List is the index list route: a non-nil slice, so an empty toolkit serializes
// as [] and never null.
func (s *Service) List(ctx context.Context, request indexmetaapp.Request) ([]indexmetaapp.Item, error) {
	projectID, actorID, toolkitID, ok := validRequest(request)
	if s == nil || ctx == nil || !ok {
		return nil, indexmetaapp.ErrInvalidCurrentIndexMetaRequest
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.requireToolkit(ctx, projectID, actorID, toolkitID); err != nil {
		return nil, err
	}
	rows, err := s.store.List(ctx, projectID, toolkitID)
	if err != nil {
		return nil, dependencyError(ctx, indexmetaapp.ErrCurrentIndexMetaUnavailable, err)
	}
	if len(rows) > indexmetaapp.MaxCurrentIndexMetaRows {
		return nil, indexmetaapp.ErrCurrentIndexMetaLimitExceeded
	}
	items := make([]indexmetaapp.Item, 0, len(rows))
	for _, row := range rows {
		items = append(items, item(row))
	}
	return items, nil
}

// item projects one row as its run's outcome records it (Row.Effective). A run
// is shown as `in_progress` exactly while it is active (its job is live, or
// SUCCEEDED with the result still being applied). A dead run is shown with
// the outcome its job reached (cancelled, failed, or failed "abandoned") and is
// flagged Stale, which tells the user the row has not recorded that yet.
// Nothing here depends on how long ago the row was last written.
func item(row Row) indexmetaapp.Item {
	return indexmetaapp.Item{ID: row.IndexID, Metadata: Metadata(row.Effective()), Stale: row.Dead()}
}

// Find is the exact (single-index) read the schedule inspector uses.
func (s *Service) Find(ctx context.Context, request indexmetaapp.Request, collection string) (indexmetaapp.Item, bool, error) {
	projectID, actorID, toolkitID, ok := validRequest(request)
	if s == nil || ctx == nil || !ok || !validText(collection, indexmetaapp.MaxCurrentIndexMetaIDBytes) {
		return indexmetaapp.Item{}, false, indexmetaapp.ErrInvalidCurrentIndexMetaRequest
	}
	if err := s.requireToolkit(ctx, projectID, actorID, toolkitID); err != nil {
		return indexmetaapp.Item{}, false, err
	}
	return s.find(ctx, projectID, toolkitID, collection)
}

// FindSnapshot reads from a toolkit snapshot the caller already holds, so the
// scheduler's metadata preflight and its frozen execution inputs stay on one
// coherent view of the saved settings.
func (s *Service) FindSnapshot(
	ctx context.Context,
	request indexmetaapp.Request,
	collection string,
	toolkit indexingapp.CurrentToolkitSnapshot,
) (indexmetaapp.Item, bool, error) {
	projectID, _, toolkitID, ok := validRequest(request)
	if s == nil || ctx == nil || !ok || !validText(collection, indexmetaapp.MaxCurrentIndexMetaIDBytes) {
		return indexmetaapp.Item{}, false, indexmetaapp.ErrInvalidCurrentIndexMetaRequest
	}
	if err := checkSnapshot(toolkit, toolkitID); err != nil {
		return indexmetaapp.Item{}, false, err
	}
	return s.find(ctx, projectID, toolkitID, collection)
}

func (s *Service) find(ctx context.Context, projectID objectids.ProjectID, toolkitID objectids.ToolkitID, collection string) (indexmetaapp.Item, bool, error) {
	row, found, err := s.store.FindByName(ctx, projectID, toolkitID, collection)
	if err != nil {
		return indexmetaapp.Item{}, false, dependencyError(ctx, indexmetaapp.ErrCurrentIndexMetaUnavailable, err)
	}
	if !found {
		return indexmetaapp.Item{}, false, nil
	}
	// The effective state, so the scheduler (which skips an `in_progress`
	// index) admits the next run of an index whose run is dead; StartRun then
	// records the dead run's outcome.
	return indexmetaapp.Item{ID: row.IndexID, Metadata: MetadataExact(row.Effective())}, true, nil
}

// Delete removes an index: the registry row is tombstoned (and its name freed),
// the index's vectors are deleted through the vector store hook, and the
// schedule entry in the toolkit row is removed, in that order and as separate
// commits, like the Python path's two.
//
// An index whose run is still active is refused with
// indexing.ErrCurrentIndexMetaConflict: its worker is still writing vectors
// that nothing would then own, or its successful result is still being applied
// (the job SUCCEEDED less than SettlingGrace ago). A run whose job ended
// otherwise, or is missing, is dead, and its index is deletable, which is how
// a dead run is cleared.
//
// The tombstone is purged only when the hook reports the vectors deleted. When
// that first attempt does not delete them (the hook defers because the
// deployment has no elitea-vector client, the store is unreachable, or the
// call does not finish inside RouteVectorDeleteBudget), the row stays as a
// tombstone and the user-visible delete still succeeds; the tombstone sweeper
// (TombstoneSweeper) repeats the idempotent deletion with a backoff until it
// succeeds. THE REQUEST NEVER WAITS FOR THE STORE: the attempt here is
// best-effort and bounded to RouteVectorDeleteBudget, so an unreachable or
// slow store costs the user at most that, not the client's call timeout.
func (s *Service) Delete(ctx context.Context, request indexmetaapp.DeleteRequest) error {
	if s == nil || ctx == nil || !validText(request.IndexMetaID, indexmetaapp.MaxCurrentIndexMetaIDBytes) ||
		request.ProjectID <= 0 || request.ProjectID > math.MaxInt32 ||
		request.ActorUserID <= 0 || request.ActorUserID > math.MaxInt32 ||
		request.ToolkitID <= 0 || request.ToolkitID > math.MaxInt32 {
		return indexmetaapp.ErrInvalidCurrentIndexMetaRequest
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	projectID, actorID, toolkitID := request.ProjectID, int32(request.ActorUserID), request.ToolkitID
	if err := s.requireToolkit(ctx, projectID, actorID, toolkitID); err != nil {
		return err
	}
	// An id that is not a registry uuid names no row, exactly as an unknown id
	// does.
	if !indexingapp.ValidCanonicalUUID(request.IndexMetaID) {
		return indexmetaapp.ErrCurrentIndexMetaNotFound
	}
	row, err := s.store.MarkDeleted(ctx, projectID, toolkitID, request.IndexMetaID)
	switch {
	case errors.Is(err, ErrNotFound):
		return indexmetaapp.ErrCurrentIndexMetaNotFound
	case errors.Is(err, ErrActiveRun):
		return indexingapp.ErrCurrentIndexMetaConflict
	case err != nil:
		return dependencyError(ctx, indexmetaapp.ErrCurrentIndexMetaUnavailable, err)
	}

	attemptCtx, cancelAttempt := context.WithTimeout(ctx, RouteVectorDeleteBudget)
	vectorErr := s.vectors.DeleteIndexVectors(attemptCtx, indexingapp.IndexVectorNamespace{
		ProjectID: projectID, IndexID: row.IndexID,
	})
	cancelAttempt()
	switch {
	case vectorErr == nil:
		if err := s.store.PurgeDeleted(ctx, row.IndexID); err != nil {
			// The tombstone stays; the sweeper repeats the (idempotent) deletion
			// of the vectors and the purge.
			s.report(err)
		}
	case errors.Is(vectorErr, indexingapp.ErrIndexVectorDeletionDeferred):
		// Pending, by design, until the vector store client exists; the
		// sweeper skips tombstones while the hook is deferred.
	case ctx.Err() != nil:
		// The request itself ended; the tombstone stays for the sweeper.
	default:
		// The budget ran out or the store failed: the sweeper finishes it.
		s.report(vectorErr)
	}

	if err := s.schedules.DeleteCurrentIndexSchedule(ctx, projectID, toolkitID, row.Name); err != nil {
		if errors.Is(err, indexmetaapp.ErrCurrentIndexScheduleToolkitMissing) {
			return &indexmetaapp.ScheduleToolkitMissingError{ProjectID: projectID, ToolkitID: toolkitID, IndexName: row.Name}
		}
		safe := dependencyError(ctx, indexmetaapp.ErrCurrentIndexScheduleUnavailable, err)
		if !errors.Is(safe, indexmetaapp.ErrCurrentIndexScheduleUnavailable) {
			return safe
		}
		return &indexmetaapp.ScheduleCleanupError{ProjectID: projectID, ToolkitID: toolkitID, IndexName: row.Name}
	}
	return nil
}

// SaveConfiguration replaces one index's configuration without starting a run.
// The state, task id, history and counts belong to the run path and are left
// alone.
func (s *Service) SaveConfiguration(ctx context.Context, request indexmetaapp.ConfigurationRequest) error {
	if s == nil || ctx == nil || !validText(request.IndexName, indexmetaapp.MaxCurrentIndexMetaCollectionBytes) ||
		request.ProjectID <= 0 || request.ProjectID > math.MaxInt32 ||
		request.ActorUserID <= 0 || request.ActorUserID > math.MaxInt32 ||
		request.ToolkitID <= 0 || request.ToolkitID > math.MaxInt32 {
		return indexmetaapp.ErrInvalidCurrentIndexMetaRequest
	}
	if err := validConfiguration(request.Configuration); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	projectID, actorID, toolkitID := request.ProjectID, int32(request.ActorUserID), request.ToolkitID
	if err := s.requireToolkit(ctx, projectID, actorID, toolkitID); err != nil {
		return err
	}
	err := s.store.SaveConfiguration(ctx, projectID, toolkitID, request.IndexName, request.Configuration)
	switch {
	case errors.Is(err, ErrNotFound):
		return indexmetaapp.ErrCurrentIndexMetaNotFound
	case err != nil:
		return dependencyError(ctx, indexmetaapp.ErrCurrentIndexConfigurationUnavailable, err)
	}
	return nil
}

// validConfiguration accepts exactly one bounded JSON object: the same rule as
// the Python path, so a configuration that could be saved can always be
// replayed by the next reindex.
func validConfiguration(configuration json.RawMessage) error {
	if len(configuration) == 0 || len(configuration) > indexmetaapp.MaxCurrentIndexConfigurationBytes ||
		!json.Valid(configuration) {
		return indexmetaapp.ErrCurrentIndexConfigurationInvalid
	}
	trimmed := bytes.TrimSpace(configuration)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return indexmetaapp.ErrCurrentIndexConfigurationInvalid
	}
	return nil
}

func validText(value string, limit int) bool {
	return value != "" && len(value) <= limit && utf8.ValidString(value) &&
		!strings.ContainsAny(value, "\x00\r\n")
}

func dependencyError(ctx context.Context, safe, cause error) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if errors.Is(cause, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return safe
}
