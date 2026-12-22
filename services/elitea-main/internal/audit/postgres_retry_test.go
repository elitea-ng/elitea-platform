package audit

// ADR-0058 E11.7 (issue 3370): the writer resends a batch once when a cached
// plan changed under it (SQLSTATE 0A000), retries nothing else, and counts
// every dropped row in elitea_audit_rows_dropped_total{reason} as well as in
// Dropped().

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// fakeSender answers the n-th SendBatch with errs[n] (nil past the end: the
// batch is stored) and counts the calls and the stored rows.
type fakeSender struct {
	errs   []error
	calls  int
	stored int
}

func (f *fakeSender) SendBatch(_ context.Context, b *pgx.Batch) pgx.BatchResults {
	var err error
	if f.calls < len(f.errs) {
		err = f.errs[f.calls]
	}
	f.calls++
	if err == nil {
		f.stored += b.Len()
	}
	return &fakeResults{err: err}
}

// fakeResults fails every row with err (as a failed implicit transaction
// does: the rows after a failed one fail with it), or succeeds.
type fakeResults struct{ err error }

func (r *fakeResults) Exec() (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("INSERT 0 1"), r.err
}

func (r *fakeResults) Query() (pgx.Rows, error) { return nil, errors.New("not used") }

func (r *fakeResults) QueryRow() pgx.Row { return nil }

func (r *fakeResults) Close() error { return r.err }

func (r *fakeResults) Tx() pgx.Tx { return nil }

// droppedRows reads elitea_audit_rows_dropped_total from reader, by reason,
// leaving out the series still at 0.
func droppedRows(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	counts := droppedSeries(t, reader)
	for reason, n := range counts {
		if n == 0 {
			delete(counts, reason)
		}
	}
	return counts
}

// droppedSeries is every series of the counter, at 0 included.
func droppedSeries(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != metricRowsDropped {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok || !sum.IsMonotonic {
				t.Fatalf("%s is %T, want a monotonic int64 sum", m.Name, m.Data)
			}
			for _, point := range sum.DataPoints {
				if point.Attributes.Len() != 1 {
					t.Fatalf("labels %v: the reason only", point.Attributes.ToSlice())
				}
				reason, _ := point.Attributes.Value(attribute.Key("reason"))
				counts[reason.AsString()] += point.Value
			}
		}
	}
	return counts
}

// newTestRecorder is a recorder over sender with its own counter and a log
// buffer.
func newTestRecorder(t *testing.T, sender batchSender) (*PostgresRecorder, *sdkmetric.ManualReader, *bytes.Buffer) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	var logs bytes.Buffer
	recorder := newPostgresRecorder(sender, slog.New(slog.NewTextHandler(&logs, nil)), newRowsDropped(meter))
	t.Cleanup(func() { _ = recorder.Close(context.Background()) })
	return recorder, reader, &logs
}

func threeEvents() []Event {
	events := make([]Event, 3)
	for i := range events {
		events[i] = Event{EventType: EventTypeAPI, Action: fmt.Sprintf("POST /secret-route-%d", i), EntityName: "secret-entity"}
	}
	return events
}

// A failure other than 0A000 (a value too long, a lost connection) drops the
// batch at once: one send, the batch size counted under write_failed, and
// Dropped() moved by the same amount.
func TestANonCachedPlanFailureDropsCountsAndDoesNotRetry(t *testing.T) {
	for name, cause := range map[string]error{
		"sqlstate 22001": &pgconn.PgError{Code: "22001", Message: "value too long"},
		"no sqlstate":    errors.New("connection reset"),
	} {
		t.Run(name, func(t *testing.T) {
			sender := &fakeSender{errs: []error{cause}}
			recorder, reader, _ := newTestRecorder(t, sender)

			recorder.write(threeEvents())

			if sender.calls != 1 {
				t.Fatalf("sent %d times, want 1: only 0A000 is retried", sender.calls)
			}
			if recorder.retries.Load() != 0 {
				t.Fatalf("retries = %d, want 0", recorder.retries.Load())
			}
			if got := recorder.Dropped(); got != 3 {
				t.Fatalf("Dropped() = %d, want 3", got)
			}
			if got := droppedRows(t, reader); len(got) != 1 || got[dropReasonWriteFailed] != 3 {
				t.Fatalf("dropped counter %v, want write_failed=3", got)
			}
		})
	}
}

