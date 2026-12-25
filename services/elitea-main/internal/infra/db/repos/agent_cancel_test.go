package repos

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/jackc/pgx/v5"
)

type currentAgentCancelExecutorStub struct {
	*scriptedExecutor
	cancelRow     sqlcgen.CancelCurrentAgentExecutionRow
	cancelErr     error
	cancelParams  sqlcgen.CancelCurrentAgentExecutionParams
	projection    sqlcgen.ProjectCurrentAgentStopRow
	projectionErr error
	projectParams sqlcgen.ProjectCurrentAgentStopParams
	replay        bool
	replayErr     error
	replayParams  sqlcgen.IsCurrentAgentCancellationReplayParams
}

func (stub *currentAgentCancelExecutorStub) CancelCurrentAgentExecution(
	_ context.Context,
	params sqlcgen.CancelCurrentAgentExecutionParams,
) (sqlcgen.CancelCurrentAgentExecutionRow, error) {
	stub.cancelParams = params
	return stub.cancelRow, stub.cancelErr
}

func (stub *currentAgentCancelExecutorStub) ProjectCurrentAgentStop(
	_ context.Context,
	params sqlcgen.ProjectCurrentAgentStopParams,
) (sqlcgen.ProjectCurrentAgentStopRow, error) {
	stub.projectParams = params
	return stub.projection, stub.projectionErr
}

func (stub *currentAgentCancelExecutorStub) IsCurrentAgentCancellationReplay(
	_ context.Context,
	params sqlcgen.IsCurrentAgentCancellationReplayParams,
) (bool, error) {
	stub.replayParams = params
	return stub.replay, stub.replayErr
}

type currentAgentCancelProjectStoreStub struct {
	executor  *currentAgentCancelExecutorStub
	projectID objectids.ProjectID
	options   pgx.TxOptions
}

func (stub *currentAgentCancelProjectStoreStub) WithinProjectTx(ctx context.Context, projectID objectids.ProjectID, options pgx.TxOptions, fn func(sqlExecutor) error) error {
	stub.projectID = projectID
	stub.options = options
	return fn(stub.executor)
}

func TestCurrentAgentCancelRepositoryProjectsRetainedSalvagedAndDeletedResponses(t *testing.T) {
	questionID := objectids.PG(objectids.MessageIDFromTestNumber(41))
	request := agentexecutionapp.CurrentAgentCancelRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(2), ActorUserID: objectids.UserIDFromTestNumber(7),
		ResponseMessageID: "10000000-0000-4000-8000-000000000031",
	}
	for name, projection := range map[string]sqlcgen.ProjectCurrentAgentStopRow{
		"retained": {Retained: true},
		"salvaged": {Retained: true, Salvaged: true},
		"deleted":  {Deleted: true, QuestionDeleted: true},
	} {
		t.Run(name, func(t *testing.T) {
			executor := &currentAgentCancelExecutorStub{
				// The turn's conversation, then the legal hold probe (#1507): no
				// hold table, so the stop is not kept for a hold; then no ledger
				// row: the stop still asks.
				scriptedExecutor: &scriptedExecutor{rowResults: []scriptedRow{{values: []any{objectids.ConversationIDFromTestNumber(9)}}, {values: []any{false}}, {err: pgx.ErrNoRows}}},
				cancelRow: sqlcgen.CancelCurrentAgentExecutionRow{
					ResponseMessageGroupID: objectids.PG(objectids.MessageIDFromTestNumber(51)),
					QuestionMessageGroupID: questionID,
					ExecutionID:            "execution-1", Generation: 1,
					ClientExecutionGeneration: "20000000-0000-4000-8000-000000000031",
				},
				projection: projection,
			}
			projects := &currentAgentCancelProjectStoreStub{executor: executor}
			repository, err := newCurrentAgentCancelRepository(projects)
			if err != nil {
				t.Fatal(err)
			}
			outcome, err := repository.CancelCurrentAgent(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			if outcome.Deleted != projection.Deleted || outcome.Salvaged != projection.Salvaged || outcome.Replay {
				t.Fatalf("outcome=%+v projection=%+v", outcome, projection)
			}
			// The turn's conversation (its steering), the legal hold probe, then
			// the response's cards.
			if calls := executor.rowCalls; len(calls) != 3 || !strings.Contains(calls[2].sql, "execution_interrupt_responses") {
				t.Fatalf("stop did not close interrupt cards in its transaction: %+v", calls)
			}
			if projects.projectID != objectids.ProjectIDFromTestNumber(2) || projects.options.AccessMode != pgx.ReadWrite ||
				executor.cancelParams.ProjectID != objectids.ProjectIDFromTestNumber(2) || executor.cancelParams.ActorUserID != objectids.PG(objectids.UserIDFromTestNumber(7)) ||
				executor.projectParams.ResponseMessageGroupID != objectids.PG(objectids.MessageIDFromTestNumber(51)) ||
				executor.projectParams.QuestionMessageGroupID != objectids.PG(objectids.MessageIDFromTestNumber(41)) ||
				executor.projectParams.ExecutionID != "execution-1" ||
				executor.projectParams.ExecutionGeneration != "20000000-0000-4000-8000-000000000031" {
				t.Fatalf("project=%s options=%+v cancel=%+v projection=%+v", projects.projectID, projects.options, executor.cancelParams, executor.projectParams)
			}
			// A deleted turn discards its steering in the turn's conversation.
			var discards []queryCall
			for _, call := range executor.execCalls {
				if strings.Contains(call.sql, "steering") {
					discards = append(discards, call)
				}
			}
			if projection.Deleted {
				if len(discards) != 3 || discards[0].args[0] != objectids.ConversationIDFromTestNumber(9) {
					t.Fatalf("discard calls=%+v, want 3 in conversation 9", discards)
				}
			} else if len(discards) != 0 {
				t.Fatalf("discard calls=%+v, want none", discards)
			}
		})
	}
}

