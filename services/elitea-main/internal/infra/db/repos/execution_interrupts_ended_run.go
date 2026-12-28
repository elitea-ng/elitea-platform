package repos

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
)

// endedRunClaim names the closer of the cards of a run that an upgrade ended.
// The audit table keeps it as text; it is not a claim of the claim table.
const endedRunClaim = "platform-upgrade"

// CloseWaitsOfEndedRun ends what a response still waits for when its run is
// ended by the platform and not by a person: the open cards and their wakes and
// external waits, the park marker, and the approvals that had no decision. It is
// the close path of a stop (cancelOpenInterruptCards) on the caller's
// transaction, with a system closer, so the ledger and the audit show the
// reason "run_ended". The GUID switch calls it for every run it ends.
func CloseWaitsOfEndedRun(ctx context.Context, tx pgx.Tx, rootResponseID string) error {
	executor := pgxExecutor{queryer: tx}
	var projectID objectids.ProjectID
	err := tx.QueryRow(ctx, `SELECT project_id FROM elitea_runtime.execution_interrupt_responses
WHERE root_response_id = $1::uuid`, rootResponseID).Scan(&projectID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// A response with an approval and no card (the root pause).
	case err != nil:
		return fmt.Errorf("read the project of the response: %w", err)
	default:
		// The resolved frame reads the conversation's readers from the tables
		// of the project, so its search path is installed for this write.
		if err := withProjectSearchPath(ctx, executor, projectID, func() error {
			_, _, closeErr := closeOpenExecutionInterrupts(ctx, executor, rootResponseID, domain.StateCancelled,
				domain.Closer{ClaimID: endedRunClaim})
			return closeErr
		}); err != nil {
			return fmt.Errorf("close the cards of an ended run: %w", err)
		}
	}
	return closeApprovalPauses(ctx, executor, rootResponseID, ApprovalOutcomeCancelled, objectids.UserID{}, approvalRunEndedReason)
}
