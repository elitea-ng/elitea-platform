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

// Every reason's series is exported at 0 before the first loss, so an alert
// on increase() fires on that first loss.
func TestEveryDropReasonIsExportedAtZeroFromTheStart(t *testing.T) {
	_, reader, _ := newTestRecorder(t, &fakeSender{})
	got := droppedSeries(t, reader)
	if len(got) != len(dropReasons) {
		t.Fatalf("series %v, want one per reason %v", got, dropReasons)
	}
	for _, reason := range dropReasons {
		if n, ok := got[reason]; !ok || n != 0 {
			t.Fatalf("series %v: %s must exist at 0", got, reason)
		}
	}
}

// Close returns only once the worker has stopped, so a process that exits
// after Close does not cut the final drain short.
func TestCloseReturnsAfterTheWorkerHasStopped(t *testing.T) {
	recorder, _, _ := newTestRecorder(t, &fakeSender{})
	if err := recorder.Close(boundedContext(t)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-recorder.stopped:
	default:
		t.Fatal("Close returned while the worker was still running")
	}
}

// Records racing Close are each either written or counted, never parked in
// the queue unseen: stored plus dropped is every event recorded. Concurrent
// Close calls all return nil once the writer has stopped.
func TestEveryEventRecordedAroundCloseIsWrittenOrCounted(t *testing.T) {
	sender := &fakeSender{}
	recorder, _, _ := newTestRecorder(t, sender)
	const writers, each = 8, 200
	start := make(chan struct{})
	finished := make(chan struct{}, writers)
	for range writers {
		go func() {
			<-start
			for range each {
				recorder.Record(context.Background(), Event{EventType: EventTypeAPI, Action: "POST /race"})
			}
			finished <- struct{}{}
		}()
	}
	closed := make(chan error, 2)
	close(start)
	for range 2 {
		go func() { closed <- recorder.Close(boundedContext(t)) }()
	}
	for range 2 {
		if err := <-closed; err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
	for range writers {
		<-finished
	}
	// The worker has stopped (Close waited for it); stored is final.
	if got := int64(sender.stored) + recorder.Dropped(); got != writers*each {
		t.Fatalf("stored %d + dropped %d = %d, want %d", sender.stored, recorder.Dropped(), got, writers*each)
	}
}