func TestCurrentAgentCancelRepositoryReplaysOnlyCancelledExecution(t *testing.T) {
	request := agentexecutionapp.CurrentAgentCancelRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(2), ActorUserID: objectids.UserIDFromTestNumber(7),
		ResponseMessageID: "10000000-0000-4000-8000-000000000032",
	}
	for _, test := range []struct {
		name    string
		replay  bool
		wantErr error
	}{
		{name: "cancelled replay", replay: true},
		{name: "terminal or unauthorized target", wantErr: agentexecutionapp.ErrCurrentAgentCancelNotAllowed},
	} {
		t.Run(test.name, func(t *testing.T) {
			executor := &currentAgentCancelExecutorStub{
				scriptedExecutor: &scriptedExecutor{},
				cancelErr:        pgx.ErrNoRows,
				replay:           test.replay,
			}
			repository, err := newCurrentAgentCancelRepository(
				&currentAgentCancelProjectStoreStub{executor: executor},
			)
			if err != nil {
				t.Fatal(err)
			}
			outcome, err := repository.CancelCurrentAgent(t.Context(), request)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("error=%v want=%v", err, test.wantErr)
			}
			if test.wantErr == nil && !outcome.Replay {
				t.Fatalf("outcome=%+v", outcome)
			}
			if executor.replayParams.ResponseMessageID != request.ResponseMessageID ||
				executor.replayParams.ProjectID != objectids.ProjectIDFromTestNumber(2) || executor.replayParams.ActorUserID != objectids.PG(objectids.UserIDFromTestNumber(7)) {
				t.Fatalf("replay params=%+v", executor.replayParams)
			}
		})
	}
}

func TestCurrentAgentCancelRepositoryRollsBackIncompleteProjection(t *testing.T) {
	questionID := objectids.PG(objectids.MessageIDFromTestNumber(41))
	executor := &currentAgentCancelExecutorStub{
		scriptedExecutor: &scriptedExecutor{},
		cancelRow: sqlcgen.CancelCurrentAgentExecutionRow{
			ResponseMessageGroupID: objectids.PG(objectids.MessageIDFromTestNumber(51)), QuestionMessageGroupID: questionID,
			ExecutionID: "execution-1", Generation: 1,
			ClientExecutionGeneration: "20000000-0000-4000-8000-000000000033",
		},
	}
	repository, err := newCurrentAgentCancelRepository(
		&currentAgentCancelProjectStoreStub{executor: executor},
	)
	if err != nil {
		t.Fatal(err)
	}
	_, err = repository.CancelCurrentAgent(t.Context(), agentexecutionapp.CurrentAgentCancelRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(2), ActorUserID: objectids.UserIDFromTestNumber(7),
		ResponseMessageID: "10000000-0000-4000-8000-000000000033",
	})
	if err == nil {
		t.Fatal("expected incomplete projection error")
	}
}

