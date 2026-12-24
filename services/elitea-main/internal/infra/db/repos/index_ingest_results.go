package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"mime"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	indexregistryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexregistry"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const replayEventIndexIngest = "index.ingest.completed"

type IndexIngestOutputPolicy struct {
	LimitsRevision    string
	ArtifactMediaType string
	MaxArtifactBytes  uint64
}

func (p IndexIngestOutputPolicy) validate() error {
	if p.LimitsRevision == "" || len(p.LimitsRevision) > 256 || strings.ContainsRune(p.LimitsRevision, '\x00') || p.ArtifactMediaType == "" || len(p.ArtifactMediaType) > 256 || p.MaxArtifactBytes == 0 || p.MaxArtifactBytes > math.MaxInt64 {
		return errors.New("index output policy is incomplete")
	}
	if _, _, err := mime.ParseMediaType(p.ArtifactMediaType); err != nil {
		return errors.New("index output artifact media type is invalid")
	}
	return nil
}

type indexIngestReadQueries interface {
	GetExpectedIndexIngestHeader(context.Context, sqlcgen.GetExpectedIndexIngestHeaderParams) (sqlcgen.GetExpectedIndexIngestHeaderRow, error)
	ListExpectedIndexIngestEntries(context.Context, sqlcgen.ListExpectedIndexIngestEntriesParams) ([]sqlcgen.ListExpectedIndexIngestEntriesRow, error)
	GetDurableIndexResultArtifact(context.Context, sqlcgen.GetDurableIndexResultArtifactParams) (sqlcgen.GetDurableIndexResultArtifactRow, error)
}

type currentIndexTerminalNotificationQueries interface {
	InsertCurrentIndexTerminalNotification(
		context.Context,
		sqlcgen.InsertCurrentIndexTerminalNotificationParams,
	) (int64, error)
}

type IndexIngestResultsRepository struct {
	queries  indexIngestReadQueries
	projects projectStore
	policy   IndexIngestOutputPolicy
	activity currentIndexActivityProjector
	// registry applies each result to elitea_runtime.index_registry in the
	// projecting transaction (ELITEA_INDEXING_RUNTIME=rust). Off, the Python
	// SDK writes its own index_meta row and nothing here changes.
	registry bool
	log      *slog.Logger
}

// WithLogger sets the logger the registry application warns with (a truncated
// document list). The default is slog.Default().
func (r *IndexIngestResultsRepository) WithLogger(logger *slog.Logger) *IndexIngestResultsRepository {
	if r != nil && logger != nil {
		r.log = logger
	}
	return r
}

func (r *IndexIngestResultsRepository) logger() *slog.Logger {
	if r == nil || r.log == nil {
		return slog.Default()
	}
	return r.log
}

// WithIndexRegistry makes the repository apply every terminal index result to
// the index registry, in the transaction that projects and settles it
// (ADR-0030 decision 2: the worker reports, Main records). It returns the
// repository so the composition root can chain it.
func (r *IndexIngestResultsRepository) WithIndexRegistry() *IndexIngestResultsRepository {
	if r != nil {
		r.registry = true
	}
	return r
}

