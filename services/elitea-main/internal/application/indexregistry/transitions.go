package indexregistry

import (
	"encoding/json"
	"fmt"
	"math"
	"time"

	indexingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexing"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
)

// Metadata is the `metadata` object of one list element: the keys index_meta's
// cmetadata carries, in the shapes the web client reads
// (apps/elitea-web/.../indexes/api/indexesApi.ts). The typed counts the Rust
// runtime reports are added only once a run has reported them, so a row that
// has never completed is indistinguishable from an index_meta row.
//
// The response shape has no separate "total" and "last run" keys, so the
// existing keys are mapped as follows:
//
//   - `report` (and `total`) is the canonical report of the last run that
//     ended (runRecord.Report); `skipped` stays the flat reason-to-count map.
//   - `indexed` and `indexed_chunks` are the INDEX's totals as the last
//     applied result reported them (row.TotalDocuments, row.TotalChunks, from
//     IndexIngestSummaryV1.total_documents/total_chunks) whatever the last
//     run did, so the list badge shows what the store holds. An incremental
//     run that changed nothing reports the same totals again. A run's own
//     counts are in its report and history entry only.
//   - `updated`, `failed_chunks` and `skipped` are the LAST run's counts.
//   - every `history` entry of a run carries that run's counts in its
//     `report` (`report.totals.indexed` is the documents that run wrote) and
//     `total`; snapshot drops the flat `indexed`, `indexed_chunks`,
//     `failed_chunks` and `skipped`, because at the top level they are the
//     index's totals, not the run's (issue 3703). The run's notification
//     carries its counts too.
func Metadata(row Row) map[string]any { return metadata(row, false) }

// MetadataExact is Metadata with every history entry carrying its full
// canonical report: the single-index read.
func MetadataExact(row Row) map[string]any { return metadata(row, true) }

func metadata(row Row, exact bool) map[string]any {
	metadata := runMetadata(row)
	metadata["indexed"] = row.TotalDocuments
	if row.Stamped() {
		metadata["indexed_chunks"] = row.TotalChunks
	}
	history := make([]any, len(row.History))
	for i, entry := range row.History {
		// Each entry is decoded once. The newest also becomes the top-level
		// report, always in full; the others are full only for an exact read.
		record, decoded := recordOf(entry)
		newest := i == len(row.History)-1
		history[i] = expandEntry(entry, record, decoded, exact)
		if newest && decoded {
			report := record.Report()
			metadata["report"] = report
			metadata["total"] = report.Totals.Total
		}
	}
	metadata["history"] = history
	return metadata
}

// runMetadata is the top level with the run's own counts and without the
// history: what a history entry snapshots.
func runMetadata(row Row) map[string]any {
	metadata := map[string]any{
		"collection":           row.Name,
		"type":                 "index_meta",
		"indexed":              row.Indexed,
		"updated":              row.Updated,
		"state":                string(row.State),
		"index_configuration":  configurationObject(row.IndexConf),
		"created_on":           currentRunCreatedOn(row),
		"updated_on":           unixSeconds(row.UpdatedAt),
		"task_id":              nullableString(row.TaskID),
		"conversation_id":      nullableString(row.ConvID),
		"toolkit_id":           row.ToolkitID,
		"execution_id":         nullableText(row.ExecutionID),
		"execution_generation": nullableInt(row.ExecutionID != "", row.ExecutionGeneration),
		"index_generation":     row.IndexGeneration,
		"index_meta_id":        nullableText(row.MetaID),
		"correlation_id":       nullableText(row.CorrelationID),
	}
	if row.Error != nil {
		metadata["error"] = *row.Error
	}
	if row.Stamped() {
		metadata["indexed_chunks"] = row.Chunks
		metadata["failed_chunks"] = row.Failed
		metadata["skipped"] = skippedAny(row.Skipped)
		metadata["embedding_model"] = row.Model
		metadata["embedding_dimension"] = row.Dimension
	}
	return metadata
}

