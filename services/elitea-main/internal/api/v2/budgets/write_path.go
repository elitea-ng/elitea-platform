package budgets

// The write path that the PUT routes and the administration plan tool
// (plan_set_budget, ADR-0064) share. There is one validation (parseBudgetWrite),
// one statement for a project (projectBudgetUpsert) and one for a member
// (userBudgetUpsert); a plan applies a budget through SaveProject or SaveMember,
// which the routes call too, so a plan can neither write what a route would
// refuse nor write by a second path.
//
// The gateway reads gateway.project_budget and gateway.user_budget on every
// call, so the row is the whole of the "notification": there is no cache to
// drop and no event to publish.

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
)

// InvalidWrite is a budget payload that validation refuses. Message is the
// sentence the PUT route answers with a 400.
type InvalidWrite struct{ Message string }

func (e *InvalidWrite) Error() string { return e.Message }

// Write is a budget payload that passed validation.
type Write struct{ parsed parsedBudgetWrite }

// ParseWrite validates the JSON body of a budget PUT, exactly as the routes do.
func ParseWrite(body io.Reader) (Write, error) {
	parsed, invalid := parseBudgetWrite(body)
	if invalid != nil {
		return Write{}, invalid
	}
	return Write{parsed: parsed}, nil
}

// ForMember refuses a payload that carries a project-only field, as the member
// PUT does.
func (w Write) ForMember() error {
	if invalid := w.parsed.forMember(); invalid != nil {
		return invalid
	}
	return nil
}

func (p parsedBudgetWrite) forMember() *InvalidWrite {
	// The two project-only policy fields are REFUSED on the member route, not
	// ignored: see PutUserBudget.
	if p.projectPolicyRequested() {
		return &InvalidWrite{Message: "budget_period and nats_fail_mode are project-scoped; set them on the project budget"}
	}
	return nil
}

func (h *Handler) saveProject(ctx context.Context, projectID int64, parsed parsedBudgetWrite) error {
	_, err := h.pool.Exec(ctx, projectBudgetUpsert,
		projectID, parsed.monthlyLimit, parsed.enabled, parsed.softAlertPct,
		parsed.budgetPeriod, parsed.natsFailMode, parsed.natsFailModeSet)
	return err
}

func (h *Handler) saveMember(ctx context.Context, projectID, userID int64, parsed parsedBudgetWrite) error {
	_, err := h.pool.Exec(ctx, userBudgetUpsert,
		projectID, userID, parsed.monthlyLimit, parsed.enabled, parsed.softAlertPct)
	return err
}

// SaveProject writes a project's budget: the statement of PutProjectBudget.
func (h *Handler) SaveProject(ctx context.Context, projectID int64, w Write) error {
	if err := h.saveProject(ctx, projectID, w.parsed); err != nil {
		return fmt.Errorf("budgets: save project budget: %w", err)
	}
	return nil
}

// SaveMember writes one member's budget: the statement of PutUserBudget. The
// caller has refused a project-only field (Write.ForMember).
func (h *Handler) SaveMember(ctx context.Context, projectID, userID int64, w Write) error {
	if err := w.ForMember(); err != nil {
		return err
	}
	if err := h.saveMember(ctx, projectID, userID, w.parsed); err != nil {
		return fmt.Errorf("budgets: save member budget: %w", err)
	}
	return nil
}

// Authored is a budget row as stored, not as enforced: what a plan shows as
// "before" and what its state hash covers. Exists is false for a scope that has
// no authored row, which is the unlimited state that inherits everything.
type Authored struct {
	Exists bool
	// MonthlyLimit is the decimal text of the limit, nil for no ceiling.
	MonthlyLimit *string
	Enabled      bool
	// SoftAlertPct is nil when the row names no threshold of its own and the
	// platform default applies.
	SoftAlertPct *int
	// BudgetPeriod and NatsFailMode are the project-only policy columns; a
	// member row has neither.
	BudgetPeriod string
	NatsFailMode *string
}

// AuthoredProject reads a project's authored budget row.
func (h *Handler) AuthoredProject(ctx context.Context, projectID int64) (Authored, error) {
	row := Authored{Enabled: true}
	err := h.pool.QueryRow(ctx, `
		SELECT hard_limit_usd::text, enabled, soft_alert_pct::int, budget_period, nats_fail_mode
		  FROM gateway.project_budget WHERE project_id = $1`, projectID).
		Scan(&row.MonthlyLimit, &row.Enabled, &row.SoftAlertPct, &row.BudgetPeriod, &row.NatsFailMode)
	switch {
	case err == nil:
		row.Exists = true
		return row, nil
	case errors.Is(err, pgx.ErrNoRows):
		return Authored{Enabled: true, BudgetPeriod: defaultBudgetPeriod}, nil
	}
	return Authored{}, fmt.Errorf("budgets: read the authored project budget: %w", err)
}

// AuthoredMember reads one member's authored budget row.
func (h *Handler) AuthoredMember(ctx context.Context, projectID, userID int64) (Authored, error) {
	row := Authored{Enabled: true}
	err := h.pool.QueryRow(ctx, `
		SELECT hard_limit_usd::text, enabled, soft_alert_pct::int
		  FROM gateway.user_budget WHERE project_id = $1 AND user_id = $2`, projectID, userID).
		Scan(&row.MonthlyLimit, &row.Enabled, &row.SoftAlertPct)
	switch {
	case err == nil:
		row.Exists = true
		return row, nil
	case errors.Is(err, pgx.ErrNoRows):
		return Authored{Enabled: true}, nil
	}
	return Authored{}, fmt.Errorf("budgets: read the authored member budget: %w", err)
}

// ProjectExists answers whether a project with the id exists.
func (h *Handler) ProjectExists(ctx context.Context, projectID int64) (bool, error) {
	var exists bool
	err := h.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM centry.project WHERE id = $1)`, projectID).Scan(&exists)
	return exists, err
}

// UserExists answers whether a user with the id exists.
func (h *Handler) UserExists(ctx context.Context, userID int64) (bool, error) {
	var exists bool
	err := h.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM public.auth_core__user WHERE id = $1)`, userID).Scan(&exists)
	return exists, err
}
