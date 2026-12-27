package repos

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runcaps"
)

// mainCancel is why Main cancelled an agent job generation, read once from
// execution_jobs.cancel_reason (and cancel_cap): at a run cap
// (cap_reached_presentation.go), for an approval outcome
// (approval_unattended.go), for a suspension (suspended_presentation.go) or
// for the switch to GUIDs (upgrade_presentation.go).
// The zero value is a cancel with no typed reason (a person's Stop, an
// admin cancel, a retirement), which shows as a plain CANCELLED.
type mainCancel struct {
	// capName is the cap of a cap_reached cancel.
	capName string
	// approvalCode is approval_required_unattended or approval_timed_out.
	approvalCode string
	// suspended is an execution_suspended cancel.
	suspended bool
	// upgraded is a platform_upgrade cancel: the switch to GUIDs ended the run.
	upgraded bool
}

// typed reports whether the cancel has a presentation of its own.
func (c mainCancel) typed() bool {
	return c.capName != "" || c.approvalCode != "" || c.suspended || c.upgraded
}

// readMainCancel reads why Main cancelled the generation. A database before
// 0212 has no cancel_cap column, and only the wall cap.
func readMainCancel(ctx context.Context, tx sqlExecutor, executionID string, generation uint64) (mainCancel, error) {
	var reason, capColumn *string
	err := tx.QueryRow(ctx, `
SELECT cancel_reason, to_jsonb(j)->>'cancel_cap' FROM elitea_runtime.execution_jobs AS j
WHERE execution_id = $1 AND generation = $2`, executionID, int64(generation)).Scan(&reason, &capColumn)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && reason == nil) {
		return mainCancel{}, nil
	}
	if err != nil {
		return mainCancel{}, fmt.Errorf("read the run's cancel reason: %w", err)
	}
	switch *reason {
	case CapReasonWallCap:
		if capColumn == nil || !runcaps.Valid(*capColumn) {
			return mainCancel{capName: CapMaxWallSeconds}, nil
		}
		return mainCancel{capName: *capColumn}, nil
	case ApprovalRequiredUnattendedCode, ApprovalTooManyWaitingCode, ApprovalTimedOutCode:
		return mainCancel{approvalCode: *reason}, nil
	case SuspensionCancelReason:
		return mainCancel{suspended: true}, nil
	case UpgradeCancelReason:
		return mainCancel{upgraded: true}, nil
	}
	return mainCancel{}, nil
}

// browserData is the replay event of the typed cancel; call it only when
// typed is true.
func (c mainCancel) browserData(ctx context.Context, tx sqlExecutor) ([]byte, error) {
	switch {
	case c.capName != "":
		return capReachedBrowserData(ctx, tx, c.capName)
	case c.approvalCode != "":
		return approvalCancelBrowserData(c.approvalCode)
	case c.upgraded:
		return upgradeBrowserData()
	default:
		return suspendedBrowserData(ctx, tx)
	}
}

// presentResponse marks the agent response with the typed cancel's error;
// a cancel without a typed reason changes nothing.
func (c mainCancel) presentResponse(ctx context.Context, tx sqlExecutor, record outputRecord) error {
	switch {
	case c.capName != "":
		return presentCapReachedAgentResponse(ctx, tx, record, c.capName)
	case c.approvalCode != "":
		return presentApprovalCancelledAgentResponse(ctx, tx, record, c.approvalCode)
	case c.suspended:
		return presentSuspendedAgentResponse(ctx, tx, record)
	case c.upgraded:
		return presentUpgradedAgentResponse(ctx, tx, record)
	}
	return nil
}
