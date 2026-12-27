package admin

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// errMaintenanceReasonRequired refuses a save that turns maintenance mode on and
// carries no reason code.
var errMaintenanceReasonRequired = errors.New("a save that turns maintenance on needs a reason_code")

// readMaintenancePriorTx reads the Maintenance section as stored before a save.
// nil for every other section.
func readMaintenancePriorTx(ctx context.Context, tx pgx.Tx, section string) (platformconfig.Values, error) {
	if section != platformconfig.SectionMaintenance {
		return nil, nil
	}
	return platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return tx.Query(ctx, sql, args...)
	}, section)
}

// requireMaintenanceReason is the handler half of the reason check of this
// section (adminaccess.ReasonInHandler): the outcome is the classifier's, from
// the stored row and the save (adminaccess.MaintenanceAction, the function the
// action table and the plan tool use). Turning the mode on asks for the reason
// code; turning it off, or any other save of the section, asks for none.
func requireMaintenanceReason(ctx context.Context, section string, prior platformconfig.Values, values map[string]any) error {
	if section != platformconfig.SectionMaintenance {
		return nil
	}
	before := prior.Bool(platformconfig.KeyMaintenanceEnabled, false)
	after := platformconfig.Values(values).Bool(platformconfig.KeyMaintenanceEnabled, before)
	if adminaccess.MaintenanceAction(before, after) == adminaccess.OutcomeOn && audit.ReasonCodeFromContext(ctx) == "" {
		return errMaintenanceReasonRequired
	}
	return nil
}