// applyIndexRegistry records a run's terminal result on its registry row, in
// the projecting transaction, and returns the summary the user-facing surfaces
// (the notification and the chat activity) describe. Off (python mode) it
// returns the worker's summary and touches nothing.
//
// One locked read (LockIndexResultRow) decides whether the result can be
// recorded (indexregistry.RecordedSummary) and the same row is applied. A
// result without a typed summary, or one naming another embedding space than
// the index was stamped with, is REFUSED: outputapp.ErrIndexResultRefused is
// returned before anything is written, the projecting transaction rolls back,
// and the output server rejects the frame with
// RUNTIME_ERROR_CODE_V1_RESULT_REFUSED (ADR-0030 I1). The worker answers with a
// FAILED RuntimeError terminal carrying that code; that terminal takes the
// runtime-failure path, whose index terminal intent the registry terminalizer
// (indexing.RegistryIndexMetaTerminalizer) records as `failed`. So the
// settlement, the stored projection, the replay event and the registry agree,
// and no summary the worker did not report is ever shown as the run's.
//
// A worker that was told the expected embedding space in its command
// (IndexIngestCommandV1.expected_embedding_model/_dimension) fails before
// writing any vector and never reaches the refusal; it is the backstop for one
// that did not.
//
// After the row is applied, the run's per-document rows go into
// index_registry_documents in the same transaction (ADR-0030 decision 3): the
// documents written are upserted, the keys removed are deleted, and a run that
// stated its list is the WHOLE index (ReportsWholeIndex, the worker's
// whole_index_record) makes the rows exactly its list. The frame is bounded,
// so a truncated list is applied as far as it goes and logged; the row's totals
// are the store's whenever the summary carries them. An ERROR summary is
// applied the same way: a run that failed after writing reports the rows it
// wrote, the keys it deleted and the store's totals, so the registry follows
// the store, not the outcome.
func (r *IndexIngestResultsRepository) applyIndexRegistry(
	ctx context.Context,
	tx sqlExecutor,
	record outputRecord,
	result outputapp.IndexIngestResult,
) (outputapp.IndexIngestSummary, error) {
	summary := result.ResultSummary
	if !r.registry {
		return summary, nil
	}
	if record.ResourceProjectID <= 0 || record.ResourceProjectID > math.MaxInt32 {
		return summary, outputapp.ErrInvalidIndexIngestOutput
	}
	row, found, err := LockIndexResultRow(ctx, tx, objectids.ProjectIDFromInt64(int64(int32(record.ResourceProjectID))), record.ExecutionID, record.Generation)
	if err != nil {
		return summary, err
	}
	if !found || row.State != indexregistryapp.StateInProgress {
		// No row (a deleted index, or a run admitted under the python runtime)
		// or a row already at rest (a cancel won): nothing is recorded.
		return summary, nil
	}
	if refusal, overridden := indexregistryapp.RecordedSummary(row, summary); overridden {
		return summary, fmt.Errorf("%w: %s", outputapp.ErrIndexResultRefused, refusal.Message)
	}
	applied, err := ApplyIndexResult(ctx, tx, row, indexregistryapp.Result{
		ExecutionID: record.ExecutionID,
		Generation:  record.Generation,
		OccurredAt:  record.OccurredAt,
		Summary:     summary,
	})
	if err != nil {
		return summary, err
	}
	if applied {
		if err := applyIndexRegistryDocuments(ctx, tx, r.logger(), row.IndexID, record, result); err != nil {
			return summary, err
		}
	}
	return summary, nil
}

// applyIndexRegistryDocuments writes a run's per-document rows: see
// applyIndexRegistry. The result passed Validate, so the lists are bounded,
// the keys are distinct and none is in both lists.
func applyIndexRegistryDocuments(
	ctx context.Context,
	tx sqlExecutor,
	logger *slog.Logger,
	indexID string,
	record outputRecord,
	result outputapp.IndexIngestResult,
) error {
	if result.DocumentsTruncated {
		logger.WarnContext(ctx, "index result document list was truncated to the frame bound; the registry's per-document rows are a subset of the index",
			"index_id", indexID, "execution_id", record.ExecutionID, "generation", record.Generation,
			"documents", len(result.Documents), "removed", len(result.RemovedDocumentKeys),
			"total_documents", result.ResultSummary.TotalDocuments)
	}
	documents := make([]indexregistryapp.DocumentVersion, 0, len(result.Documents))
	keep := make([]string, 0, len(result.Documents))
	for _, document := range result.Documents {
		if document.ChunkCount > math.MaxInt32 {
			return outputapp.ErrInvalidIndexIngestOutput
		}
		documents = append(documents, indexregistryapp.DocumentVersion{
			Key: document.Key, Version: document.Version, ChunkCount: int32(document.ChunkCount),
		})
		keep = append(keep, document.Key)
	}
	if err := upsertIndexRegistryDocuments(ctx, tx, indexID, documents); err != nil {
		return err
	}
	if result.ReportsWholeIndex() {
		// The worker stated the list is the whole index: a row it does not
		// name is a document that is gone (a clean re-index, or a sync that
		// removed more than the removed list could carry). This covers
		// RemovedDocumentKeys too.
		_, err := deleteIndexRegistryDocumentsNotIn(ctx, tx, indexID, keep)
		return err
	}
	return deleteIndexRegistryDocuments(ctx, tx, indexID, result.RemovedDocumentKeys)
}

func NewIndexIngestResultsRepository(pool *pgxpool.Pool, policy IndexIngestOutputPolicy) (*IndexIngestResultsRepository, error) {
	if pool == nil {
		return nil, errors.New("index output database is required")
	}
	projects, err := newPostgresProjectStore(pool)
	if err != nil {
		return nil, err
	}
	repository, err := newIndexIngestResultsRepository(sqlcgen.New(pool), projects, policy)
	if err != nil {
		return nil, err
	}
	repository.activity = &postgresCurrentIndexActivityProjector{}
	return repository, nil
}

func newIndexIngestResultsRepository(queries indexIngestReadQueries, projects projectStore, policy IndexIngestOutputPolicy) (*IndexIngestResultsRepository, error) {
	if queries == nil || projects == nil {
		return nil, errors.New("index output query and project stores are required")
	}
	if err := policy.validate(); err != nil {
		return nil, err
	}
	return &IndexIngestResultsRepository{
		queries: queries, projects: projects, policy: policy,
		activity: noopCurrentIndexActivityProjector{},
	}, nil
}