// Two stops of an empty turn sent together: the second one's target CTE took
// its snapshot before the first committed, so it still sees the answer, waits
// on the job row and then matches `desired_state = 'CANCELLED'`; by the time
// its projection runs the first stop has deleted both rows, so every flag is
// false. That is the same caller's repeated stop the contract answers 204, not
// a projection that "did not settle" (502). A projection that finds nothing
// for a caller the replay check does not admit is still an error.
func TestCurrentAgentCancelRepositoryTreatsAVanishedProjectionAsReplay(t *testing.T) {
	questionID := objectids.PG(objectids.MessageIDFromTestNumber(41))
	request := agentexecutionapp.CurrentAgentCancelRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(2), ActorUserID: objectids.UserIDFromTestNumber(7),
		ResponseMessageID: "10000000-0000-4000-8000-000000000034",
	}
	for _, test := range []struct {
		name    string
		replay  bool
		wantErr bool
	}{
		{name: "concurrent repeated stop", replay: true},
		{name: "not a replay", replay: false, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			executor := &currentAgentCancelExecutorStub{
				scriptedExecutor: &scriptedExecutor{rowResults: []scriptedRow{{err: pgx.ErrNoRows}}},
				cancelRow: sqlcgen.CancelCurrentAgentExecutionRow{
					ResponseMessageGroupID: objectids.PG(objectids.MessageIDFromTestNumber(51)), QuestionMessageGroupID: questionID,
					ExecutionID: "execution-1", Generation: 1,
					ClientExecutionGeneration: "20000000-0000-4000-8000-000000000034",
				},
				replay: test.replay,
			}
			repository, err := newCurrentAgentCancelRepository(
				&currentAgentCancelProjectStoreStub{executor: executor},
			)
			if err != nil {
				t.Fatal(err)
			}
			outcome, err := repository.CancelCurrentAgent(t.Context(), request)
			if test.wantErr {
				if err == nil {
					t.Fatalf("outcome=%+v, want an error", outcome)
				}
				return
			}
			if err != nil || !outcome.Replay || outcome.Deleted || outcome.Salvaged {
				t.Fatalf("outcome=%+v err=%v, want a replay", outcome, err)
			}
			if executor.replayParams.ResponseMessageID != request.ResponseMessageID ||
				executor.replayParams.ProjectID != objectids.ProjectIDFromTestNumber(2) || executor.replayParams.ActorUserID != objectids.PG(objectids.UserIDFromTestNumber(7)) {
				t.Fatalf("replay params=%+v", executor.replayParams)
			}
		})
	}
}

// A stop never fails because the legal hold cannot be read (#1507): the
// lookup runs under a savepoint that is rolled back, and the turn is kept
// (KeepHeld), the safe direction.
func TestCurrentAgentCancelKeepsTheTurnWhenTheHoldLookupFails(t *testing.T) {
	questionID := objectids.PG(objectids.MessageIDFromTestNumber(41))
	executor := &currentAgentCancelExecutorStub{
		// The turn's conversation, then a failed legal hold probe, then no
		// interrupt ledger row.
		scriptedExecutor: &scriptedExecutor{rowResults: []scriptedRow{
			{values: []any{objectids.ConversationIDFromTestNumber(9)}}, {err: errors.New("simulated hold lookup failure")}, {err: pgx.ErrNoRows},
		}},
		cancelRow: sqlcgen.CancelCurrentAgentExecutionRow{
			ResponseMessageGroupID: objectids.PG(objectids.MessageIDFromTestNumber(51)), QuestionMessageGroupID: questionID,
			ExecutionID: "execution-1", Generation: 1,
			ClientExecutionGeneration: "20000000-0000-4000-8000-000000000035",
		},
		projection: sqlcgen.ProjectCurrentAgentStopRow{Retained: true},
	}
	repository, err := newCurrentAgentCancelRepository(&currentAgentCancelProjectStoreStub{executor: executor})
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := repository.CancelCurrentAgent(t.Context(), agentexecutionapp.CurrentAgentCancelRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(2), ActorUserID: objectids.UserIDFromTestNumber(7),
		ResponseMessageID: "10000000-0000-4000-8000-000000000035",
	})
	if err != nil || outcome.Deleted {
		t.Fatalf("outcome=%+v err=%v", outcome, err)
	}
	if !executor.projectParams.KeepHeld {
		t.Fatal("a failed hold lookup did not keep the turn")
	}
	var savepoint, rolledBack bool
	for _, call := range executor.execCalls {
		savepoint = savepoint || call.sql == "SAVEPOINT stop_legal_hold_lookup"
		rolledBack = rolledBack || call.sql == "ROLLBACK TO SAVEPOINT stop_legal_hold_lookup"
	}
	if !savepoint || !rolledBack {
		t.Fatalf("the failed lookup was not isolated by a savepoint: %+v", executor.execCalls)
	}
}
