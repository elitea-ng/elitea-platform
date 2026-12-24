package budgets_test

// The conditional write of a plan step (SaveProjectIf): it writes only while the
// stored row is the one the plan was built from, and a change made after the
// check and before the statement is not overwritten. The routes' own write is
// untouched and stays last-write-wins.

import (
	"bytes"
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
	"time"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/budgets"
)

func parse(t *testing.T, body string) handler.Write {
	t.Helper()
	w, err := handler.ParseWrite(bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func limitOf(t *testing.T, ctx context.Context, h *handler.Handler) string {
	t.Helper()
	row, err := h.AuthoredProject(ctx, budgetProjectGUID)
	if err != nil {
		t.Fatal(err)
	}
	if row.MonthlyLimit == nil {
		return "none"
	}
	return *row.MonthlyLimit
}

func TestAConditionalWriteRefusesARowThatIsNotWhatTheCallerSaw(t *testing.T) {
	pool, _ := newBudgetsEnvironment(t)
	h := handler.NewHandler(pool)
	ctx := context.Background()
	never := func(handler.Authored) bool { return false }
	if err := h.SaveProjectIf(ctx, budgetProjectGUID, parse(t, `{"monthly_limit":10,"enabled":true}`), never); !errors.Is(err, handler.ErrChanged) {
		t.Fatalf("%v", err)
	}
	if got := limitOf(t, ctx, h); got != "none" {
		t.Fatalf("a refused conditional write wrote %s", got)
	}
	if err := h.SaveProjectIf(ctx, budgetProjectGUID, parse(t, `{"monthly_limit":10,"enabled":true}`),
		func(row handler.Authored) bool { return !row.Exists }); err != nil {
		t.Fatal(err)
	}
	if got := limitOf(t, ctx, h); got != "10.00" {
		t.Fatalf("limit %s", got)
	}
	// A member's budget, the same way.
	if err := h.SaveMemberIf(ctx, budgetProjectGUID, budgetMemberUser, parse(t, `{"monthly_limit":2,"enabled":true}`), never); !errors.Is(err, handler.ErrChanged) {
		t.Fatalf("%v", err)
	}
	if err := h.SaveMemberIf(ctx, budgetProjectGUID, budgetMemberUser, parse(t, `{"monthly_limit":2,"enabled":true}`),
		func(row handler.Authored) bool { return !row.Exists }); err != nil {
		t.Fatal(err)
	}
}

// A route write that commits between the caller's check and its statement: the
// conditional write waits for the row lock, then sees the new row and refuses.
func TestAConditionalWriteWaitsForARouteWriteOnTheSameRowAndThenRefuses(t *testing.T) {
	pool, _ := newBudgetsEnvironment(t)
	h := handler.NewHandler(pool)
	ctx := context.Background()
	if err := h.SaveProjectIf(ctx, budgetProjectGUID, parse(t, `{"monthly_limit":10,"enabled":true}`), func(handler.Authored) bool { return true }); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE gateway.project_budget SET hard_limit_usd = 99 WHERE project_id = $1`, budgetProjectGUID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- h.SaveProjectIf(ctx, budgetProjectGUID, parse(t, `{"monthly_limit":5,"enabled":true}`),
			func(row handler.Authored) bool { return row.MonthlyLimit != nil && *row.MonthlyLimit == "10.00" })
	}()
	select {
	case err := <-done:
		t.Fatalf("the conditional write did not wait for the row lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, handler.ErrChanged) {
		t.Fatalf("after the other write: %v", err)
	}
	if got := limitOf(t, ctx, h); !strings.HasPrefix(got, "99") {
		t.Fatalf("limit %s: the conditional write overwrote the other", got)
	}
}

// With no row yet, a route insert that commits in the window is seen too.
func TestAConditionalWriteOnNoRowWaitsForARouteInsertAndThenRefuses(t *testing.T) {
	pool, _ := newBudgetsEnvironment(t)
	h := handler.NewHandler(pool)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO gateway.project_budget (project_id, hard_limit_usd, is_unlimited, enabled) VALUES ($1, 99, false, true)`, budgetProjectID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- h.SaveProjectIf(ctx, budgetProjectGUID, parse(t, `{"monthly_limit":5,"enabled":true}`),
			func(row handler.Authored) bool { return !row.Exists })
	}()
	select {
	case err := <-done:
		t.Fatalf("the conditional write did not wait: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, handler.ErrChanged) {
		t.Fatalf("after the insert: %v", err)
	}
	if got := limitOf(t, ctx, h); !strings.HasPrefix(got, "99") {
		t.Fatalf("limit %s", got)
	}
}

// budgetProjectGUID is the GUID of the fixture project. The seeds in
// budgets_postgres_integration_test.go still insert the number 21: until they
// are rewritten with GUIDs this file does not run against a database.
var budgetProjectGUID = objectids.ProjectIDFromTestNumber(budgetProjectID)