func (r *IndexIngestResultsRepository) ExpectedIndexIngest(ctx context.Context, executionID string, generation uint64) (outputapp.ExpectedIndexIngest, error) {
	if executionID == "" || generation == 0 || generation > math.MaxInt64 {
		return outputapp.ExpectedIndexIngest{}, outputapp.ErrInvalidIndexIngestOutput
	}
	params := sqlcgen.GetExpectedIndexIngestHeaderParams{ExecutionID: executionID, Generation: int64(generation)}
	header, err := r.queries.GetExpectedIndexIngestHeader(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		return outputapp.ExpectedIndexIngest{}, outputapp.ErrInvalidIndexIngestOutput
	}
	if err != nil {
		return outputapp.ExpectedIndexIngest{}, fmt.Errorf("load index output header: %w", err)
	}
	if header.LimitsRevision != r.policy.LimitsRevision {
		return outputapp.ExpectedIndexIngest{}, fmt.Errorf("index output limits revision %q is not configured", header.LimitsRevision)
	}
	entries, err := r.queries.ListExpectedIndexIngestEntries(ctx, sqlcgen.ListExpectedIndexIngestEntriesParams(params))
	if err != nil {
		return outputapp.ExpectedIndexIngest{}, fmt.Errorf("load index output entries: %w", err)
	}
	expected, err := r.mapExpectedIndexIngest(header, entries)
	if err != nil {
		return outputapp.ExpectedIndexIngest{}, err
	}
	return expected, nil
}

func (r *IndexIngestResultsRepository) mapExpectedIndexIngest(header sqlcgen.GetExpectedIndexIngestHeaderRow, entries []sqlcgen.ListExpectedIndexIngestEntriesRow) (outputapp.ExpectedIndexIngest, error) {
	if header.Generation <= 0 || header.ResourceProjectID <= 0 || header.ProjectionProjectID <= 0 || len(entries) < 2 || len(entries) > executiondomain.MaxInputBundleEntries {
		return outputapp.ExpectedIndexIngest{}, errors.New("stored index output binding is invalid")
	}
	bundleDigest, err := storedDigest(header.InputBundleDigest)
	if err != nil {
		return outputapp.ExpectedIndexIngest{}, fmt.Errorf("stored index input bundle digest: %w", err)
	}
	expected := outputapp.ExpectedIndexIngest{
		TenantID:            header.TenantID,
		ResourceProjectID:   strconv.FormatInt(int64(header.ResourceProjectID), 10),
		ProjectionProjectID: strconv.FormatInt(int64(header.ProjectionProjectID), 10),
		CapabilityID:        header.CapabilityID,
		CommandID:           header.CommandID,
		ExecutionID:         header.ExecutionID,
		Generation:          uint64(header.Generation),
		LogicalOutputID:     "index-ingest:" + header.ExecutionID,
		InputBundleID:       header.InputBundleID,
		InputBundleDigest:   bundleDigest,
	}
	if header.LlmModelEntryID != nil {
		expected.Bindings.LLMModel.Present = true
	}
	if header.LlmConfigurationEntryID != nil {
		expected.Bindings.LLMConfiguration.Present = true
	}
	if header.McpTokensEntryID != nil {
		expected.Bindings.MCPTokens.Present = true
	}
	if header.EmbeddingBindingEntryID != nil {
		expected.Bindings.EmbeddingBinding.Present = true
	}

	classification := ""
	for _, entry := range entries {
		binding, err := storedIndexInputBinding(entry)
		if err != nil {
			return outputapp.ExpectedIndexIngest{}, err
		}
		if classification == "" {
			classification = entry.Classification
		} else if classification != entry.Classification {
			return outputapp.ExpectedIndexIngest{}, errors.New("stored index inputs have inconsistent classifications")
		}
		switch {
		case entry.EntryID == header.ToolkitConfigurationEntryID && entry.SemanticRole == executiondomain.IndexToolkitConfigurationRole:
			if expected.Bindings.ToolkitConfiguration != (outputapp.IndexInputBinding{}) {
				return outputapp.ExpectedIndexIngest{}, errors.New("stored toolkit configuration binding is duplicated")
			}
			expected.Bindings.ToolkitConfiguration = binding
		case entry.EntryID == header.ToolParametersEntryID && entry.SemanticRole == executiondomain.IndexToolParametersRole:
			if expected.Bindings.ToolParameters != (outputapp.IndexInputBinding{}) {
				return outputapp.ExpectedIndexIngest{}, errors.New("stored tool parameters binding is duplicated")
			}
			expected.Bindings.ToolParameters = binding
		case header.LlmModelEntryID != nil && entry.EntryID == *header.LlmModelEntryID && entry.SemanticRole == executiondomain.IndexLLMModelRole:
			if expected.Bindings.LLMModel.Binding != (outputapp.IndexInputBinding{}) {
				return outputapp.ExpectedIndexIngest{}, errors.New("stored LLM model binding is duplicated")
			}
			expected.Bindings.LLMModel.Binding = binding
		case header.LlmConfigurationEntryID != nil && entry.EntryID == *header.LlmConfigurationEntryID && entry.SemanticRole == executiondomain.IndexLLMConfigurationRole:
			if expected.Bindings.LLMConfiguration.Binding != (outputapp.IndexInputBinding{}) {
				return outputapp.ExpectedIndexIngest{}, errors.New("stored LLM configuration binding is duplicated")
			}
			expected.Bindings.LLMConfiguration.Binding = binding
		case header.McpTokensEntryID != nil && entry.EntryID == *header.McpTokensEntryID && entry.SemanticRole == executiondomain.IndexMCPTokensRole:
			if expected.Bindings.MCPTokens.Binding != (outputapp.IndexInputBinding{}) {
				return outputapp.ExpectedIndexIngest{}, errors.New("stored MCP token binding is duplicated")
			}
			expected.Bindings.MCPTokens.Binding = binding
		case header.EmbeddingBindingEntryID != nil && entry.EntryID == *header.EmbeddingBindingEntryID && entry.SemanticRole == executiondomain.IndexEmbeddingBindingRole:
			if expected.Bindings.EmbeddingBinding.Binding != (outputapp.IndexInputBinding{}) {
				return outputapp.ExpectedIndexIngest{}, errors.New("stored embedding binding is duplicated")
			}
			expected.Bindings.EmbeddingBinding.Binding = binding
		default:
			return outputapp.ExpectedIndexIngest{}, errors.New("stored index input entry is unbound or has the wrong semantic role")
		}
	}
	expected.ArtifactContract = outputapp.IndexArtifactContract{
		MediaType:      r.policy.ArtifactMediaType,
		Classification: classification,
		MaxByteLength:  r.policy.MaxArtifactBytes,
	}
	if err := expected.Validate(); err != nil {
		return outputapp.ExpectedIndexIngest{}, fmt.Errorf("invalid stored index output binding: %w", err)
	}
	return expected, nil
}