// 0A000 is resent once; the resend stores the batch and nothing is counted.
// The retry's log line names the row count and the SQLSTATE, never a row.
func TestACachedPlanFailureIsResentOnceAndStored(t *testing.T) {
	// Wrapped, as pgx wraps a failure while preparing a batch.
	sender := &fakeSender{errs: []error{
		fmt.Errorf("batch: %w", &pgconn.PgError{Code: sqlstateCachedPlanChanged, Message: "cached plan must not change result type"}),
	}}
	recorder, reader, logs := newTestRecorder(t, sender)

	recorder.write(threeEvents())

	if sender.calls != 2 || sender.stored != 3 {
		t.Fatalf("sent %d times, stored %d rows; want 2 sends and 3 rows", sender.calls, sender.stored)
	}
	if recorder.retries.Load() != 1 || recorder.Dropped() != 0 {
		t.Fatalf("retries %d, dropped %d; want 1 and 0", recorder.retries.Load(), recorder.Dropped())
	}
	if got := droppedRows(t, reader); len(got) != 0 {
		t.Fatalf("dropped counter %v, want no samples", got)
	}
	line := logs.String()
	if !strings.Contains(line, "rows=3") || !strings.Contains(line, "sqlstate="+sqlstateCachedPlanChanged) {
		t.Fatalf("retry log %q: want the row count and the SQLSTATE", line)
	}
	if strings.Contains(line, "secret-route") || strings.Contains(line, "secret-entity") {
		t.Fatalf("retry log %q carries row content", line)
	}
}

// A resend that fails again is not resent a third time: the batch is
// dropped under retry_failed.
func TestACachedPlanFailureIsResentOnlyOnce(t *testing.T) {
	planChanged := &pgconn.PgError{Code: sqlstateCachedPlanChanged, Message: "cached plan must not change result type"}
	sender := &fakeSender{errs: []error{planChanged, planChanged, planChanged}}
	recorder, reader, _ := newTestRecorder(t, sender)

	recorder.write(threeEvents())

	if sender.calls != 2 {
		t.Fatalf("sent %d times, want 2", sender.calls)
	}
	if got := recorder.Dropped(); got != 3 {
		t.Fatalf("Dropped() = %d, want 3", got)
	}
	if got := droppedRows(t, reader); len(got) != 1 || got[dropReasonRetryFailed] != 3 {
		t.Fatalf("dropped counter %v, want retry_failed=3", got)
	}
}

// Record on a full queue counts the refused event under queue_full. The
// recorder has no worker and a queue with no room, so the send cannot land.
func TestAFullQueueCountsUnderQueueFull(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	recorder := &PostgresRecorder{
		log:         slog.New(slog.DiscardHandler),
		queue:       make(chan item),
		rowsDropped: newRowsDropped(meter),
	}
	recorder.Record(context.Background(), Event{EventType: EventTypeAPI, Action: "POST /x"})
	if got := droppedRows(t, reader); len(got) != 1 || got[dropReasonQueueFull] != 1 || recorder.Dropped() != 1 {
		t.Fatalf("dropped counter %v, Dropped() %d; want queue_full=1 and 1", got, recorder.Dropped())
	}
}

// RecordChecked tells the caller whether its own row was accepted, whatever
// other writers lost: the administration step runner returns no result for a
// row the recorder refused.
func TestRecordCheckedSaysWhetherTheRowWasAccepted(t *testing.T) {
	event := Event{EventType: EventTypeAPI, Action: "GET /x"}
	var absent *PostgresRecorder
	if err := absent.RecordChecked(context.Background(), event); !errors.Is(err, ErrNotRecorded) {
		t.Fatalf("a recorder that is not composed accepted a row: %v", err)
	}
	full := &PostgresRecorder{log: slog.New(slog.DiscardHandler), queue: make(chan item)}
	if err := full.RecordChecked(context.Background(), event); !errors.Is(err, ErrNotRecorded) || full.Dropped() != 1 {
		t.Fatalf("a full queue: err=%v dropped=%d", err, full.Dropped())
	}
	room := &PostgresRecorder{log: slog.New(slog.DiscardHandler), queue: make(chan item, 1)}
	if err := room.RecordChecked(context.Background(), event); err != nil || room.Dropped() != 0 {
		t.Fatalf("a queue with room: err=%v dropped=%d", err, room.Dropped())
	}
	closed := newPostgresRecorder(&fakeSender{}, slog.New(slog.DiscardHandler), nil)
	if err := closed.Close(boundedContext(t)); err != nil {
		t.Fatal(err)
	}
	if err := closed.RecordChecked(context.Background(), event); !errors.Is(err, ErrNotRecorded) {
		t.Fatalf("a closed recorder accepted a row: %v", err)
	}
}
