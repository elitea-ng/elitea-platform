package requestlog

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// columnRefusingExecer refuses every request-log INSERT that names column,
// with the 42703 message Postgres raises.
type columnRefusingExecer struct {
	column     string
	statements []string
}

func (c *columnRefusingExecer) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	if !strings.Contains(sql, "llm_request_logs") {
		return pgconn.CommandTag{}, nil
	}
	c.statements = append(c.statements, sql)
	if strings.Contains(sql, c.column) {
		return pgconn.CommandTag{}, &pgconn.PgError{Code: "42703",
			Message: `column "` + c.column + `" of relation "llm_request_logs" does not exist`}
	}
	return pgconn.CommandTag{}, nil
}

func ladderBatch() []Record {
	return []Record{{Provider: "openai", Model: "gpt-image", EventID: uuid.New(), Image: &ImageFields{Count: 1}}}
}

// The #2342 review: a refusal latches only the group that owns the refused
// column, never another one that is merely on in the same statement.
func TestALatchGoesOnlyToTheGroupTheRefusalNames(t *testing.T) {
	db := &columnRefusingExecer{column: "image_count"}
	store := NewStore(db)
	store.now = func() time.Time { return time.Unix(1_000, 0) }
	if err := store.WriteBatch(context.Background(), ladderBatch()); err != nil {
		t.Fatal(err)
	}
	if !store.latched(&store.imageUntil) || store.latched(&store.eventIDUntil) {
		t.Fatalf("image latched = %v, event_id latched = %v; want only image",
			store.latched(&store.imageUntil), store.latched(&store.eventIDUntil))
	}
	if last := db.statements[len(db.statements)-1]; !strings.Contains(last, "event_id") {
		t.Fatalf("the accepted INSERT dropped event_id: %q", last)
	}
}

func TestARefusalNamingNoExtensionLatchesNoneOfSeveral(t *testing.T) {
	db := &columnRefusingExecer{column: "cache_read_tokens"} // a 0139 base column
	store := NewStore(db)
	store.now = func() time.Time { return time.Unix(1_000, 0) }
	if err := store.WriteBatch(context.Background(), ladderBatch()); err != nil {
		t.Fatal(err)
	}
	if store.latched(&store.imageUntil) || store.latched(&store.eventIDUntil) {
		t.Fatal("a refused base column latched an extension")
	}
	if !store.legacyColumns() {
		t.Fatal("a refused base column must latch the legacy list")
	}
}
