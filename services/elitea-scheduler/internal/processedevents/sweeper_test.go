package processedevents

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// fakeStore answers the index probe, records every batch, and plays a table
// that holds `rows` rows past any window.
type fakeStore struct {
	index   bool
	rows    int64
	cutoffs []time.Time
	sizes   []int
}

type fakeRow struct{ values []any }

func (r fakeRow) Scan(dest ...any) error {
	for i, d := range dest {
		switch p := d.(type) {
		case *bool:
			*p = r.values[i].(bool)
		case **float64:
			*p = nil
		default:
			return errors.New("unexpected destination")
		}
	}
	return nil
}

func (f *fakeStore) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.Contains(sql, "pg_index") {
		return fakeRow{values: []any{f.index}}
	}
	return fakeRow{values: []any{nil}}
}

func (f *fakeStore) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	f.cutoffs = append(f.cutoffs, args[0].(time.Time))
	size := args[1].(int)
	f.sizes = append(f.sizes, size)
	n := min(f.rows, int64(size))
	f.rows -= n
	return pgconn.NewCommandTag("DELETE " + strconv.FormatInt(n, 10)), nil
}

func never(context.Context) bool { return false }

func streamAge(d time.Duration, err error) StreamMaxAge {
	return func(context.Context) (time.Duration, error) { return d, err }
}

func newSweeper(t *testing.T, store Store, age StreamMaxAge, cfg Config) *Sweeper {
	t.Helper()
	s, err := New(store, never, age, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Date(2030, 1, 31, 12, 0, 0, 0, time.UTC) }
	return s
}

// A stream of 10 days gives a window of 20 days; the rows past it go.
func TestWindowIsTwiceTheStreamAgeAndNeverBelowFourteenDays(t *testing.T) {
	const day = 24 * time.Hour
	for _, tc := range []struct{ age, window time.Duration }{
		{72 * time.Hour, 14 * day},
		{7 * day, 14 * day},
		{10 * day, 20 * day},
		{30 * day, 60 * day},
	} {
		if got := Window(tc.age); got != tc.window {
			t.Errorf("Window(%s) = %s, want %s", tc.age, got, tc.window)
		}
	}
	store := &fakeStore{index: true, rows: 10}
	s := newSweeper(t, store, streamAge(10*day, nil), Config{Pause: -1})
	stats, err := s.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Window != 20*day || stats.Deleted != 10 || !stats.Drained {
		t.Fatalf("stats = %+v, want a 20 day window and 10 rows deleted", stats)
	}
	if want := s.now().Add(-20 * day); !store.cutoffs[0].Equal(want) {
		t.Fatalf("cutoff %s, want %s", store.cutoffs[0], want)
	}
}

// A stream with no age limit has no last redelivery: nothing is deleted, the
// refusal is counted, and the setting cannot override what the stream says.
func TestAStreamWithoutAgeLimitDeletesNothing(t *testing.T) {
	before := metrics.refused[ReasonUnbounded]
	store := &fakeStore{index: true, rows: 10}
	s := newSweeper(t, store, streamAge(0, nil), Config{SettingMaxAge: "72h"})
	stats, err := s.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Refused != ReasonUnbounded || len(store.sizes) != 0 {
		t.Fatalf("stats = %+v, batches %v; want a refusal and no delete", stats, store.sizes)
	}
	if metrics.refused[ReasonUnbounded] != before+1 {
		t.Fatal("the refusal was not counted")
	}
	// The same with the setting when the stream cannot be read.
	s = newSweeper(t, store, streamAge(0, errors.New("denied")), Config{SettingMaxAge: "0"})
	if stats, _ := s.Sweep(context.Background()); stats.Refused != ReasonUnbounded || len(store.sizes) != 0 {
		t.Fatalf("setting 0: stats = %+v, batches %v", stats, store.sizes)
	}
}

// Without the index no batch runs: each would read the whole table.
func TestNothingIsDeletedWithoutTheIndex(t *testing.T) {
	store := &fakeStore{index: false, rows: 10}
	s := newSweeper(t, store, nil, Config{SettingMaxAge: "72h"})
	stats, err := s.Sweep(context.Background())
	if err != nil || stats.Refused != ReasonNoIndex || len(store.sizes) != 0 {
		t.Fatalf("stats = %+v err = %v batches %v, want a refusal for the missing index", stats, err, store.sizes)
	}
}