// configurationObject is the stored configuration, shared and not copied: a
// read only serializes it. A nil configuration reads as {}.
func configurationObject(configuration map[string]any) map[string]any {
	if configuration == nil {
		return map[string]any{}
	}
	return configuration
}

func skippedAny(skipped map[string]uint64) map[string]any {
	out := make(map[string]any, len(skipped))
	for reason, count := range skipped {
		out[reason] = count
	}
	return out
}

func nullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullableInt(present bool, value int64) any {
	if !present {
		return nil
	}
	return value
}

// currentRunCreatedOn is when the newest run was admitted: the last history
// entry's created_on, as index_meta's top level carries the current run's.
func currentRunCreatedOn(row Row) any {
	if len(row.History) > 0 {
		if value, ok := row.History[len(row.History)-1]["created_on"]; ok {
			return value
		}
	}
	return unixSeconds(row.CreatedAt)
}

// snapshot is one history entry: the top level at that moment, without the
// history itself and without the chunking configuration, which index_meta
// repeats once per run and which made the list response grow linearly
// (issue #297).
func snapshot(row Row, record *runRecord) map[string]any {
	entry := runMetadata(row)
	if record != nil {
		// The record is the entry's only copy of the run's counts.
		entry[runRecordKey] = *record
		for _, key := range []string{"indexed", "indexed_chunks", "failed_chunks", "skipped"} {
			delete(entry, key)
		}
	}
	if configuration, ok := entry["index_configuration"].(map[string]any); ok {
		// Copied first: the map is the row's own, and the row keeps its
		// chunking configuration.
		configuration = copyObject(configuration)
		delete(configuration, "chunking_config")
		entry["index_configuration"] = configuration
	}
	return entry
}

// createdMarker is the permanent, run-neutral first entry of a new index.
func createdMarker(row Row) map[string]any {
	marker := snapshot(row, nil)
	marker["state"] = string(StateCreated)
	marker["task_id"] = nil
	marker["conversation_id"] = nil
	for _, key := range []string{
		"execution_id", "execution_generation", "index_generation", "index_meta_id", "correlation_id",
	} {
		delete(marker, key)
	}
	return marker
}

// boundHistory keeps the newest entries within both caps. It discards a
// contiguous prefix, as the retired pgvector writer did.
func boundHistory(history []map[string]any) []map[string]any {
	if len(history) > MaxHistoryEntries {
		history = history[len(history)-MaxHistoryEntries:]
	}
	if len(history) == 0 {
		return history
	}
	last := len(history) - 1
	total := len("[]")
	first := last
	for index := last; index >= 0; index-- {
		entry, err := json.Marshal(history[index])
		if err != nil {
			break
		}
		next := total + len(entry)
		if index < last {
			next += len(",")
		}
		if index < last && next > MaxHistoryBytes {
			break
		}
		total = next
		first = index
	}
	return history[first:]
}

// matchesRun reports whether a history entry belongs to the run of the fence.
func matchesRun(entry map[string]any, executionID string, generation int64) bool {
	if entry["execution_id"] != executionID {
		return false
	}
	switch value := entry["execution_generation"].(type) {
	case int64:
		return value == generation
	case json.Number:
		parsed, err := value.Int64()
		return err == nil && parsed == generation
	case float64:
		return int64(value) == generation
	}
	return false
}

// The history reasons of a run that was still `in_progress` when it was found
// dead (see EndDeadRun).
const (
	// abandonedReason: its execution job is missing, or it SUCCEEDED and its
	// result was never applied within SettlingGrace.
	abandonedReason = "abandoned"
	// executionFailedReason: its job FAILED or was QUARANTINED before its
	// failed effect landed.
	executionFailedReason = "execution_failed"
)

