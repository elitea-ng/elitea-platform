package syncretention

// A pass that stops early resumes after the last table it finished (ADR-0078,
// issue 4876): with a limit of two tables out of five, three passes visit all.

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

type schemaRows struct {
	schemas []string
	at      int
}

func (r *schemaRows) Close()                        {}
func (r *schemaRows) Err() error                    { return nil }
func (r *schemaRows) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }
func (r *schemaRows) FieldDescriptions() []pgconn.FieldDescription {
	return []pgconn.FieldDescription{{}}
}
func (r *schemaRows) Next() bool             { r.at++; return r.at <= len(r.schemas) }
func (r *schemaRows) Values() ([]any, error) { return []any{r.schemas[r.at-1]}, nil }
func (r *schemaRows) RawValues() [][]byte    { return [][]byte{[]byte(r.schemas[r.at-1])} }
func (r *schemaRows) TypeMap() *pgtype.Map   { return nil }
func (r *schemaRows) Conn() *pgx.Conn        { return nil }
func (r *schemaRows) Scan(dest ...any) error {
	*(dest[0].(*string)) = r.schemas[r.at-1]
	return nil
}

type boolRow struct{}

func (boolRow) Scan(dest ...any) error { *(dest[0].(*bool)) = false; return nil }

// listStore answers the tenant listing with a fixed set of schemas and records
// the table of every delete.
type listStore struct {
	schemas []string
	visited []string
}

func (s *listStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &schemaRows{schemas: s.schemas}, nil
}
func (s *listStore) QueryRow(context.Context, string, ...any) pgx.Row { return boolRow{} }
func (s *listStore) Exec(_ context.Context, statement string, _ ...any) (pgconn.CommandTag, error) {
	for _, schema := range s.schemas {
		if strings.Contains(statement, `"`+schema+`"`) {
			s.visited = append(s.visited, schema)
			break
		}
	}
	return pgconn.NewCommandTag("DELETE 0"), nil
}

func TestThreePassesWithALimitOfTwoOfFiveTablesVisitEveryTenant(t *testing.T) {
	store := &listStore{schemas: []string{"p_a", "p_b", "p_c", "p_d", "p_e"}}
	sweeper, _, err := New(store, func(context.Context) bool { return false }, Config{MaxTablesPerPass: 2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for pass := 1; pass <= 3; pass++ {
		stats, err := sweeper.Sweep(context.Background())
		if err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		if stats.Drained {
			t.Fatalf("pass %d reports a drained sweep although it stopped at its limit", pass)
		}
	}
	seen := map[string]bool{}
	for _, schema := range store.visited {
		seen[schema] = true
	}
	for _, schema := range store.schemas {
		if !seen[schema] {
			t.Errorf("tenant %s was not visited in three passes: %v", schema, store.visited)
		}
	}
	want := "p_a p_b p_c p_d p_e p_a"
	if got := strings.Join(store.visited, " "); got != want {
		t.Errorf("order of visits = %q, want %q (each pass resumes after the last finished table)", got, want)
	}
}

// A pass that finishes every table clears the memory: the next pass starts at
// the first table.
func TestAPassThatFinishesAllTablesStartsOverNextTime(t *testing.T) {
	store := &listStore{schemas: []string{"p_a", "p_b", "p_c"}}
	sweeper, _, err := New(store, func(context.Context) bool { return false }, Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		if _, err := sweeper.Sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(store.visited, " "); got != "p_a p_b p_c p_a p_b p_c" {
		t.Errorf("order of visits = %q", got)
	}
}

// A pass cut off by its time limit resumes after the last finished table; a
// table that has gone since is skipped past by name.
func TestAPassCutOffMidwayResumesAfterTheLastFinishedTable(t *testing.T) {
	store := &listStore{schemas: []string{"p_a", "p_b", "p_c", "p_d"}}
	sweeper, _, err := New(store, func(context.Context) bool { return false }, Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancelling := &cancelAfter{listStore: store, after: 1, cancel: cancel}
	sweeper.store = cancelling
	if _, err := sweeper.Sweep(ctx); err == nil {
		t.Fatal("the cancelled pass reported no error")
	}
	store.visited = nil
	store.schemas = []string{"p_a", "p_c", "p_d"} // p_b is gone
	sweeper.store = store
	if _, err := sweeper.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(store.visited, " "); got != "p_c p_d p_a" {
		t.Errorf("the pass after the cut resumed as %q, want p_c p_d p_a", got)
	}
}

type cancelAfter struct {
	*listStore
	after, n int
	cancel   context.CancelFunc
}

func (s *cancelAfter) Exec(ctx context.Context, statement string, args ...any) (pgconn.CommandTag, error) {
	s.n++
	if s.n > s.after {
		s.cancel()
	}
	return s.listStore.Exec(ctx, statement, args...)
}
