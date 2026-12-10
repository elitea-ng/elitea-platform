package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runcaps"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The typed outcome of a run Main cancelled at a run cap (ADR-0041 decision
// 3): "Reaching a cap ends the run with cap_reached and the cap's name. The
// run is not silently truncated."
//
// The durable outcome stays CANCELLED: the worker's signed cancellation and
// Main's canonical one are both CANCELLED, and settlement must not change.
// What changes is the PRESENTATION, the same split runtime_failure.go makes
// for RESOURCE_EXHAUSTED: when the cancelled job carries cancel_reason
// cap_reached (shared 0201), the replay event the browser reads says
// CAP_REACHED with the cap's name, and the agent's response is marked as an
// error with the same code and text instead of a quiet stop.
//
// Main cancels at two caps: the whole-run wall cap and the spend cap
// (execution_jobs.cancel_cap, shared 0212; NULL on a row written before
// 0212 is the wall cap). A run the WORKER stopped at a cap is a runtime
// failure that Main's output plane already maps to CAP_REACHED; its cap is
// written by presentWorkerCapReached.
const (
	CapReachedCode    = runcaps.Code
	CapMaxWallSeconds = runcaps.MaxWallSeconds
)

// capReachedBrowserData is the replay event of a run stopped at cap. It
// carries the cap_reached blocked notice (ADR-0058 E6.1b), whose `reported`
// reads the security_signals section on the projection's transaction. The
// read never fails the projection (securityNoticeSettingsTx).
func capReachedBrowserData(ctx context.Context, tx sqlExecutor, cap string) ([]byte, error) {
	settings := securityNoticeSettingsTx(ctx, tx)
	return json.Marshal(outputapp.NewFailureBrowserData(CapReachedCode, cap, runcaps.Message(cap), false, settings.Reported))
}

// securityNoticeSavepoint bounds the notice settings read.
const securityNoticeSavepoint = "security_notice_settings"

// securityNoticeSettingsTx reads the blocked notice settings on tx inside a
// savepoint, and answers the defaults when they cannot be read: a database
// without centry.platform_config (a runtime-only test database), a role
// that cannot read it, any query error. A failed read is rolled back to the
// savepoint, so it never aborts the projection's transaction, and a run
// stopped at its cap always gets its outcome; the notice then says
// `reported` as the default sign-in text does.
func securityNoticeSettingsTx(ctx context.Context, tx sqlExecutor) platformconfig.SecurityNoticeSettings {
	if _, err := tx.Exec(ctx, "SAVEPOINT "+securityNoticeSavepoint); err != nil {
		return platformconfig.DefaultSecurityNoticeSettings()
	}
	settings, err := loadSecurityNoticeSettingsTx(ctx, tx)
	if err != nil {
		if _, rollbackErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT "+securityNoticeSavepoint); rollbackErr != nil {
			slog.Default().WarnContext(ctx, "blocked notice settings: the savepoint could not be rolled back", "error", rollbackErr)
		}
		slog.Default().WarnContext(ctx, "blocked notice settings could not be read; the defaults apply", "error", err)
		return platformconfig.DefaultSecurityNoticeSettings()
	}
	if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT "+securityNoticeSavepoint); err != nil {
		slog.Default().WarnContext(ctx, "blocked notice settings: the savepoint could not be released", "error", err)
	}
	return settings
}