// Effective is the row as its run's outcome will record it. A row whose run
// is dead (Dead: `in_progress`, its job over, its terminal effect not landed
// yet) reads as that outcome; any other row reads as stored. The list, the
// exact read and the scheduler read this, so a dead run never looks active.
func (r Row) Effective() Row {
	if !r.Dead() {
		return r
	}
	return EndDeadRun(r)
}

// EndDeadRun records the outcome of a dead run, derived from its execution job
// (RunStatus): a cancelled job is `cancelled` (as the queued cancel effect
// would record it), a failed or quarantined one is `failed`, and a missing job
// or a success whose result was never applied in time is `failed` with reason
// "abandoned". A row whose run is not dead is returned unchanged.
func EndDeadRun(row Row) Row {
	if !row.Dead() {
		return row
	}
	next := row.clone()
	switch {
	case !row.Job.SettledAt.IsZero():
		next.UpdatedAt = row.Job.SettledAt.UTC()
	case !row.ObservedAt.IsZero():
		next.UpdatedAt = row.ObservedAt.UTC()
	}
	reason := ""
	var record runRecord
	switch row.RunStatus() {
	case RunEndedCancelled:
		next.State = StateCancelled
		next.TaskID = nil
		next.Error = nil
		record = cancelledRecord()
	case RunEndedFailed:
		reason = executionFailedReason
		next.State = StateFailed
		next.Error = ptr("the indexing run failed")
		record = failureRecord(statusError, *next.Error)
	default:
		reason = abandonedReason
		next.State = StateFailed
		next.Error = ptr(abandonedReason)
		record = failureRecord(statusError, abandonedReason)
	}
	finishRun(&next, record)
	if reason != "" {
		// finishRun replaced (or appended) the newest entry with a fresh map.
		next.History[len(next.History)-1]["reason"] = reason
	}
	return next
}

// StartRun is the admission initializer's transition. existing is nil when the
// index has no live row. It returns the row to store and whether anything
// changed; a retry of the same admitted run changes nothing.
//
// A row `in_progress` refuses a new run only while its run is active (its
// execution job is live, or SUCCEEDED with the result still being applied).
// When the run is dead its outcome is recorded first (EndDeadRun: cancelled,
// failed, or failed with reason "abandoned" when the job is missing) and the
// new run starts. The queued terminal effect of that run, when it lands later,
// names an older index generation and is refused as superseded, so it cannot
// overwrite the new run.
func StartRun(existing *Row, run indexingapp.RegistryInitialRun) (Row, bool, error) {
	if err := run.Validate(); err != nil {
		return Row{}, false, err
	}
	configuration, err := decodeObject(run.Configuration)
	if err != nil {
		return Row{}, false, indexingapp.ErrCurrentIndexMetaInitializationInvalid
	}
	admitted := run.AdmittedAt.UTC()
	generation := int64(run.Generation)
	indexGeneration := int64(run.IndexGeneration)

	var next Row
	if existing == nil {
		next = Row{
			ProjectID: run.ProjectID,
			ToolkitID: run.ToolkitID,
			Name:      run.IndexName,
			Skipped:   map[string]uint64{},
			CreatedAt: admitted,
		}
	} else {
		stored := *existing
		if stored.MetaID == run.MetaID {
			// A retry of the same admission must find the row exactly as the
			// first attempt left it, or it names a different run.
			if stored.IndexGeneration != indexGeneration || stored.ExecutionID != run.ExecutionID ||
				stored.ExecutionGeneration != generation {
				return Row{}, false, indexingapp.ErrCurrentIndexMetaConflict
			}
			return stored, false, nil
		}
		if stored.IndexGeneration > indexGeneration {
			return Row{}, false, indexingapp.ErrCurrentIndexMetaSuperseded
		}
		if stored.IndexGeneration == indexGeneration || !stored.CanStartNextRun() {
			return Row{}, false, indexingapp.ErrCurrentIndexMetaConflict
		}
		next = EndDeadRun(stored).clone()
	}

	next.State = StateInProgress
	next.TaskID = ptr(run.ExecutionID)
	next.Error = nil
	next.ConvID = nil
	next.IndexConf = configuration
	// The target and branch this run reads replace the stored ones. A run of a
	// family with no targets names none, and clears what was there.
	next.Target = run.Target
	next.TargetBranch = run.TargetBranch
	// The counts describe the run in flight, as index_meta's initial write
	// resets them. The embedding stamp is the index's, and is kept.
	resetRunCounts(&next)
	next.ExecutionID = run.ExecutionID
	next.ExecutionGeneration = generation
	next.IndexGeneration = indexGeneration
	next.MetaID = run.MetaID
	next.CorrelationID = run.CorrelationID
	next.UpdatedAt = admitted

	runEntry := func() map[string]any {
		entry := snapshot(next, nil)
		entry["created_on"] = unixSeconds(admitted)
		return entry
	}
	if existing == nil {
		next.History = []map[string]any{createdMarker(next), runEntry()}
	} else {
		next.History = append(next.History, runEntry())
	}
	next.History = boundHistory(next.History)
	return next, true, nil
}