// A stream that cannot be read falls back to the setting; a setting that is
// not a duration deletes nothing; when both are known the larger counts.
func TestTheSettingIsTheFallbackAndTheLargerAgeCounts(t *testing.T) {
	const day = 24 * time.Hour
	store := &fakeStore{index: true, rows: 1}
	s := newSweeper(t, store, streamAge(0, errors.New("permission denied")), Config{SettingMaxAge: "10d"})
	stats, _ := s.Sweep(context.Background())
	if stats.Window != 20*day {
		t.Fatalf("window %s, want 20 days from the setting", stats.Window)
	}
	s = newSweeper(t, store, streamAge(30*day, nil), Config{SettingMaxAge: "72h"})
	if stats, _ := s.Sweep(context.Background()); stats.Window != 60*day {
		t.Fatalf("window %s, want 60 days: the stream is longer than the setting", stats.Window)
	}
	s = newSweeper(t, store, streamAge(24*time.Hour, nil), Config{SettingMaxAge: "20d"})
	if stats, _ := s.Sweep(context.Background()); stats.Window != 40*day {
		t.Fatalf("window %s, want 40 days: the setting is longer than the stream", stats.Window)
	}
	store.sizes = nil
	s = newSweeper(t, store, streamAge(0, errors.New("down")), Config{SettingMaxAge: "soon"})
	if stats, _ := s.Sweep(context.Background()); stats.Refused != ReasonBadSetting || len(store.sizes) != 0 {
		t.Fatalf("stats = %+v batches %v, want a refusal for the setting", stats, store.sizes)
	}
}

// With no readable stream age and no setting, nothing is deleted: no age is
// assumed (issue 4872). With the stream age, an empty setting is fine.
func TestNoAgeAtAllDeletesNothing(t *testing.T) {
	store := &fakeStore{index: true, rows: 10}
	s := newSweeper(t, store, streamAge(0, errors.New("down")), Config{})
	store.index = true
	if stats, _ := s.Sweep(context.Background()); stats.Refused != ReasonBadSetting || len(store.sizes) != 0 {
		t.Fatalf("stats = %+v batches %v, want a refusal and no delete", stats, store.sizes)
	}
	s = newSweeper(t, &fakeStore{index: true}, nil, Config{})
	if stats, _ := s.Sweep(context.Background()); stats.Refused != ReasonBadSetting {
		t.Fatalf("no reader and no setting: stats = %+v, want a refusal", stats)
	}
}

func TestParseMaxAge(t *testing.T) {
	for text, want := range map[string]time.Duration{
		"72h": 72 * time.Hour, "3d": 72 * time.Hour, "2w": 14 * 24 * time.Hour,
		"90m": 90 * time.Minute, "0": 0, "-1": 0, "0s": 0,
	} {
		got, err := ParseMaxAge(text)
		if err != nil || got != want {
			t.Errorf("ParseMaxAge(%q) = %s, %v; want %s", text, got, err, want)
		}
	}
	for _, text := range []string{"", "soon", "xd", "1.5d"} {
		if _, err := ParseMaxAge(text); err == nil {
			t.Errorf("ParseMaxAge(%q) was accepted", text)
		}
	}
}

// A pass stops at its batch ceiling and says the work is not done.
func TestAPassStopsAtTheBatchCeiling(t *testing.T) {
	store := &fakeStore{index: true, rows: 100}
	s := newSweeper(t, store, streamAge(72*time.Hour, nil), Config{BatchSize: 10, MaxBatches: 3, Pause: -1})
	stats, err := s.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Deleted != 30 || stats.Drained || len(store.sizes) != 3 {
		t.Fatalf("stats = %+v batches %v, want 30 rows in 3 batches and not drained", stats, store.sizes)
	}
}

func TestMaintenanceSuppressesThePass(t *testing.T) {
	s, err := New(&fakeStore{}, func(context.Context) bool { return true }, nil, Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if outcome, err := s.Pass(context.Background()); err != nil || outcome != "maintenance" {
		t.Fatalf("outcome %q err %v, want maintenance", outcome, err)
	}
}

func TestNewRefusesAMissingStoreOrGate(t *testing.T) {
	if _, err := New(nil, never, nil, Config{}, nil); err == nil {
		t.Fatal("a sweeper without a store was built")
	}
	if _, err := New(&fakeStore{}, nil, nil, Config{}, nil); err == nil {
		t.Fatal("a sweeper without a gate was built")
	}
}

// The families the sweeper writes are the ones it declares, and every refusal
// series exists at 0 before the first refusal.
func TestMetricFamiliesAreWhatIsWritten(t *testing.T) {
	var out bytes.Buffer
	WriteMetricsText(&out)
	written := map[string]string{}
	for _, line := range strings.Split(out.String(), "\n") {
		if rest, ok := strings.CutPrefix(line, "# TYPE "); ok {
			name, kind, _ := strings.Cut(rest, " ")
			written[name] = kind
		}
	}
	if len(written) != len(MetricFamilies) {
		t.Fatalf("written %v, declared %v", written, MetricFamilies)
	}
	for name, kind := range MetricFamilies {
		if written[name] != kind {
			t.Errorf("%s: written %q, declared %q", name, written[name], kind)
		}
	}
	for _, reason := range refusalReasons {
		if !strings.Contains(out.String(), `elitea_processed_events_sweep_refused_total{reason="`+reason+`"}`) {
			t.Errorf("the refusal series %s is not written at zero", reason)
		}
	}
}