func storedIndexInputBinding(entry sqlcgen.ListExpectedIndexIngestEntriesRow) (outputapp.IndexInputBinding, error) {
	digest, err := storedDigest(entry.ContentDigest)
	if err != nil {
		return outputapp.IndexInputBinding{}, fmt.Errorf("stored index input digest: %w", err)
	}
	binding := outputapp.IndexInputBinding{EntryID: entry.EntryID, ImmutableVersion: entry.EntryVersion, ContentDigest: digest}
	if err := binding.Validate(); err != nil {
		return outputapp.IndexInputBinding{}, fmt.Errorf("invalid stored index input binding: %w", err)
	}
	return binding, nil
}

func (r *IndexIngestResultsRepository) VerifyDurable(ctx context.Context, request outputapp.ArtifactVerificationRequest) (outputapp.DurableIndexArtifact, error) {
	if err := request.Validate(); err != nil {
		return outputapp.DurableIndexArtifact{}, err
	}
	if request.Generation > math.MaxInt64 {
		return outputapp.DurableIndexArtifact{}, outputapp.ErrInvalidIndexIngestOutput
	}
	resourceProjectID, err := parseProjectID(request.ResourceProjectID)
	if err != nil || resourceProjectID > math.MaxInt32 {
		return outputapp.DurableIndexArtifact{}, outputapp.ErrInvalidIndexIngestOutput
	}
	projectionProjectID, err := parseProjectID(request.ProjectionProjectID)
	if err != nil || projectionProjectID > math.MaxInt32 {
		return outputapp.DurableIndexArtifact{}, outputapp.ErrInvalidIndexIngestOutput
	}
	row, err := r.queries.GetDurableIndexResultArtifact(ctx, sqlcgen.GetDurableIndexResultArtifactParams{
		ArtifactID:          request.Artifact.ArtifactID,
		ImmutableVersion:    request.Artifact.ImmutableVersion,
		ExecutionID:         request.ExecutionID,
		Generation:          int64(request.Generation),
		ResourceProjectID:   int32(resourceProjectID),
		TenantID:            request.TenantID,
		ProjectionProjectID: int32(projectionProjectID),
		CommandID:           request.CommandID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return outputapp.DurableIndexArtifact{}, outputapp.ErrIndexIngestArtifactUnavailable
	}
	if err != nil {
		return outputapp.DurableIndexArtifact{}, fmt.Errorf("load durable index artifact: %w", err)
	}
	if row.ByteLength <= 0 || !row.BytesVerifiedAt.Valid || row.BytesVerifiedAt.Time.IsZero() {
		return outputapp.DurableIndexArtifact{}, outputapp.ErrIndexIngestArtifactUnavailable
	}
	digest, err := storedDigest(row.Digest)
	if err != nil {
		return outputapp.DurableIndexArtifact{}, outputapp.ErrIndexIngestArtifactMismatch
	}
	verified := outputapp.DurableIndexArtifact{
		Reference: outputapp.IndexArtifactReference{
			ArtifactID:       row.ArtifactID,
			ImmutableVersion: row.ImmutableVersion,
			MediaType:        row.MediaType,
			ByteLength:       uint64(row.ByteLength),
			Digest:           digest,
			Classification:   row.Classification,
		},
		StorageRecordID: row.StorageRecordID,
		VerifiedAt:      row.BytesVerifiedAt.Time.UTC(),
	}
	if err := verified.Validate(); err != nil {
		return outputapp.DurableIndexArtifact{}, outputapp.ErrIndexIngestArtifactUnavailable
	}
	return verified, nil
}

func (r *IndexIngestResultsRepository) ProjectIndexIngest(ctx context.Context, projection outputapp.IndexIngestProjection) (outputapp.ProjectionOutcome, error) {
	if err := projection.Frame.Validate(); err != nil {
		return outputapp.ProjectionOutcome{}, err
	}
	hasArtifact := projection.Frame.Result.ResultArtifact != (outputapp.IndexArtifactReference{})
	if hasArtifact {
		if err := projection.VerifiedArtifact.Validate(); err != nil || projection.VerifiedArtifact.Reference != projection.Frame.Result.ResultArtifact || projection.VerifiedArtifact.Reference.ByteLength > math.MaxInt64 {
			return outputapp.ProjectionOutcome{}, outputapp.ErrIndexIngestArtifactMismatch
		}
	} else if projection.VerifiedArtifact != (outputapp.DurableIndexArtifact{}) {
		return outputapp.ProjectionOutcome{}, outputapp.ErrIndexIngestArtifactMismatch
	}
	record, projectID, err := indexOutputRecord(projection.Frame)
	if err != nil {
		return outputapp.ProjectionOutcome{}, err
	}
	browserData, err := indexReplayData(projection.Frame.Result)
	if err != nil {
		return outputapp.ProjectionOutcome{}, err
	}

	var outcome outputapp.ProjectionOutcome
	cancellationWon := false
	err = r.projects.WithinProjectTx(ctx, objectids.ProjectIDFromInt64(projectID), pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite}, func(tx sqlExecutor) error {
		existing, err := loadExistingOutput(ctx, tx, record)
		if err == nil {
			switch {
			case sameDurableOutput(existing, record):
				if record.SettlementOutcome != executionapp.SettlementSucceeded {
					if err := persistCurrentIndexMetaTerminalIntent(ctx, tx, existing); err != nil {
						return indexProjectionError(err)
					}
				}
				if err := persistCurrentIndexTerminalNotification(
					ctx,
					tx,
					existing,
					projection.Frame.Result.ResultSummary,
				); err != nil {
					return indexProjectionError(err)
				}
				cursor, cursorErr := replayCursor(ctx, tx, record.EventID)
				if cursorErr != nil {
					return fmt.Errorf("load replayed index cursor: %w", cursorErr)
				}
				outcome = outputapp.ProjectionOutcome{Inserted: false, Cursor: cursor, CommittedSequence: record.Sequence}
				return nil
			case sameCanonicalCancellation(existing, record):
				if err := persistCurrentIndexMetaTerminalIntent(ctx, tx, existing); err != nil {
					return indexProjectionError(err)
				}
				if _, cursorErr := replayCursor(ctx, tx, record.EventID); cursorErr != nil {
					return fmt.Errorf("load materialized index cancellation cursor: %w", cursorErr)
				}
				cancellationWon = true
				return nil
			default:
				return outputapp.ErrIndexIngestOutputConflict
			}
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return indexProjectionError(err)
		}

		insertResult, err := insertOutputInbox(ctx, tx, record)
		if err != nil {
			return indexProjectionError(err)
		}
		if !insertResult.Inserted {
			existing, loadErr := loadExistingOutput(ctx, tx, record)
			if loadErr == nil {
				switch {
				case sameDurableOutput(existing, record):
					if record.SettlementOutcome != executionapp.SettlementSucceeded {
						if err := persistCurrentIndexMetaTerminalIntent(ctx, tx, existing); err != nil {
							return indexProjectionError(err)
						}
					}
					if err := persistCurrentIndexTerminalNotification(
						ctx,
						tx,
						existing,
						projection.Frame.Result.ResultSummary,
					); err != nil {
						return indexProjectionError(err)
					}
					cursor, cursorErr := replayCursor(ctx, tx, record.EventID)
					if cursorErr != nil {
						return cursorErr
					}
					outcome = outputapp.ProjectionOutcome{Inserted: false, Cursor: cursor, CommittedSequence: record.Sequence}
					return nil
				case sameCanonicalCancellation(existing, record):
					if err := persistCurrentIndexMetaTerminalIntent(ctx, tx, existing); err != nil {
						return indexProjectionError(err)
					}
					if _, cursorErr := replayCursor(ctx, tx, record.EventID); cursorErr != nil {
						return cursorErr
					}
					cancellationWon = true
					return nil
				default:
					return outputapp.ErrIndexIngestOutputConflict
				}
			}
			if errors.Is(loadErr, pgx.ErrNoRows) {
				if insertResult.CancellationRejected {
					if err := materializeCanonicalCancellation(ctx, tx, record, true, false); err != nil {
						return indexProjectionError(err)
					}
					if err := r.activity.projectTerminal(ctx, tx, objectids.ProjectIDFromInt64(projectID), currentIndexActivityCancellation(record)); err != nil {
						return err
					}
					cancellationWon = true
					return nil
				}
				if insertResult.DeadlineRejected {
					return outputapp.ErrOutputDeadlineExceeded
				}
				return runtimedomain.ErrStaleFence
			}
			return indexProjectionError(loadErr)
		}

		if err := insertIndexIngestProjection(ctx, tx, projection, record); err != nil {
			return err
		}
		// A FAILED or CANCELLED result (an error summary, or a run stopped after
		// it touched the store) also records the index terminal intent, as a
		// runtime-failure terminal would: in python mode that is what ends the
		// index_meta row; in registry mode the row is applied below and the
		// terminalizer finds it at rest.
		if record.SettlementOutcome != executionapp.SettlementSucceeded {
			if err := persistCurrentIndexMetaTerminalIntent(ctx, tx, record); err != nil {
				return indexProjectionError(err)
			}
		}
		// The registry (rust mode) is applied here, after the duplicate checks
		// above, so a redelivered frame never applies twice. resultSummary is
		// what the user is told: the worker's summary, or the failure the
		// registry recorded instead (see applyIndexRegistry).
		resultSummary, err := r.applyIndexRegistry(ctx, tx, record, projection.Frame.Result)
		if err != nil {
			return indexProjectionError(err)
		}
		cursor, err := appendReplayEvent(ctx, tx, record, replayEventIndexIngest, browserData)
		if err != nil {
			return err
		}
		message := "Indexing completed successfully."
		isError := false
		if resultSummary != (outputapp.IndexIngestSummary{}) {
			message = resultSummary.Message
			isError = resultSummary.Status == outputapp.IndexIngestStatusError
		}
		if err := r.activity.projectTerminal(ctx, tx, objectids.ProjectIDFromInt64(projectID), currentIndexActivityTerminal{
			ExecutionID: record.ExecutionID,
			Generation:  record.Generation,
			OccurredAt:  record.OccurredAt,
			Message:     message,
			IsError:     isError,
		}); err != nil {
			return err
		}
		if err := persistCurrentIndexTerminalNotification(ctx, tx, record, resultSummary); err != nil {
			return indexProjectionError(err)
		}
		if err := markOutputProjected(ctx, tx, record.EventID); err != nil {
			return err
		}
		outcome = outputapp.ProjectionOutcome{Inserted: true, Cursor: cursor, CommittedSequence: record.Sequence}
		return nil
	})
	if err != nil {
		return outputapp.ProjectionOutcome{}, err
	}
	if cancellationWon {
		return outputapp.ProjectionOutcome{}, outputapp.ErrOutputCancelled
	}
	return outcome, nil
}