// resetRunCounts zeroes the counts that describe the newest run, so the flat
// per-run keys (updated, failed_chunks, skipped) always belong to the same run
// as the top-level report. The index's totals and embedding stamp are the
// index's, and are kept.
func resetRunCounts(row *Row) {
	row.Indexed, row.Updated, row.Chunks, row.Failed = 0, 0, 0, 0
	row.Skipped = map[string]uint64{}
}

func fenceMatches(row Row, executionID string, generation, indexGeneration int64, metaID string) error {
	if row.IndexGeneration > indexGeneration {
		return indexingapp.ErrCurrentIndexMetaSuperseded
	}
	if row.ExecutionID != executionID || row.ExecutionGeneration != generation ||
		row.IndexGeneration != indexGeneration || (metaID != "" && row.MetaID != metaID) {
		return indexingapp.ErrCurrentIndexMetaConflict
	}
	return nil
}

// finishRun rewrites the newest history entry for the run to the row's new
// top level. When the run has no entry (the initializer never ran for it) one
// is appended, which is what the retired pgvector writer did when "the SDK
// never started".
func finishRun(row *Row, record runRecord) {
	entry := snapshot(*row, &record)
	if len(row.History) > 0 && matchesRun(row.History[len(row.History)-1], row.ExecutionID, row.ExecutionGeneration) {
		if created, ok := row.History[len(row.History)-1]["created_on"]; ok {
			entry["created_on"] = created
		}
		row.History[len(row.History)-1] = entry
	} else {
		row.History = append(row.History, entry)
	}
	row.History = boundHistory(row.History)
}

// ApplyTerminal applies a failed or cancelled transition. The first terminal
// transition of a run wins: a row already at rest is returned unchanged.
func ApplyTerminal(row Row, terminal indexingapp.RegistryTerminal) (Row, bool, error) {
	if err := terminal.Validate(); err != nil {
		return Row{}, false, err
	}
	if err := fenceMatches(
		row, terminal.ExecutionID, int64(terminal.Generation), int64(terminal.IndexGeneration), terminal.MetaID,
	); err != nil {
		return Row{}, false, err
	}
	if row.State != StateInProgress {
		return row, false, nil
	}
	next := row.clone()
	next.UpdatedAt = terminal.OccurredAt.UTC()
	var record runRecord
	switch terminal.State {
	case indexingapp.CurrentIndexMetaFailed:
		next.State = StateFailed
		next.Error = ptr(terminal.SafeError)
		record = failureRecord(statusError, terminal.SafeError)
	case indexingapp.CurrentIndexMetaCancelled:
		next.State = StateCancelled
		next.TaskID = nil
		next.Error = nil
		record = cancelledRecord()
	default:
		return Row{}, false, indexingapp.ErrCurrentIndexMetaInitializationInvalid
	}
	finishRun(&next, record)
	return next, true, nil
}

