package repos

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacehandoff"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacestore"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
)

// A new turn stops the idle compaction of its agent. A progress frame or the
// final frame of that compaction holds the job and then writes the check.
func TestANewTurnAndAFrameOfTheIdleCompactionThatOverlapBothFinish(t *testing.T) {
	frames := map[string]func(*testing.T, sqlExecutor, string) error{
		"progress": func(t *testing.T, tx sqlExecutor, execution string) error {
			_, err := tx.Exec(t.Context(), `UPDATE elitea_runtime.agent_idle_compactions
SET result_context = '{}'::jsonb WHERE idle_execution_id = $1 AND state IN ('ADMITTED', 'DONE')`, execution)
			return err
		},
		"final": func(t *testing.T, tx sqlExecutor, execution string) error {
			return settleIdleCompactionRun(t.Context(), tx, execution, "")
		},
	}
	for name, write := range frames {
		t.Run(name, func(t *testing.T) {
			h := newIdleHarness(t)
			source := h.settledAnswer(h.newResponse(), h.agent)
			if !h.arm(source) {
				t.Fatal("not armed")
			}
			h.makeDue(source)
			if created, err := h.admitter.Sweep(t.Context()); err != nil || created != 1 {
				t.Fatalf("sweep: %d %v", created, err)
			}
			var execution string
			if err := h.pool.QueryRow(t.Context(), `SELECT idle_execution_id FROM elitea_runtime.agent_idle_compactions
WHERE source_execution_id = $1`, source).Scan(&execution); err != nil {
				t.Fatal(err)
			}
			overlap := &terminalHarness{wakeHarness: h.wakeHarness}
			overlap.overlap("elitea_runtime.agent_idle_compactions", func() error {
				return pgx.BeginFunc(t.Context(), h.pool, func(tx pgx.Tx) error {
					return cancelParticipantIdleCompactions(t.Context(), pgxExecutor{queryer: tx}, objectids.ProjectIDFromTestNumber(1), h.conversation, h.agent)
				})
			}, func() error {
				return pgx.BeginFunc(t.Context(), h.pool, func(tx pgx.Tx) error {
					// The authority check of a frame locks the job this way.
					if _, err := tx.Exec(t.Context(), `SELECT 1 FROM elitea_runtime.execution_jobs
WHERE execution_id = $1 FOR NO KEY UPDATE`, execution); err != nil {
						return err
					}
					return write(t, pgxExecutor{queryer: tx}, execution)
				})
			})
			if got := h.checkState(source); got != "CANCELLED:superseded_by_agent_turn" {
				t.Fatalf("check = %q", got)
			}
			assertPostgresCount(t, t.Context(), h.pool, 1, `SELECT count(*) FROM elitea_runtime.execution_jobs
WHERE execution_id = $1 AND desired_state = 'CANCELLED'`, execution)
		})
	}
}

// The worker claims a cloud turn while its answer is deleted or ends.
func TestACloudTurnsClaimAndAWriterOfItsAnswerThatOverlapBothFinish(t *testing.T) {
	writers := map[string]func(*terminalHarness) error{
		"delete": answerDeletes["all messages"],
		"error frame": func(h *terminalHarness) error {
			_, err := h.projectFailure(h.failure())
			return err
		},
	}
	for name, write := range writers {
		t.Run(name, func(t *testing.T) {
			h := newTerminalHarness(t)
			h.raise(h.response, "fanout-interrupt-card-v1.json")
			closeOpen(t, h.interruptHarness, h.response, domain.StateCancelled, domain.Closer{ActorUserID: interruptOwner})
			harness := newHandoffHarness(t, h.pool)
			thread := workspacehandoff.Thread{ProjectID: objectids.ProjectIDFromTestNumber(1), ConversationUUID: h.conversation}
			h.exec(`UPDATE p_00000000000000000000000000000001.chat_conversations SET source = 'local_work' WHERE id = $1`, h.conversationID)
			began, err := harness.service.Begin(t.Context(), beginRequest(thread, interruptOwner))
			if err != nil {
				t.Fatal(err)
			}
			idle, err := harness.service.Complete(t.Context(), workspacehandoff.CompleteRequest{
				ProjectID: objectids.ProjectIDFromTestNumber(1), HandoffID: began.Handoff.HandoffID, ActorUserID: interruptOwner, Epoch: began.Handoff.Epoch,
				HandoffRef: workspacestore.RefHandoff1,
				SHA:        harness.publishSnapshot(t, thread, interruptOwner, began.Handoff.Epoch, "claim"),
			})
			if err != nil {
				t.Fatal(err)
			}
			h.overlap("p_00000000000000000000000000000001.chat_conversations", func() error {
				_, _, err := harness.service.StartCloudTurn(t.Context(), thread, idle.Epoch, h.execution, h.response)
				return err
			}, func() error { return write(h) })
			view, err := harness.service.State(t.Context(), thread)
			if err != nil || view.Handoff.State != workspacestore.StateCloudRunning {
				t.Fatalf("hand-off = %+v, %v", view, err)
			}
		})
	}
}
