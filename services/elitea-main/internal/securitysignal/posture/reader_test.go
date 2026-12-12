package posture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// flakyDB fails every read while down is set.
type flakyDB struct {
	down *error
}

func (f flakyDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	if *f.down != nil {
		return nil, *f.down
	}
	return emptyRows{}, nil
}

// emptyRows is a result with no row.
type emptyRows struct{ pgx.Rows }

func (emptyRows) Next() bool                    { return false }
func (emptyRows) Err() error                    { return nil }
func (emptyRows) Close()                        {}
func (emptyRows) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }

func (f flakyDB) QueryRow(context.Context, string, ...any) pgx.Row { return errRow{*f.down} }

type errRow struct{ err error }

func (r errRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return pgx.ErrNoRows
}

// The reader logs a source that cannot be read once per change: once when
// it starts to fail, not again while the error stays the same, again when
// the error changes, and once when it can be read again.
func TestReaderLogsAnUnreadableSourceOncePerChange(t *testing.T) {
	var buf bytes.Buffer
	down := errors.New("connection refused")
	r := &Reader{Logger: slog.New(slog.NewTextHandler(&buf, nil)), Sources: func() Sources {
		return Sources{DB: flakyDB{down: &down}}
	}}
	count := func(s string) int { return strings.Count(buf.String(), s) }
	for range 3 {
		if got := r.Read(context.Background()); len(got) != 0 {
			t.Fatalf("an unreadable source gave entries: %+v", got)
		}
	}
	if n := count("source=inspection"); n != 1 {
		t.Fatalf("logged %d times for one failure, want 1:\n%s", n, buf.String())
	}
	down = errors.New("timeout")
	r.Read(context.Background())
	if n := count("source=inspection"); n != 2 {
		t.Fatalf("a changed error logged %d times in all, want 2", n)
	}
	down = nil
	r.Read(context.Background())
	r.Read(context.Background())
	if n := count("can be read again"); n != 2 {
		t.Fatalf("recovery logged %d times, want once per source (inspection, reconcile_window):\n%s", n, buf.String())
	}
}

// Every request kind the gateway states as not inspected for being a
// non-goal has a modality here: the gateway's coverage file is the source.
func TestUninspectedModalitiesCoverTheGatewayNonGoals(t *testing.T) {
	raw, err := os.ReadFile("../../../../elitea-llm-gateway/internal/api/testdata/inspection_coverage.json")
	if err != nil {
		t.Fatalf("read the gateway coverage file: %v", err)
	}
	var coverage struct {
		Routes []struct {
			Pattern string `json:"pattern"`
			Reason  string `json:"reason"`
		} `json:"uninspected_routes"`
		Parts []struct {
			Part string `json:"part"`
		} `json:"uninspected_parts"`
	}
	if err := json.Unmarshal(raw, &coverage); err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, m := range UninspectedModalities {
		has[m.Name] = true
	}
	modalityOf := func(pattern string) string {
		switch {
		case strings.Contains(pattern, "/images/"):
			return "image_generation"
		case strings.Contains(pattern, "/audio/"):
			return "audio"
		case strings.HasSuffix(pattern, "/realtime"):
			return "realtime"
		}
		return ""
	}
	for _, r := range coverage.Routes {
		if !strings.Contains(r.Reason, "non-goal") {
			continue // not a model call, or a token count: no content to inspect
		}
		m := modalityOf(r.Pattern)
		if m == "" || !has[m] {
			t.Errorf("the gateway does not inspect %s (a non-goal), and no modality names it", r.Pattern)
		}
	}
	for _, p := range coverage.Parts {
		name := strings.ToLower(strings.ReplaceAll(p.Part, " ", "_"))
		if !has[name] {
			t.Errorf("the gateway does not inspect %q, and no modality names it", p.Part)
		}
	}
}