// StopRun is a user's Stop as the registry records it (issue 3428). Stop used
// to record only the job's desired state and leave the row `in_progress`
// until the worker or the outbox settled the job; a run that never reached
// that point kept the card "In Progress" for good. Now the row ends at Stop,
// as the Python path's index_cancel ended it:
//
//   - a live run whose job has been asked to stop (desired state CANCELLED)
//     ends `cancelled`, as ApplyTerminal ends it;
//   - a run that is already over (Dead) ends as its job did (EndDeadRun);
//   - a run whose job SUCCEEDED and whose result is still being applied
//     (RunSettling) is left for that result;
//   - a row at rest, a row of another run (a Stop left over from an earlier
//     run), and a live job that was not asked to stop are not touched.
//
// A row at rest whose job is still winding down cannot start a new run: the
// admission refuses any run of the index while one of its jobs is not
// terminal (ListActiveIndexIngestTarget), so two runs never write into one
// index. The worker's later terminal effect or result finds the row at rest
// and changes nothing (ApplyTerminal, ApplyResult: the first terminal wins). The
// vectors the run wrote stay (ADR-0030 decision 3).
func StopRun(row Row, executionID string) (Row, bool) {
	if row.State != StateInProgress || executionID == "" || row.ExecutionID != executionID {
		return row, false
	}
	switch row.RunStatus() {
	case RunLive:
		if row.Job.DesiredState != desiredCancelled {
			return row, false
		}
	case RunSettling, RunAtRest:
		return row, false
	default:
		return EndDeadRun(row), true
	}
	next := row.clone()
	if !row.ObservedAt.IsZero() {
		next.UpdatedAt = row.ObservedAt.UTC()
	}
	next.State = StateCancelled
	next.TaskID = nil
	next.Error = nil
	finishRun(&next, cancelledRecord())
	return next, true
}

// Result is the typed terminal result of one run, as the output projection
// hands it over (outputapp.IndexIngestSummary plus the run it belongs to).
type Result struct {
	ExecutionID string
	Generation  uint64
	OccurredAt  time.Time
	Summary     outputapp.IndexIngestSummary
}

// DimensionMismatchError is the failure a result gets when it names another
// embedding space than the index was stamped with.
type DimensionMismatchError struct {
	StampedModel     string
	StampedDimension int32
	ResultModel      string
	ResultDimension  int32
}

func (e *DimensionMismatchError) Error() string {
	if e.StampedDimension != e.ResultDimension {
		return fmt.Sprintf(
			"embedding dimension changed from %d (%s) to %d (%s): an index keeps one embedding space, re-index into a new index to change the model",
			e.StampedDimension, e.StampedModel, e.ResultDimension, e.ResultModel,
		)
	}
	return fmt.Sprintf(
		"embedding model changed from %s to %s (both %d-dimensional): an index keeps one embedding space, re-index into a new index to change the model",
		e.StampedModel, e.ResultModel, e.StampedDimension,
	)
}

// stampsEmbedding reports whether a result may stamp (or must match) the
// index's embedding space: it indexed something. An error result, and a result
// that wrote no chunk, say nothing about the space the vectors live in, so a
// failed first run never locks the index to a model it did not finish using.
func stampsEmbedding(summary outputapp.IndexIngestSummary) bool {
	return summary.EmbeddingDimension != 0 && summary.IndexedChunks > 0 &&
		(summary.Status == outputapp.IndexIngestStatusOK ||
			summary.Status == outputapp.IndexIngestStatusPartlyIndexed)
}

// CheckEmbedding returns the mismatch a result would be turned into a failure
// for: it would stamp the index, the index is already stamped, and the two
// differ. It reads nothing but its arguments.
func CheckEmbedding(row Row, summary outputapp.IndexIngestSummary) *DimensionMismatchError {
	if !stampsEmbedding(summary) || !row.Stamped() {
		return nil
	}
	dimension := int32(summary.EmbeddingDimension)
	if row.Dimension == dimension && row.Model == summary.EmbeddingModel {
		return nil
	}
	return &DimensionMismatchError{
		StampedModel: row.Model, StampedDimension: row.Dimension,
		ResultModel: summary.EmbeddingModel, ResultDimension: dimension,
	}
}

