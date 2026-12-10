package securitysignal_test

// The flood leg of the content exit journey, the Main half (ADR-0058
// decision 4, "A flood must not bury a detection", and the Verification row
// "Flood"; E1.22 #2655, gap 2 of #3444).
//
// The gateway half (services/elitea-llm-gateway/internal/llmproxy/
// content_exit_journey_flood_test.go) served 100 000 rate-limit refusals of
// user C through the real chat handler while a worker run of user B carried
// a prompt injection the classifier blocked, and pinned what the publisher
// sent: the refusals folded to one message per second, and the injection's
// own signal. Here those bytes are published as the gateway onto a volume
// stream with a small byte limit: the folded refusals first, then copies of
// them (fresh event ids, the fixture's key) until the stream refuses, and
// on while the injection travels. The injection must reach the OTLP and the
// webhook receivers within 30 seconds of its publish.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

const (
	floodInjection   = "flood blocked tool result content.prompt_injection"
	floodRefusalName = "flood refusal "
	// The gateway's flood: its refusal count and the fold's bound on the
	// messages that reach Main (one per second of the flood).
	gatewayFloodRefusals = 100_000
	gatewayFloodMessages = 10
)

// floodRefusals are the journey's folded refusals, in fold order.
func (j *contentJourney) floodRefusals(t *testing.T) []journeyMessage {
	t.Helper()
	var out []journeyMessage
	for i := 1; ; i++ {
		m, ok := j.messages[fmt.Sprintf("%s%02d resource.rate_limited", floodRefusalName, i)]
		if !ok {
			break
		}
		out = append(out, m)
	}
	var total int64
	for _, m := range out {
		var body struct {
			Type   string `json:"type"`
			UserID int64  `json:"user_id"`
			Count  int64  `json:"count"`
		}
		if err := json.Unmarshal([]byte(m.Body), &body); err != nil {
			t.Fatal(err)
		}
		if body.Type != "resource.rate_limited" || body.Count < 1 {
			t.Fatalf("flood message %s: %s of count %d", m.Name, body.Type, body.Count)
		}
		total += body.Count
	}
	if len(out) == 0 || len(out) > gatewayFloodMessages || total != gatewayFloodRefusals {
		t.Fatalf("the fixture's flood is %d messages standing for %d refusals; want at most %d standing for %d: regenerate it from the gateway half",
			len(out), total, gatewayFloodMessages, gatewayFloodRefusals)
	}
	return out
}

func TestContentExitFloodLegABlockedInjectionReachesBothSinks(t *testing.T) {
	j := newContentJourneyOn(t, siemOn, map[string]string{"NATS_SIGNALS_VOLUME_MAX_BYTES": fmt.Sprint(16 * 1024)})
	refusals := j.floodRefusals(t)
	injection, ok := j.messages[floodInjection]
	if !ok || !strings.Contains(injection.Body, `"type":"content.prompt_injection"`) || !strings.Contains(injection.Body, `"disposition":"blocked"`) {
		t.Fatalf("the shared fixture has no blocked prompt injection %q: regenerate it from the gateway half", floodInjection)
	}
	// The journey's clock past the flood's second (the drains terminate a
	// signal from the future).
	j.advance()
	j.advance()

	publish := func(n int) error {
		m := refusals[n%len(refusals)]
		msg := m.msg()
		if n >= len(refusals) {
			msg = securitysignal.ResignedCopyForTest(t, m.Subject, m.KeyID, m.Body)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := j.gw.PublishMsg(ctx, msg)
		return err
	}
	// The gateway's folded flood, then more of it until the volume stream
	// refuses (discard new): it stays full, draining does not free it.
	for n := range refusals {
		if err := publish(n); err != nil {
			t.Fatalf("the volume stream refused the gateway's folded flood message %d before it was full: %v", n+1, err)
		}
	}
	full := false
	sent := len(refusals)
	for ; sent < 4096 && !full; sent++ {
		full = publish(sent) != nil
	}
	if !full {
		t.Fatal("the volume stream never refused a publish; its byte limit is not in effect")
	}

	ctx, cancel := context.WithCancel(context.Background())
	var (
		wg                sync.WaitGroup
		refused, accepted atomic.Int64
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for n := sent; ctx.Err() == nil; n++ {
			if publish(n) != nil {
				refused.Add(1)
			} else {
				accepted.Add(1)
			}
		}
	}()
	defer func() { cancel(); wg.Wait() }()

	since, ids := j.publish(t, floodInjection)
	j.siem.requireDelivered(t, since, ids...)
	took := time.Since(since)
	cancel()
	wg.Wait()
	if took > siemBound {
		t.Fatalf("the injection reached both sinks %v after its publish, over the %v bound", took, siemBound)
	}
	if refused.Load() == 0 || accepted.Load() != 0 {
		t.Fatalf("while the injection travelled the volume stream refused %d and accepted %d flood messages; want it full and refusing",
			refused.Load(), accepted.Load())
	}
	row := j.ledger(t, ids[0])
	if row.Signal.Type != securitysignal.TypePromptInjection || row.Signal.Disposition != "blocked" || row.Actor.ID != j.surrogate(t, journeyReader) {
		t.Fatalf("ledger: %s %s actor %+v; want the reader's blocked prompt injection", row.Signal.Type, row.Signal.Disposition, row.Actor)
	}
	for sink, events := range j.sinkEvents(t) {
		e := eventOf(events, ids[0])
		if e == nil {
			t.Fatalf("%s: the injection is missing", sink)
		}
		if run := field(e, "correlation", "correlation_id"); run != "exec-flood-injection" {
			t.Errorf("%s: run %v, want exec-flood-injection", sink, run)
		}
	}
	t.Logf("flood: %d folded messages for %d refusals, the injection reached both sinks %v after its publish; %d flood messages refused meanwhile",
		len(refusals), gatewayFloodRefusals, took, refused.Load())
}
