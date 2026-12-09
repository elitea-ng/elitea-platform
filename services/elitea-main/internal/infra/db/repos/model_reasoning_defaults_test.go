package repos

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// Every seed of shared 0225 and 0354 must compile in Go RE2, or Main skips it.
func TestEveryModelReasoningSeedCompiles(t *testing.T) {
	seedPattern := regexp.MustCompile(`\('([^']+)',\s*'([a-z_]+)',\s*(TRUE|FALSE),\s*(TRUE|FALSE),\s*([0-9]+)\)`)
	type seedEntry struct {
		priority int
		pattern  string
		rule     configurationapp.ModelReasoningDefault
	}
	var entries []seedEntry
	for _, file := range []string{
		"shared/0225_model_reasoning_control.sql",
		"shared/0354_model_reasoning_defaults_gpt6.sql",
	} {
		raw, err := platformmigrations.Files.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		seeds := seedPattern.FindAllStringSubmatch(string(raw), -1)
		if len(seeds) == 0 {
			t.Fatalf("found 0 seeds in %s", file)
		}
		for _, seed := range seeds {
			priority, err := strconv.Atoi(seed[5])
			if err != nil {
				t.Fatalf("seed %q priority: %v", seed[1], err)
			}
			rule, err := configurationapp.CompileModelReasoningDefault(seed[1], seed[2], seed[3] == "TRUE", seed[4] == "TRUE")
			if err != nil {
				t.Fatalf("seed %q: %v", seed[1], err)
			}
			entries = append(entries, seedEntry{priority: priority, pattern: seed[1], rule: rule})
		}
	}
	if len(entries) < 8 {
		t.Fatalf("found %d seeds, want 0225 + 0354 family rows", len(entries))
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].priority != entries[j].priority {
			return entries[i].priority < entries[j].priority
		}
		return entries[i].pattern < entries[j].pattern
	})
	rules := make([]configurationapp.ModelReasoningDefault, len(entries))
	for i, entry := range entries {
		rules[i] = entry.rule
	}

	// Ordered by (priority, name_pattern) matching listModelReasoningDefaultsSQL.
	yes := true
	for name, want := range map[string]string{
		"Qwen/Qwen3-8B":                        "toggle",
		"qwen3-30b-a3b":                        "toggle",
		"Qwen/Qwen3-235B-A22B-Thinking-2507":   "fixed_on",
		"QwQ-32B":                              "fixed_on",
		"deepseek-reasoner":                    "fixed_on",
		"gpt-5.1":                              "effort",
		"openai/gpt-5.2-pro":                   "effort",
		"global.openai.gpt-5.4":                "effort",
		"global.openai.gpt-6-luna":             "effort",
		"global.openai.gpt-6-chat":             "fixed_off",
		"gpt-5-mini":                           "",
		"openai/o3-mini":                       "",
		"o4-mini":                              "",
		"claude-sonnet-4-5":                    "budget",
		"us.anthropic.claude-opus-4-1":         "budget",
		"global.anthropic.claude-haiku-5-5":    "budget",
		"global.anthropic.claude-sonnet-5-5":   "budget",
		"gemini-2.5-flash":                     "budget",
		"gemini-2.5-pro":                       "fixed_on",
		"gemini-3-flash":                       "",
		"gpt-4o":                               "",
		"omni-moderation":                      "",
	} {
		item := configurationapp.CurrentModelCatalogItem{Name: name, SupportsReasoning: &yes}
		configurationapp.ApplyModelReasoningDefaults(&item, rules)
		got := ""
		if item.ReasoningControl != nil {
			got = *item.ReasoningControl
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}

	// Only the GPT-5.6 family turns auto off beside tools (#1574 review).
	for name, want := range map[string]bool{
		"gpt-5.6":                    true,
		"openai/gpt-5.6-mini":        true,
		"global.openai.gpt-5.6-luna": true,
		"gpt-5.1":                    false,
		"claude-sonnet-4-5":          false,
		"Qwen/Qwen3-8B":              false,
	} {
		item := configurationapp.CurrentModelCatalogItem{Name: name, SupportsReasoning: &yes}
		configurationapp.ApplyModelReasoningDefaults(&item, rules)
		got := item.ReasoningOffWithTools != nil && *item.ReasoningOffWithTools
		if got != want {
			t.Errorf("%s: off_with_tools %v, want %v", name, got, want)
		}
		if want && (item.ReasoningControl == nil || *item.ReasoningControl != "effort") {
			t.Errorf("%s: control %v, want effort", name, item.ReasoningControl)
		}
	}
}

// offWithToolsFakePattern is the one fake row read with off_with_tools true.
const offWithToolsFakePattern = "(^|/)gpt-5\\.6"

type fakeReasoningRows struct {
	rows  [][3]any
	index int
}

func (r *fakeReasoningRows) Close()     {}
func (r *fakeReasoningRows) Err() error { return nil }
func (r *fakeReasoningRows) Next() bool { r.index++; return r.index <= len(r.rows) }
func (r *fakeReasoningRows) Scan(dest ...any) error {
	row := r.rows[r.index-1]
	*dest[0].(*string) = row[0].(string)
	*dest[1].(*string) = row[1].(string)
	*dest[2].(*bool) = row[2].(bool)
	*dest[3].(*bool) = row[0].(string) == offWithToolsFakePattern
	return nil
}

