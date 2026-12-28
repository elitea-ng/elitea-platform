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
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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

func (h *Handler) saveProject(ctx context.Context, projectID objectids.ProjectID, parsed parsedBudgetWrite) error {
	_, err := h.pool.Exec(ctx, projectBudgetUpsert,
		projectID, parsed.monthlyLimit, parsed.enabled, parsed.softAlertPct,
		parsed.budgetPeriod, parsed.natsFailMode, parsed.natsFailModeSet)
	return err
}

func (h *Handler) saveMember(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID, parsed parsedBudgetWrite) error {
	_, err := h.pool.Exec(ctx, userBudgetUpsert,
		projectID, userID, parsed.monthlyLimit, parsed.enabled, parsed.softAlertPct)
	return err
}

// SaveProject writes a project's budget: the statement of PutProjectBudget.
func (h *Handler) SaveProject(ctx context.Context, projectID objectids.ProjectID, w Write) error {
	if err := h.saveProject(ctx, projectID, w.parsed); err != nil {
		return fmt.Errorf("budgets: save project budget: %w", err)
	}
	return nil
}

// SaveMember writes one member's budget: the statement of PutUserBudget. The
// caller has refused a project-only field (Write.ForMember).
func (h *Handler) SaveMember(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID, w Write) error {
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

// rowReader is what an authored row is read through: the pool, or a transaction.
type rowReader interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const (
	selectProjectBudget = `
		SELECT hard_limit_usd::text, enabled, soft_alert_pct::int, budget_period, nats_fail_mode
		  FROM gateway.project_budget WHERE project_id = $1`
	selectMemberBudget = `
		SELECT hard_limit_usd::text, enabled, soft_alert_pct::int
		  FROM gateway.user_budget WHERE project_id = $1 AND user_id = $2`
)

func readProject(ctx context.Context, q rowReader, suffix string, projectID objectids.ProjectID) (Authored, error) {
	row := Authored{Enabled: true}
	err := q.QueryRow(ctx, selectProjectBudget+suffix, projectID).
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

func readMember(ctx context.Context, q rowReader, suffix string, projectID objectids.ProjectID, userID objectids.UserID) (Authored, error) {
	row := Authored{Enabled: true}
	err := q.QueryRow(ctx, selectMemberBudget+suffix, projectID, userID).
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

// AuthoredProject reads a project's authored budget row.
func (h *Handler) AuthoredProject(ctx context.Context, projectID objectids.ProjectID) (Authored, error) {
	return readProject(ctx, h.pool, "", projectID)
}

// AuthoredMember reads one member's authored budget row.
func (h *Handler) AuthoredMember(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID) (Authored, error) {
	return readMember(ctx, h.pool, "", projectID, userID)
}

// ErrChanged: the row is not what the caller expected when the write was about
// to be made.
var ErrChanged = errors.New("budgets: the budget changed since it was read")

// SaveProjectIf is SaveProject for a caller that must not overwrite a change it
// has not seen (a plan applied after its state was checked). In one transaction
// it locks the row, hands the stored row to same, and writes only when same
// answers true; otherwise it writes nothing and returns ErrChanged. A concurrent
// route write waits for the lock, and a route that inserts a row where none
// exists waits for the table lock taken in that case, so no write falls between
// the check and the statement. The routes themselves do not use it: their
// last-write-wins behavior is unchanged.
func (h *Handler) SaveProjectIf(ctx context.Context, projectID objectids.ProjectID, w Write, same func(Authored) bool) error {
	return h.writeIf(ctx, "gateway.project_budget", same,
		func(q rowReader, suffix string) (Authored, error) { return readProject(ctx, q, suffix, projectID) },
		func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, projectBudgetUpsert, projectID, w.parsed.monthlyLimit, w.parsed.enabled, w.parsed.softAlertPct,
				w.parsed.budgetPeriod, w.parsed.natsFailMode, w.parsed.natsFailModeSet)
			return err
		})
}

// SaveMemberIf is SaveProjectIf for a member's budget.
func (h *Handler) SaveMemberIf(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID, w Write, same func(Authored) bool) error {
	if err := w.ForMember(); err != nil {
		return err
	}
	return h.writeIf(ctx, "gateway.user_budget", same,
		func(q rowReader, suffix string) (Authored, error) {
			return readMember(ctx, q, suffix, projectID, userID)
		},
		func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, userBudgetUpsert, projectID, userID, w.parsed.monthlyLimit, w.parsed.enabled, w.parsed.softAlertPct)
			return err
		})
}

// writeIf reads the row locked for update, and when there is none locks the
// table (the lock conflicts with the inserts and updates of the routes, not
// with the gateway's reads) and reads again, so an insert that raced in is seen.
func (h *Handler) writeIf(ctx context.Context, table string, same func(Authored) bool,
	read func(q rowReader, suffix string) (Authored, error), write func(tx pgx.Tx) error,
) error {
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("budgets: begin a conditional write: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	row, err := read(tx, " FOR UPDATE")
	if err != nil {
		return err
	}
	if !row.Exists {
		if _, err := tx.Exec(ctx, "LOCK TABLE "+table+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return fmt.Errorf("budgets: lock %s: %w", table, err)
		}
		if row, err = read(tx, " FOR UPDATE"); err != nil {
			return err
		}
	}
	if !same(row) {
		return ErrChanged
	}
	if err := write(tx); err != nil {
		return fmt.Errorf("budgets: conditional write: %w", err)
	}
	return tx.Commit(ctx)
}

// ProjectExists answers whether a project with the id exists.
func (h *Handler) ProjectExists(ctx context.Context, projectID objectids.ProjectID) (bool, error) {
	var exists bool
	err := h.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM centry.project WHERE id = $1)`, projectID).Scan(&exists)
	return exists, err
}

// UserExists answers whether a user with the id exists.
func (h *Handler) UserExists(ctx context.Context, userID objectids.UserID) (bool, error) {
	var exists bool
	err := h.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM public.auth_core__user WHERE id = $1)`, userID).Scan(&exists)
	return exists, err
}