// NoTypedSummaryReason is the failure of a rust-mode result that carries no
// inline IndexIngestSummaryV1 (only an artifact). The Rust worker always sends
// the typed summary; one without it cannot stamp, count or be trusted as a
// success, so the registry records the run failed instead.
const NoTypedSummaryReason = "the index result carries no typed summary"

// failureSummary is a failed terminal summary with a safe message.
func failureSummary(message string) outputapp.IndexIngestSummary {
	return outputapp.IndexIngestSummary{
		Status:        outputapp.IndexIngestStatusError,
		Message:       message,
		TerminalState: outputapp.IndexIngestTerminalFailed,
	}
}

// FailedSummary is the summary a mismatching result is recorded as.
func (e *DimensionMismatchError) FailedSummary() outputapp.IndexIngestSummary {
	return failureSummary(e.Error())
}

// RecordedSummary is what the registry records for a result reported against
// this row, and what the user-facing surfaces (the notification, the
// activity) describe: the worker's summary, or a failure when the result has
// no typed summary (NoTypedSummaryReason) or names another embedding space
// than the index was stamped with (DimensionMismatchError). overridden reports
// the second case.
//
// This is a BACKSTOP. The worker is told the expected embedding space in the
// index command (IndexIngestCommandV1.expected_embedding_model/_dimension) and
// must fail before writing a vector when it differs; a worker that ignores
// that reaches this check. The output projection does not record what this
// returns when overridden is true: it REFUSES the frame before writing
// anything (outputapp.ErrIndexResultRefused, RUNTIME_ERROR_CODE_V1_RESULT_REFUSED),
// and the worker answers with a FAILED RuntimeError terminal carrying that
// code, which the registry terminalizer records as `failed`. So the
// settlement, the projection and the registry agree. The failure summary this
// returns is what a caller that does record (IndexRegistryRepository.ApplyResult,
// tests, a result replay) stores, and what the refusal's reason is taken from.
func RecordedSummary(row Row, summary outputapp.IndexIngestSummary) (recorded outputapp.IndexIngestSummary, overridden bool) {
	if summary == (outputapp.IndexIngestSummary{}) {
		return failureSummary(NoTypedSummaryReason), true
	}
	if mismatch := CheckEmbedding(row, summary); mismatch != nil {
		return mismatch.FailedSummary(), true
	}
	return summary, false
}