type fakeReasoningQuerier struct {
	calls int
	err   error
	rows  [][3]any
}

func (q *fakeReasoningQuerier) Query(context.Context, string, ...any) (sqlRows, error) {
	q.calls++
	if q.err != nil {
		return nil, q.err
	}
	return &fakeReasoningRows{rows: q.rows}, nil
}

func TestModelReasoningDefaultsReaderCachesAndNeverFails(t *testing.T) {
	db := &fakeReasoningQuerier{rows: [][3]any{
		{"(?<=bad)", "toggle", false}, // RE2 refuses it: skipped, not fatal
		{offWithToolsFakePattern, "effort", false},
		{"(^|/)qwen", "toggle", false},
	}}
	clock := time.Unix(1_700_000_000, 0)
	reader := &modelReasoningDefaultsReader{db: db, now: func() time.Time { return clock }}

	rules := reader.Load(context.Background())
	if len(rules) != 2 || db.calls != 1 {
		t.Fatalf("rules=%d calls=%d, want the two valid rows from one read", len(rules), db.calls)
	}
	if !rules[0].OffWithTools || rules[1].OffWithTools {
		t.Fatalf("off_with_tools must be read from its column: %+v", rules)
	}
	reader.Load(context.Background())
	if db.calls != 1 {
		t.Fatal("a second read inside the TTL must use the cache")
	}

	// A failed refresh keeps the last rows, and is not cached.
	clock = clock.Add(modelReasoningDefaultsTTL + time.Second)
	db.err = errors.New("connection reset")
	if got := reader.Load(context.Background()); len(got) != 2 {
		t.Fatalf("a failed refresh must keep the last rows, got %d", len(got))
	}
	waitForFlight(t, reader)
	db.err = nil
	reader.Load(context.Background())
	waitForFlight(t, reader)
	if db.calls != 3 {
		t.Fatalf("calls = %d, want a retry after the failed refresh", db.calls)
	}

	// A database before 0225 has no table: no defaults, no failure.
	missing := &modelReasoningDefaultsReader{
		db:  &fakeReasoningQuerier{err: &pgconn.PgError{Code: "42P01"}},
		now: time.Now,
	}
	if got := missing.Load(context.Background()); len(got) != 0 {
		t.Fatalf("a missing table must read as no defaults, got %v", got)
	}
}

// waitForFlight waits until no refresh is running.
func waitForFlight(t *testing.T, reader *modelReasoningDefaultsReader) {
	t.Helper()
	done := reader.flight.DoChan("defaults", func() (any, error) { return nil, nil })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the refresh did not finish")
	}
}

// blockingReasoningQuerier holds the read until released, and records
// whether the read's context was cancelled with the caller's.
type blockingReasoningQuerier struct {
	release chan struct{}
	calls   int
	err     error
	rows    [][3]any
}

func (q *blockingReasoningQuerier) Query(ctx context.Context, _ string, _ ...any) (sqlRows, error) {
	q.calls++
	select {
	case <-q.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if q.err != nil {
		return nil, q.err
	}
	return &fakeReasoningRows{rows: q.rows}, nil
}

// A caller that gives up during the first read gets no defaults and caches
// nothing; a read that failed is not cached either, so the next call loads.
func TestACancelledFirstReadLeavesTheCacheEmpty(t *testing.T) {
	db := &blockingReasoningQuerier{release: make(chan struct{}), err: errors.New("connection reset"),
		rows: [][3]any{{"(^|/)qwen", "toggle", false}}}
	reader := &modelReasoningDefaultsReader{db: db, now: time.Now}

	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan []configurationapp.ModelReasoningDefault, 1)
	go func() { got <- reader.Load(ctx) }()
	cancel()
	if rules := <-got; rules != nil {
		t.Fatalf("a cancelled caller got %v, want nothing", rules)
	}
	close(db.release) // the detached read goes on, and fails
	waitForFlight(t, reader)
	reader.mu.Lock()
	loaded := reader.loaded
	reader.mu.Unlock()
	if loaded {
		t.Fatal("a failed read was cached")
	}

	db.err = nil
	if rules := reader.Load(context.Background()); len(rules) != 1 {
		t.Fatalf("the next call loaded %d rules, want 1", len(rules))
	}
	if db.calls != 2 {
		t.Fatalf("calls = %d, want 2", db.calls)
	}
}

// The read is detached from the caller: a caller that gives up does not
// cancel the read, which then fills the cache for the next call.
func TestTheReadOutlivesACancelledCaller(t *testing.T) {
	db := &blockingReasoningQuerier{release: make(chan struct{}), rows: [][3]any{{"(^|/)qwen", "toggle", false}}}
	reader := &modelReasoningDefaultsReader{db: db, now: time.Now}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if rules := reader.Load(ctx); rules != nil {
		t.Fatalf("a cancelled caller got %v", rules)
	}
	close(db.release)
	waitForFlight(t, reader)
	if rules := reader.Load(context.Background()); len(rules) != 1 || db.calls != 1 {
		t.Fatalf("rules=%d calls=%d, want the detached read's one rule from one read", len(rules), db.calls)
	}
}
