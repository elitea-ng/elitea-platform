package auditexport

// A dead-lettered batch holds no excerpt (ADR-0058 E7.2c, issue 2684): the
// dead-letter table has no content class, so every path that writes one
// removes signal.evidence.excerpt first, and the sink's copy that was sent
// keeps it.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type excerptRefusingSink struct{ sent [][]Event }

func (s *excerptRefusingSink) Name() string { return "webhook" }

func (s *excerptRefusingSink) Send(_ context.Context, events []Event) error {
	s.sent = append(s.sent, events)
	return &PermanentError{Err: errors.New("receiver answered 400"), Events: events[:1]}
}

type capturedLetters struct{ events []Event }

func (c *capturedLetters) RecordDeadLetters(_ context.Context, _ string, events []Event, _ string, _ int) error {
	c.events = append(c.events, events...)
	return nil
}

func excerptedEvent(id int64) Event {
	e := signalEvent(id, objectids.ProjectIDFromTestNumber(3), "exec-1", stepStored.String()+":outputs")
	e.EventID = "0193a000-0000-7000-8000-00000000000" + string(rune('0'+id%10))
	e.Signal.Evidence = &SignalEvidence{Ref: "token", Digest: "d", Excerpt: "masked text around " + excerptMarker}
	return e
}

func TestADeadLetteredBatchHoldsNoExcerpt(t *testing.T) {
	letters := &capturedLetters{}
	raw := &excerptRefusingSink{}
	sink := Wrap(raw, PipelineConfig{DeadLetters: letters, MaxPermanentAttempts: 1, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	events := []Event{excerptedEvent(1)}
	for range 3 {
		if err := sink.Send(context.Background(), events); err == nil {
			break
		}
	}
	if len(letters.events) == 0 {
		t.Fatal("nothing was dead-lettered")
	}
	for _, e := range letters.events {
		body, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "excerpt") || strings.Contains(string(body), excerptMarker) {
			t.Fatalf("a dead letter holds the excerpt: %s", body)
		}
		if e.Signal.Evidence == nil || e.Signal.Evidence.Ref != "token" || e.Signal.Evidence.Digest != "d" {
			t.Fatalf("the dead letter lost the reference or the digest: %+v", e.Signal.Evidence)
		}
	}
	// The receiver was sent the excerpt; stripping never changed the batch.
	if len(raw.sent) == 0 || excerptOf(raw.sent[0][0]) == "" || excerptOf(events[0]) == "" {
		t.Fatal("the sent batch lost its excerpt")
	}
}

// The recorder strips too, so a store reached any other way holds none.
func TestStripExcerptsCopies(t *testing.T) {
	events := []Event{excerptedEvent(1), signalEvent(2, objectids.ProjectIDFromTestNumber(3), "exec-1", "")}
	out := stripExcerpts(events)
	if excerptOf(out[0]) != "" || out[0].Signal.Evidence.Ref != "token" {
		t.Fatalf("not stripped: %+v", out[0].Signal.Evidence)
	}
	if excerptOf(events[0]) == "" {
		t.Fatal("stripExcerpts changed its input")
	}
	plain := []Event{signalEvent(2, objectids.ProjectIDFromTestNumber(3), "exec-1", "")}
	if got := stripExcerpts(plain); &got[0] != &plain[0] {
		t.Fatal("a batch with no excerpt was copied")
	}
}