// loadSecurityNoticeSettingsTx reads the blocked notice settings on tx.
func loadSecurityNoticeSettingsTx(ctx context.Context, tx sqlExecutor) (platformconfig.SecurityNoticeSettings, error) {
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('centry.platform_config') IS NOT NULL`).Scan(&present); err != nil {
		return platformconfig.SecurityNoticeSettings{}, fmt.Errorf("read the security_signals section: %w", err)
	}
	if !present {
		return platformconfig.DefaultSecurityNoticeSettings(), nil
	}
	values, err := platformconfig.LoadVia(ctx,
		func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
			return tx.Query(ctx, sql, args...)
		}, platformconfig.SectionSecuritySignals)
	if err != nil {
		return platformconfig.SecurityNoticeSettings{}, fmt.Errorf("read the security_signals section: %w", err)
	}
	return platformconfig.SecurityNoticeSettingsFromValues(values), nil
}

// cancelledAtCap answers the cap Main cancelled this job generation at, or
// "" when Main did not cancel it at a cap. A database before 0212 has no
// cancel_cap column, and only the wall cap.
func cancelledAtCap(ctx context.Context, tx sqlExecutor, executionID string, generation uint64) (string, error) {
	var reason, cap *string
	err := tx.QueryRow(ctx, `
SELECT cancel_reason, to_jsonb(j)->>'cancel_cap' FROM elitea_runtime.execution_jobs AS j
WHERE execution_id = $1 AND generation = $2`, executionID, int64(generation)).Scan(&reason, &cap)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the run's cancel reason: %w", err)
	}
	if reason == nil || *reason != CapReasonWallCap {
		return "", nil
	}
	if cap == nil || !runcaps.Valid(*cap) {
		return CapMaxWallSeconds, nil
	}
	return *cap, nil
}

// presentCapReachedAgentResponse marks the agent response of a run stopped
// at cap: streaming ends, and the response is an error with the cap's code,
// name and text. A run with no response group left (an ad hoc run whose
// group a Stop removed, or a non-agent run) updates nothing.
func presentCapReachedAgentResponse(ctx context.Context, tx sqlExecutor, record outputRecord, cap string) error {
	schema, err := currentProjectSchema(record.ProjectionProjectID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s AS message_group
SET is_streaming = FALSE,
    meta = message_group.meta || jsonb_build_object(
        'is_error', TRUE,
        'error', $3::text,
        'error_code', $4::text,
        'cap', $5::text
    ),
    updated_at = (clock_timestamp() AT TIME ZONE 'UTC')
FROM elitea_runtime.agent_execution_jobs AS agent,
     %s AS conversation
WHERE agent.execution_id = $1
  AND agent.generation = $2
  AND message_group.uuid::text = agent.client_message_id
  AND conversation.id = message_group.conversation_id
  AND conversation.uuid::text = agent.client_stream_id
  AND message_group.task_id = agent.execution_id
  AND message_group.meta->>'execution_generation' =
      agent.client_execution_generation`,
		schema+".chat_message_group",
		schema+".chat_conversations",
	), record.ExecutionID, int64(record.Generation), runcaps.Message(cap), CapReachedCode, cap); err != nil {
		return fmt.Errorf("mark the agent response stopped at the run cap: %w", err)
	}
	return nil
}

// presentWorkerCapReached writes the cap's name on the agent response of a
// run the worker stopped at a cap (a runtime failure Main mapped to
// CAP_REACHED; persistCurrentAgentRuntimeTerminal wrote the code and text),
// and offers the stop's resource.cap_reached signal (ADR-0058 E3.7a) to the
// safety signal hook in the same transaction. The projection runs once per
// output event (markOutputProjected), and the signal's event id is made
// from the execution, the generation and the cap, so a replayed frame adds
// no second signal.
func presentWorkerCapReached(ctx context.Context, tx sqlExecutor, record outputRecord, cap string) error {
	if !runcaps.Valid(cap) {
		return nil
	}
	if err := presentCapReachedAgentResponse(ctx, tx, record, cap); err != nil {
		return err
	}
	signalTx, err := approvalTx(tx)
	if err != nil {
		// Never fail the stop for its signal, but never lose it silently:
		// the projection always passes its transaction, so this is a
		// wiring bug to see in the logs.
		if safety.SignalHookInstalled() {
			slog.ErrorContext(ctx, "cap stop signal dropped: the projection has no transaction; the stop is unaffected",
				"execution_id", record.ExecutionID, "cap", cap, "error", err)
		}
		return nil
	}
	safety.RunCapStopHook(ctx, signalTx, safety.CapStop{
		Source: safety.CapStopWorker, ProjectID: record.ResourceProjectID, ExecutionID: record.ExecutionID,
		Generation: record.Generation, Cap: cap,
	})
	return nil
}