func indexOutputRecord(frame outputapp.IndexIngestFrame) (outputRecord, int64, error) {
	resourceProjectID, err := parseProjectID(frame.ResourceProjectID)
	if err != nil {
		return outputRecord{}, 0, outputapp.ErrInvalidIndexIngestOutput
	}
	projectionProjectID, err := parseProjectID(frame.ProjectionProjectID)
	if err != nil {
		return outputRecord{}, 0, outputapp.ErrInvalidIndexIngestOutput
	}
	return frameOutputRecord(
		frame.EventID, frame.LogicalOutputID, frame.StreamID, frame.TenantID,
		objectids.ProjectIDFromInt64(resourceProjectID), objectids.ProjectIDFromInt64(projectionProjectID), frame.Sequence,
		frame.ClaimHandoffWatermark, frame.OccurredAt, frame.Fence,
		payloadTypeIndexIngestResult, frame.PayloadDigest, frame.EncodedResult,
		frame.Settlement, frame.EncodedSettlement,
	), projectionProjectID, nil
}

func insertIndexIngestProjection(ctx context.Context, tx sqlExecutor, projection outputapp.IndexIngestProjection, record outputRecord) error {
	artifact := projection.VerifiedArtifact
	result := projection.Frame.Result
	if result.ResultSummary != (outputapp.IndexIngestSummary{}) {
		return insertIndexIngestSummaryProjection(ctx, tx, result, record)
	}
	var logicalOutputID string
	err := tx.QueryRow(ctx, `
INSERT INTO elitea_runtime.index_ingest_results (
    logical_output_id, execution_id, generation, input_bundle_id,
    input_bundle_digest, artifact_id, artifact_immutable_version,
    artifact_storage_record_id
)
SELECT $1, $2, $3, b.input_bundle_id, b.manifest_digest,
       a.artifact_id, a.immutable_version, a.storage_record_id
FROM elitea_runtime.input_bundles AS b
JOIN elitea_runtime.index_result_artifacts AS a
  ON a.artifact_id = $6
 AND a.immutable_version = $7
WHERE b.input_bundle_id = $4
  AND b.manifest_digest = $5
  AND a.execution_id = $2
  AND a.generation = $3
  AND a.resource_project_id = $8
  AND a.media_type = $9
  AND a.byte_length = $10
  AND a.digest = $11
  AND a.classification = $12
  AND a.storage_record_id = $13
  AND a.bytes_verified_at = $14
RETURNING logical_output_id`,
		record.LogicalOutputID,
		record.ExecutionID,
		int64(record.Generation),
		result.InputBundleID,
		result.InputBundleDigest[:],
		artifact.Reference.ArtifactID,
		artifact.Reference.ImmutableVersion,
		record.ResourceProjectID,
		artifact.Reference.MediaType,
		int64(artifact.Reference.ByteLength),
		artifact.Reference.Digest[:],
		artifact.Reference.Classification,
		artifact.StorageRecordID,
		artifact.VerifiedAt.UTC(),
	).Scan(&logicalOutputID)
	if errors.Is(err, pgx.ErrNoRows) {
		return outputapp.ErrIndexIngestArtifactUnavailable
	}
	if err != nil {
		return fmt.Errorf("insert index ingest projection: %w", err)
	}
	if logicalOutputID != record.LogicalOutputID {
		return outputapp.ErrIndexIngestOutputConflict
	}
	return nil
}

