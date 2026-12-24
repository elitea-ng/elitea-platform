package repos

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

type stubDBRuleRow struct {
	dialect string
	mode    string
	enabled bool
	err     error
}

func (r stubDBRuleRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*string) = r.dialect
	*dest[1].(*string) = r.mode
	*dest[2].(*bool) = r.enabled
	return nil
}

type stubDBRuleQuerier struct {
	rules map[int64]map[string]stubDBRuleRow
	calls int
}

func (q *stubDBRuleQuerier) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (q *stubDBRuleQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, nil
}
func (q *stubDBRuleQuerier) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	q.calls++
	projectID := args[0].(objectids.ProjectID).Int64()
	name := args[1].(string)
	if byName, ok := q.rules[projectID]; ok {
		if row, ok := byName[name]; ok {
			return row
		}
	}
	return stubDBRuleRow{err: pgx.ErrNoRows}
}

func TestCheckDBActionOperations(t *testing.T) {
	t.Parallel()
	dbPipeline := `nodes:
  - id: load_rows
    type: db
    operation: warehouse.load
    mode: write
    statements:
      - sql: INSERT INTO etl.t(id) VALUES ($1)
        params: [{from: run_id, type: text}]
    result: {mode: affected_counts}
    output: [res]
`

	// Non-DB pipeline issues zero DB queries.
	q := &stubDBRuleQuerier{}
	if err := CheckDBActionOperations(t.Context(), q, 42, "nodes:\n  - id: s\n    type: state_modifier\n"); err != nil {
		t.Fatalf("unexpected error for non-DB pipeline: %v", err)
	}
	if q.calls != 0 {
		t.Fatalf("expected 0 DB queries for non-DB pipeline, got %d", q.calls)
	}

	// Enabled write postgres rule passes.
	q = &stubDBRuleQuerier{rules: map[int64]map[string]stubDBRuleRow{
		42: {"warehouse.load": {dialect: "postgres", mode: "write", enabled: true}},
	}}
	if err := CheckDBActionOperations(t.Context(), q, 42, dbPipeline); err != nil {
		t.Fatalf("expected enabled rule to pass, got %v", err)
	}

	// Foreign project rule fails with CodeDBNodeInvalid.
	if err := CheckDBActionOperations(t.Context(), q, 99, dbPipeline); pipelinelimits.Refusal(err) == nil {
		t.Fatalf("expected foreign-project rule refusal, got %v", err)
	}

	// Disabled rule fails.
	q.rules[42]["warehouse.load"] = stubDBRuleRow{dialect: "postgres", mode: "write", enabled: false}
	if err := CheckDBActionOperations(t.Context(), q, 42, dbPipeline); pipelinelimits.Refusal(err) == nil {
		t.Fatalf("expected disabled rule refusal, got %v", err)
	}

	// Write node on read-only rule fails.
	q.rules[42]["warehouse.load"] = stubDBRuleRow{dialect: "postgres", mode: "read", enabled: true}
	if err := CheckDBActionOperations(t.Context(), q, 42, dbPipeline); pipelinelimits.Refusal(err) == nil {
		t.Fatalf("expected mode mismatch refusal, got %v", err)
	}

	// PG placeholder against MySQL rule fails.
	q.rules[42]["warehouse.load"] = stubDBRuleRow{dialect: "mysql", mode: "write", enabled: true}
	if err := CheckDBActionOperations(t.Context(), q, 42, dbPipeline); pipelinelimits.Refusal(err) == nil {
		t.Fatalf("expected dialect placeholder mismatch refusal, got %v", err)
	}

	// Canonical quoted tenant schema works; malformed schema fails closed with 0 queries.
	q = &stubDBRuleQuerier{rules: map[int64]map[string]stubDBRuleRow{
		7: {"warehouse.load": {dialect: "postgres", mode: "write", enabled: true}},
	}}
	if err := checkDBActionOperationsForSchema(t.Context(), q, `"p_7"`, dbPipeline); err != nil {
		t.Fatalf("expected canonical quoted schema to pass, got %v", err)
	}
	q.calls = 0
	if err := checkDBActionOperationsForSchema(t.Context(), q, `"p_7"; DROP TABLE x`, dbPipeline); err == nil || q.calls != 0 {
		t.Fatalf("expected malformed schema to fail closed with 0 queries, err=%v calls=%d", err, q.calls)
	}
}
