package audit

// Shutdown of the recorder never hangs and never loses a row without a
// count (issue 3370: a second Close waited forever on a barrier the stopped
// worker could not read).

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

// boundedContext bounds a call that must return at once; the deadline only
// turns a regression into a failure instead of a hung package.
func boundedContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestASecondCloseReturnsAtOnce(t *testing.T) {
	recorder, _, _ := newTestRecorder(t, &fakeSender{})
	ctx := boundedContext(t)
	if err := recorder.Close(ctx); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := recorder.Close(ctx); err != nil {
		t.Fatalf("second Close: %v, want nil without waiting", err)
	}
	if err := recorder.Flush(ctx); !errors.Is(err, errRecorderClosed) {
		t.Fatalf("Flush after Close: %v, want errRecorderClosed", err)
	}
}

// A barrier that reached the queue after the worker returned is never read:
// Flush returns when the worker has stopped instead of waiting on it.
func TestFlushReturnsWhenTheWorkerHasStopped(t *testing.T) {
	stopped := make(chan struct{})
	close(stopped)
	recorder := &PostgresRecorder{
		log:     slog.New(slog.DiscardHandler),
		queue:   make(chan item, 1),
		done:    make(chan struct{}),
		stopped: stopped,
	}
	if err := recorder.Flush(boundedContext(t)); !errors.Is(err, errRecorderClosed) {
		t.Fatalf("Flush with no worker: %v, want errRecorderClosed", err)
	}
}

// Events still queued when Close stops the worker are written, and a
// barrier among them is released.
func TestTheWorkerWritesWhatIsQueuedWhenItStops(t *testing.T) {
	sender := &fakeSender{}
	recorder := &PostgresRecorder{
		pool:          sender,
		log:           slog.New(slog.DiscardHandler),
		queue:         make(chan item, 8),
		done:          make(chan struct{}),
		stopped:       make(chan struct{}),
		batchSize:     2,
		flushInterval: time.Hour,
		writeTimeout:  time.Minute,
	}
	barrier := make(chan struct{})
	for i, event := range threeEvents() {
		recorder.queue <- item{event: &event}
		if i == 0 {
			recorder.queue <- item{barrier: barrier}
		}
	}
	close(recorder.done)
	recorder.run() // returns: done is closed and the queue drains

	select {
	case <-barrier:
	default:
		t.Fatal("the barrier queued before Close was not released")
	}
	if sender.stored != 3 || recorder.Dropped() != 0 {
		t.Fatalf("stored %d, dropped %d; want 3 and 0", sender.stored, recorder.Dropped())
	}
}

// Record after Close counts the event under closed: no worker will write it.
func TestRecordAfterCloseCountsUnderClosed(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	recorder := newPostgresRecorder(&fakeSender{}, slog.New(slog.DiscardHandler), newRowsDropped(meter))
	if err := recorder.Close(boundedContext(t)); err != nil {
		t.Fatal(err)
	}
	recorder.Record(context.Background(), Event{EventType: EventTypeAPI, Action: "POST /late"})
	if got := droppedRows(t, reader); len(got) != 1 || got[dropReasonClosed] != 1 || recorder.Dropped() != 1 {
		t.Fatalf("dropped counter %v, Dropped() %d; want closed=1 and 1", got, recorder.Dropped())
	}
}