func insertIndexIngestSummaryProjection(ctx context.Context, tx sqlExecutor, result outputapp.IndexIngestResult, record outputRecord) error {
	var logicalOutputID string
	err := tx.QueryRow(ctx, `
INSERT INTO elitea_runtime.index_ingest_results (
    logical_output_id, execution_id, generation, input_bundle_id,
    input_bundle_digest, completion_status, completion_message
)
SELECT $1, $2, $3, b.input_bundle_id, b.manifest_digest, $6, $7
FROM elitea_runtime.input_bundles AS b
WHERE b.input_bundle_id = $4
  AND b.manifest_digest = $5
RETURNING logical_output_id`,
		record.LogicalOutputID,
		record.ExecutionID,
		int64(record.Generation),
		result.InputBundleID,
		result.InputBundleDigest[:],
		string(result.ResultSummary.Status),
		result.ResultSummary.Message,
	).Scan(&logicalOutputID)
	if errors.Is(err, pgx.ErrNoRows) {
		return outputapp.ErrIndexIngestBindingMismatch
	}
	if err != nil {
		return fmt.Errorf("insert index ingest summary projection: %w", err)
	}
	if logicalOutputID != record.LogicalOutputID {
		return outputapp.ErrIndexIngestOutputConflict
	}
	return nil
}

