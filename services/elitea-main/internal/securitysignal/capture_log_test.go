package securitysignal

import (
	"bytes"
	"log"
	"log/slog"
	"testing"
)

// captureDefaultLog points the default logger at the returned buffer until
// the test ends. slog.SetDefault with a custom handler also points the log
// package at that handler, and putting the old logger back does not undo it:
// the default handler then writes through log, which writes to the handler
// of the buffer that is no longer read. So the log's output and flags are
// restored too; without that, every default log line of the rest of the
// process is lost (the chain verifier's errors in the no-content journey
// were).
func captureDefaultLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	previous, previousOut, previousFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(previousOut)
		log.SetFlags(previousFlags)
	})
	return &out
}

// A test that captures the default log leaves the process's default logging
// where it was.
func TestCapturingTheDefaultLogRestoresTheLogOutput(t *testing.T) {
	out, flags := log.Writer(), log.Flags()
	t.Run("capture", func(t *testing.T) {
		got := captureDefaultLog(t)
		slog.Error("captured line")
		if got.Len() == 0 {
			t.Fatal("the capture saw nothing")
		}
	})
	if log.Writer() != out || log.Flags() != flags {
		t.Fatalf("the log package writes to %T with flags %d after the capture, want %T with %d",
			log.Writer(), log.Flags(), out, flags)
	}
	// And a line logged now does not reach the dead buffer's handler: it
	// goes through the log package's own output again.
	var sink bytes.Buffer
	log.SetOutput(&sink)
	t.Cleanup(func() { log.SetOutput(out) })
	slog.Error("after the capture")
	if sink.Len() == 0 {
		t.Fatal("a default log line after the capture did not reach the log package's output")
	}
}