// ApplyResult applies the typed result of a run that reached the output
// projection. It returns the row to store and whether anything changed. A row
// not `in_progress` is returned unchanged: a cancel or an earlier terminal
// transition has already won.
//
// The result is recorded as RecordedSummary says: the first result that
// indexed something (status ok or partly_indexed, at least one chunk) stamps
// the model and dimension (ADR-0030 decision 2); a later one with another
// dimension, or another model, touches neither the counts nor the stamp and
// fails the run with a message that says so, and so does a result without a
// typed summary (the output projection refuses such a result before reaching
// here; see RecordedSummary). A result that carries the totals
// (Summary.TotalsPresent) sets the index's totals (TotalDocuments,
// TotalChunks) from them, zero included and whatever its status: they are the
// store as it is after the run, not a sum over the bounded document list, and
// a run that failed after writing reports the store it left behind. A result
// without them leaves the totals as they were.
func ApplyResult(row Row, result Result) (next Row, changed bool, err error) {
	if result.ExecutionID == "" || result.Generation == 0 ||
		result.Generation > math.MaxInt64 || result.OccurredAt.IsZero() {
		return Row{}, false, indexingapp.ErrCurrentIndexMetaInitializationInvalid
	}
	if result.Summary != (outputapp.IndexIngestSummary{}) {
		if err := result.Summary.Validate(); err != nil {
			return Row{}, false, indexingapp.ErrCurrentIndexMetaInitializationInvalid
		}
	}
	if row.ExecutionID != result.ExecutionID || row.ExecutionGeneration != int64(result.Generation) {
		return Row{}, false, indexingapp.ErrCurrentIndexMetaConflict
	}
	if row.State != StateInProgress {
		return row, false, nil
	}
	summary, overridden := RecordedSummary(row, result.Summary)
	next = row.clone()
	next.UpdatedAt = result.OccurredAt.UTC()
	if overridden {
		next.State = StateFailed
		next.Error = ptr(summary.Message)
		finishRun(&next, failureRecord(statusError, summary.Message))
		return next, true, nil
	}
	if stampsEmbedding(summary) && !next.Stamped() {
		next.Model = summary.EmbeddingModel
		next.Dimension = int32(summary.EmbeddingDimension)
		next.Collection = CollectionName(summary.EmbeddingModel, next.Dimension)
	}

	if summary.HasTypedResult() {
		next.Indexed = int64(summary.IndexedDocuments)
	} else {
		next.Indexed = int64(summary.Indexed)
	}
	if summary.TotalsPresent {
		next.TotalDocuments = int64(summary.TotalDocuments)
		next.TotalChunks = int64(summary.TotalChunks)
	}
	next.Updated = int64(summary.Updated)
	next.Chunks = int64(summary.IndexedChunks)
	next.Failed = int64(summary.FailedChunks)
	next.Skipped = summary.Skipped()

	status := statusOK
	switch {
	case summary.TerminalState == outputapp.IndexIngestTerminalCancelled:
		status = statusCancelled
		// Stopped after touching the store: the counts and totals above are
		// the store's; the row ends as ApplyTerminal ends a cancelled run.
		next.State = StateCancelled
		next.TaskID = nil
		next.Error = nil
	case summary.Status == outputapp.IndexIngestStatusError:
		status = statusError
		next.State = StateFailed
		next.Error = ptr(summary.Message)
	case summary.Status == outputapp.IndexIngestStatusPartlyIndexed:
		status = statusPartlyIndexed
		next.State = StatePartlyIndexed
		next.Error = nil
	default:
		next.State = StateCompleted
		next.Error = nil
	}
	finishRun(&next, resultRecord(summary, status))
	return next, true, nil
}

// VerifyManualStop checks the evidence the manual-Stop cleanup acts on: the
// row is cancelled for exactly the stopped run.
func VerifyManualStop(row Row, stop indexingapp.RegistryManualStop) error {
	if err := stop.Validate(); err != nil {
		return err
	}
	if err := fenceMatches(
		row, stop.ExecutionID, int64(stop.Generation), int64(stop.IndexGeneration), stop.MetaID,
	); err != nil {
		return err
	}
	if row.State != StateCancelled || row.TaskID != nil {
		return indexingapp.ErrCurrentIndexMetaConflict
	}
	return nil
}

// RecordScheduledFailure appends the failed-schedule entry. It is idempotent on
// effectID and leaves a run that is still in progress alone: a schedule that
// could not start must not overwrite the state of a run that did.
func RecordScheduledFailure(row Row, effectID, safeReason string, occurredAt time.Time) (Row, bool) {
	for _, entry := range row.History {
		if entry["schedule_effect_id"] == effectID {
			return row, false
		}
	}
	if row.State == StateInProgress {
		return row, false
	}
	next := row.clone()
	next.State = StateFailed
	next.Error = ptr(safeReason)
	next.UpdatedAt = occurredAt.UTC()
	// The entry describes this failed schedule only: the previous run's counts
	// are not carried into it, and its report holds the failure alone.
	resetRunCounts(&next)
	record := failureRecord(statusError, safeReason)
	entry := snapshot(next, &record)
	entry["schedule_effect_id"] = effectID
	next.History = boundHistory(append(next.History, entry))
	return next, true
}