func persistCurrentIndexTerminalNotification(
	ctx context.Context,
	tx sqlExecutor,
	record outputRecord,
	summary outputapp.IndexIngestSummary,
) error {
	if ctx == nil || tx == nil {
		return outputapp.ErrInvalidIndexIngestOutput
	}
	if summary == (outputapp.IndexIngestSummary{}) {
		return nil
	}
	if err := summary.Validate(); err != nil ||
		record.ExecutionID == "" ||
		record.Generation == 0 ||
		record.Generation > math.MaxInt64 {
		return outputapp.ErrInvalidIndexIngestOutput
	}
	errorMessage := ""
	if summary.Status == outputapp.IndexIngestStatusError {
		errorMessage = summary.Message
	}
	// The documents THIS run reports: the typed count when the run is a Rust
	// run (the same number the registry stores as the run's
	// indexed_documents), the SDK's sentence count otherwise. The index's
	// totals are the registry list's, not the notification's.
	indexed := summary.Indexed
	if summary.HasTypedResult() {
		indexed = summary.IndexedDocuments
	}
	notifications, ok := tx.(currentIndexTerminalNotificationQueries)
	if !ok {
		return errors.New("current index terminal notification database is unavailable")
	}
	rows, err := notifications.InsertCurrentIndexTerminalNotification(
		ctx,
		sqlcgen.InsertCurrentIndexTerminalNotificationParams{
			NotificationUuid: currentIndexTerminalNotificationUUID(
				record.LogicalOutputID,
			),
			ErrorMessage:     errorMessage,
			Indexed:          int64(indexed),
			Updated:          int64(summary.Updated),
			TerminalState:    string(summary.TerminalState),
			CompletionStatus: string(summary.Status),
			ReindexPresent:   summary.ReindexPresent,
			Reindex:          summary.Reindex,
			ExecutionID:      record.ExecutionID,
			Generation:       int64(record.Generation),
		},
	)
	if err != nil {
		return fmt.Errorf("persist current index terminal notification: %w", err)
	}
	if rows < 0 || rows > 1 {
		return errors.New("current index terminal notification returned invalid row count")
	}
	return nil
}

func currentIndexTerminalNotificationUUID(logicalOutputID string) string {
	return scheduleFailureUUID(
		"index.ingest.terminal.notification.v1:" + logicalOutputID,
	)
}

// indexReplayCounts is the typed run summary the browser shows the moment a
// run finishes (#2041), so the index view needs no reload and no History visit
// to say what happened. Every field is absent unless the worker stated it: the
// Python SDK path carries none of them, and its replay frame stays
// {status, message} byte for byte. Counts are the worker's own words, never
// parsed from the message. Duration is the client's: it saw the run start.
type indexReplayCounts struct {
	IndexedDocuments uint64          `json:"indexed_documents,omitempty"`
	IndexedChunks    uint64          `json:"indexed_chunks,omitempty"`
	FailedChunks     uint64          `json:"failed_chunks,omitempty"`
	UnchangedDocs    *uint64         `json:"unchanged_documents,omitempty"`
	TotalDocuments   *uint64         `json:"total_documents,omitempty"`
	Skipped          json.RawMessage `json:"skipped,omitempty"`
}

type indexReplaySummaryBody struct {
	Status  outputapp.IndexIngestStatus `json:"status"`
	Message string                      `json:"message"`
	indexReplayCounts
}

func indexReplaySummary(summary outputapp.IndexIngestSummary) indexReplaySummaryBody {
	body := indexReplaySummaryBody{Status: summary.Status, Message: summary.Message}
	body.IndexedDocuments = summary.IndexedDocuments
	body.IndexedChunks = summary.IndexedChunks
	body.FailedChunks = summary.FailedChunks
	// A skip breakdown that is not valid JSON is left out: the rest of the
	// summary must still reach the browser, which would otherwise get no
	// terminal frame at all.
	if summary.SkippedJSON != "" && json.Valid([]byte(summary.SkippedJSON)) {
		body.Skipped = json.RawMessage(summary.SkippedJSON)
	}
	if summary.UnchangedPresent {
		unchanged := summary.UnchangedDocuments
		body.UnchangedDocs = &unchanged
	}
	if summary.TotalsPresent {
		documents := summary.TotalDocuments
		body.TotalDocuments = &documents
	}
	return body
}

func indexReplayData(result outputapp.IndexIngestResult) ([]byte, error) {
	var value any
	if result.ResultSummary != (outputapp.IndexIngestSummary{}) {
		value = indexReplaySummary(result.ResultSummary)
	} else {
		artifact := result.ResultArtifact
		value = struct {
			ArtifactID       string `json:"artifact_id"`
			ImmutableVersion string `json:"immutable_version"`
			MediaType        string `json:"media_type"`
			ByteLength       uint64 `json:"byte_length"`
			Digest           string `json:"digest"`
			Classification   string `json:"classification"`
		}{
			ArtifactID:       artifact.ArtifactID,
			ImmutableVersion: artifact.ImmutableVersion,
			MediaType:        artifact.MediaType,
			ByteLength:       artifact.ByteLength,
			Digest:           artifact.Digest.String(),
			Classification:   artifact.Classification,
		}
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode safe index replay event: %w", err)
	}
	if len(data) == 0 || len(data) > outputapp.MaxIndexIngestResultBytes {
		return nil, outputapp.ErrInvalidIndexIngestOutput
	}
	return data, nil
}

func indexProjectionError(err error) error {
	if errors.Is(err, outputapp.ErrValidationOutputConflict) {
		return outputapp.ErrIndexIngestOutputConflict
	}
	return err
}

var _ outputapp.IndexIngestBindingRepository = (*IndexIngestResultsRepository)(nil)
var _ outputapp.ArtifactVerifier = (*IndexIngestResultsRepository)(nil)
var _ outputapp.IndexIngestProjector = (*IndexIngestResultsRepository)(nil)
