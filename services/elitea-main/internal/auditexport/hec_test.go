package auditexport

// Unit tests of the splunk_hec format (ADR-0058 E4.7, issue 2394): the HEC
// object and the concatenated batch, the required ack field at save and at
// boot, the acknowledgement flow against the exporttest HEC mock, and the
// token never reaching a log or an error.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// hecTestToken is the token of every test: it must never appear in a log
// or an error.
const hecTestToken = "5f8e2c1a-hec-token-that-must-never-leak-77"

// hecClock is a settable clock.
type hecClock struct {
	mu sync.Mutex
	t  time.Time
}

func newHECClock() *hecClock { return &hecClock{t: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)} }

func (c *hecClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *hecClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// newHECSink builds a splunk_hec webhook to url. logs, when set, receives
// the sink's log.
func newHECSink(t *testing.T, url string, hec HECOptions, clock *hecClock, logs *bytes.Buffer) *WebhookSink {
	t.Helper()
	auth, err := WebhookAuthenticators(AuthModeHECToken, WebhookCredentials{HECToken: FixedHECToken(NewSecretValue(hecTestToken))})
	if err != nil {
		t.Fatal(err)
	}
	cfg := WebhookConfig{URL: url, Authenticators: auth, Client: allowLoopback(t), Format: FormatSplunkHEC, HEC: &hec,
		MaxAttempts: 1, Sleep: func(ctx context.Context, d time.Duration) error {
			if clock != nil {
				clock.Advance(d)
			}
			return ctx.Err()
		}}
	if clock != nil {
		cfg.Now = clock.Now
	}
	if logs != nil {
		cfg.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	sink, err := NewWebhookSink(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return sink
}

// stamped gives events delivery_seq values from 1.
func stamped(events []Event) []Event {
	for i := range events {
		v := int64(i + 1)
		events[i].DeliverySeq = &v
	}
	return events
}

// The HEC object carries time, host, source, sourcetype, index and the
// envelope event; a batch is the objects concatenated.
func TestHECObjectCarriesTheDocumentedFieldsAndABatchIsConcatenated(t *testing.T) {
	opts, err := hecOptions(map[string]any{OptionAck: AckOff, OptionHECIndex: "security"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.Source != "elitea" || opts.Sourcetype != "elitea:audit:v1" || opts.Host != DefaultHECHost {
		t.Fatalf("defaults %+v", opts)
	}
	events := stamped(testEvents(3, 10))
	encoded := make([][]byte, len(events))
	for i, e := range events {
		projected, err := opts.project(e)
		if err != nil {
			t.Fatal(err)
		}
		if encoded[i], err = json.Marshal(projected); err != nil {
			t.Fatal(err)
		}
	}
	body := hecBody{}.Write("ignored", encoded)
	if len(body) != (hecBody{}).Size(len(encoded), totalLen(encoded)) {
		t.Fatalf("Size %d != len %d", (hecBody{}).Size(len(encoded), totalLen(encoded)), len(body))
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	for i := 0; ; i++ {
		var obj map[string]json.RawMessage
		if err := dec.Decode(&obj); err != nil {
			if i != len(events) {
				t.Fatalf("decoded %d objects, want %d (%v)", i, len(events), err)
			}
			break
		}
		for _, key := range []string{"time", "host", "source", "sourcetype", "index", "event"} {
			if _, ok := obj[key]; !ok {
				t.Fatalf("object %d lacks %s: %s", i, key, body)
			}
		}
		if len(obj) != 6 {
			t.Fatalf("object %d has extra fields: %v", i, obj)
		}
		if string(obj["time"]) != "1793178000.000" || string(obj["source"]) != `"elitea"` || string(obj["sourcetype"]) != `"elitea:audit:v1"` || string(obj["index"]) != `"security"` {
			t.Fatalf("object %d: %s", i, body)
		}
		var inner Event
		if err := json.Unmarshal(obj["event"], &inner); err != nil || inner.EventID != events[i].EventID || inner.Schema != SchemaVersion {
			t.Fatalf("event %d is not the envelope event: %s", i, obj["event"])
		}
	}
	// Without an index the field is absent; source and sourcetype follow
	// the options.
	opts, _ = hecOptions(map[string]any{OptionAck: AckOff, OptionHECSource: "acme", OptionHECSourcetype: "acme:audit"})
	projected, _ := opts.project(events[0])
	raw, _ := json.Marshal(projected)
	if strings.Contains(string(raw), `"index"`) || !strings.Contains(string(raw), `"source":"acme"`) || !strings.Contains(string(raw), `"sourcetype":"acme:audit"`) {
		t.Fatalf("object %s", raw)
	}
}

// A splunk_hec sink with no ack value is refused at save (an administrator
// sink) and at boot (an operator sink, and the sink builder itself).
func TestHECSinkWithoutAckIsRefusedAtSaveAndAtBoot(t *testing.T) {
	sealer, err := NewSinkSecretSealer(vaultsealtest.Ring(vaultsealtest.Raw(0x5a)))
	if err != nil {
		t.Fatal(err)
	}
	svc := newUnitSinkService(t, sealer, true)
	token := map[string]SinkSecret{SecretHECToken: NewSinkSecret([]byte(hecTestToken))}
	for _, c := range []struct {
		name    string
		options map[string]any
		want    string
	}{
		{"no ack", map[string]any{}, "options.ack is required for format splunk_hec"},
		{"an empty ack", map[string]any{OptionAck: ""}, "options.ack must be required or off"},
		{"another ack", map[string]any{OptionAck: "on"}, "options.ack must be required or off"},
		{"a timeout with ack off", map[string]any{OptionAck: AckOff, OptionAckTimeout: "5m"}, "applies only with options.ack required"},
		{"a timeout out of bounds", map[string]any{OptionAck: AckRequired, OptionAckTimeout: "1s"}, "options.ack_timeout must be a duration"},
		{"a bad index", map[string]any{OptionAck: AckOff, OptionHECIndex: "Main Index"}, "options.index must be a Splunk index name"},
	} {
		t.Run("save: "+c.name, func(t *testing.T) {
			_, err := svc.Create(context.Background(), SinkInput{Name: "splunk", Type: SinkTypeWebhook, Format: FormatSplunkHEC,
				Target: "https://siem.acme.example/services/collector/event", Options: c.options, Secrets: token}, SinkActor{UserID: objectids.UserIDFromTestNumber(7)})
			var refusal *SinkError
			if !errors.As(err, &refusal) || refusal.Code != SinkErrInvalidDefinition || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Create: %v, want %s saying %q", err, SinkErrInvalidDefinition, c.want)
			}
			if strings.Contains(err.Error(), hecTestToken) {
				t.Fatalf("the refusal holds the token: %v", err)
			}
		})
	}
	t.Run("save: the HEC options on another format", func(t *testing.T) {
		_, err := svc.Create(context.Background(), SinkInput{Name: "a", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in",
			Options: map[string]any{OptionAck: AckOff}, Secrets: map[string]SinkSecret{SecretHMACKeys: NewSinkSecret(testHMACDocument())}}, SinkActor{UserID: objectids.UserIDFromTestNumber(7)})
		if err == nil || !strings.Contains(err.Error(), "options.ack is an option of format splunk_hec only") {
			t.Fatalf("Create: %v", err)
		}
	})
	t.Run("save: a target that is not the event endpoint", func(t *testing.T) {
		_, err := svc.Create(context.Background(), SinkInput{Name: "splunk", Type: SinkTypeWebhook, Format: FormatSplunkHEC,
			Target: "https://siem.acme.example/services/collector/raw", Options: map[string]any{OptionAck: AckOff}, Secrets: token}, SinkActor{UserID: objectids.UserIDFromTestNumber(7)})
		if err == nil || !strings.Contains(err.Error(), "the HEC event endpoint") {
			t.Fatalf("Create: %v", err)
		}
	})

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hec.token"), []byte(hecTestToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	boot := func(entry string) error {
		path := filepath.Join(t.TempDir(), "sinks.json")
		if err := os.WriteFile(path, []byte(`{"secretsDir":"`+dir+`","sinks":[`+entry+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := ConfigFromEnv(env(map[string]string{EnvSinksFile: path}))
		return err
	}
	if err := boot(`{"name":"splunk","type":"webhook","format":"splunk_hec","url":"https://splunk.example.invalid:8088/services/collector/event","hecTokenFile":"hec.token"}`); !errors.Is(err, ErrInvalidConfig) ||
		!strings.Contains(err.Error(), `sink "splunk"`) || !strings.Contains(err.Error(), "options.ack is required") {
		t.Fatalf("boot without ack: %v", err)
	}
	if err := boot(`{"name":"splunk","type":"webhook","format":"splunk_hec","url":"https://splunk.example.invalid:8088/services/collector/event","options":{"ack":"required"}}`); !errors.Is(err, ErrInvalidConfig) ||
		!strings.Contains(err.Error(), "hecTokenFile is required") {
		t.Fatalf("boot without a token file: %v", err)
	}
	if err := boot(`{"name":"splunk","type":"webhook","format":"splunk_hec","url":"https://splunk.example.invalid:8088/services/collector/event","hecTokenFile":"hec.token","options":{"ack":"required"}}`); err != nil {
		t.Fatalf("a valid operator sink: %v", err)
	}
	// The builder refuses too, whatever reached it.
	if _, err := NewWebhookSink(WebhookConfig{URL: "https://x.invalid/services/collector/event", Client: &http.Client{}, Format: FormatSplunkHEC,
		Authenticators: []Authenticator{HECTokenAuthenticator{Token: FixedHECToken(NewSecretValue(hecTestToken))}}}); err == nil || !strings.Contains(err.Error(), "options.ack") {
		t.Fatalf("NewWebhookSink without ack: %v", err)
	}
}

// With ack: off the sink sends no channel and no acknowledgement request,
// and a 200 settles the batch.
func TestHECAckOffSettlesOnHTTP200WithNoAckRequest(t *testing.T) {
	mock := exporttest.NewHECReceiver(t, hecTestToken)
	mock.AckDisabled()
	sink := newHECSink(t, mock.URL(), HECOptions{Ack: AckOff}, nil, nil)
	events := stamped(testEvents(4, 1))
	if err := sink.Send(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	if mock.AckRequests() != 0 || mock.EventRequests() != 1 || len(mock.Events()) != 4 {
		t.Fatalf("ack requests %d, event requests %d, events %d", mock.AckRequests(), mock.EventRequests(), len(mock.Events()))
	}
}

// With ack: required a batch settles only on the acknowledgement; one not
// seen within the bound is sent again on a new channel.
func TestHECAckRequiredWaitsForTheAcknowledgementAndResendsAfterTheBound(t *testing.T) {
	mock := exporttest.NewHECReceiver(t, hecTestToken)
	clock := newHECClock()
	mock.SetClock(clock.Now)
	mock.DelayAcks(3 * time.Second)
	sink := newHECSink(t, mock.URL(), HECOptions{Ack: AckRequired, AckTimeout: time.Minute}, clock, nil)
	events := stamped(testEvents(3, 1))
	slot := &ackSlot{save: func(context.Context, []byte) error { return nil }}
	if err := sink.Send(withAckSlot(context.Background(), slot), events); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if mock.AckRequests() < 2 || mock.TrueReads() != 1 {
		t.Fatalf("ack requests %d, true reads %d: want polls until the delay passed", mock.AckRequests(), mock.TrueReads())
	}

	// Withheld: the Send ends at the bound with the batch held, nothing
	// settled.
	mock.WithholdAcks()
	slot = &ackSlot{save: func(context.Context, []byte) error { return nil }}
	err := sink.Send(withAckSlot(context.Background(), slot), events)
	if !errors.Is(err, ErrAwaitingAck) || settledCount(err, len(events)) != 0 {
		t.Fatalf("withheld: %v", err)
	}
	first := slot.load()
	if first == nil || first.Count != 3 || len(first.AckIDs) != 1 {
		t.Fatalf("state %+v", first)
	}
	if strings.Contains(string(slot.state), hecTestToken) {
		t.Fatal("the persisted state holds the token")
	}
	// The next pass after the bound sends again, on a new channel.
	mock.ReleaseAcks()
	clock.Advance(time.Minute)
	if err := sink.Send(withAckSlot(context.Background(), slot), events); err != nil {
		t.Fatalf("resend: %v", err)
	}
	channels := mock.Channels()
	if len(channels) != 3 || channels[1] != first.Channel || channels[2] == first.Channel {
		t.Fatalf("channels %v", channels)
	}
	if last := slot.load(); last == nil || last.Channel == first.Channel || last.Sends != 2 {
		t.Fatalf("the resend did not use a new channel: %+v", last)
	}
	for _, e := range events {
		if mock.Delivered(e.EventID) != 3 {
			t.Fatalf("event %s delivered %d times, want 3", e.EventID, mock.Delivered(e.EventID))
		}
	}
}

// A slot that says another position holds a batch sent within the
// ack_timeout sends nothing; one past the timeout holds nothing (a position
// no relay serves any more cannot stall the sink); a failed read holds.
func TestHECAckRequiredHoldsWhileAnotherPositionIsInFlight(t *testing.T) {
	mock := exporttest.NewHECReceiver(t, hecTestToken)
	clock := newHECClock()
	sink := newHECSink(t, mock.URL(), HECOptions{Ack: AckRequired, AckTimeout: time.Minute}, clock, nil)
	slotAt := func(sentAt time.Time, err error) *ackSlot {
		return &ackSlot{others: func(context.Context) (time.Time, error) { return sentAt, err },
			save: func(context.Context, []byte) error { return nil }}
	}
	for name, slot := range map[string]*ackSlot{
		"in flight":   slotAt(clock.Now().Add(-30*time.Second), nil),
		"read failed": slotAt(time.Time{}, errors.New("db down")),
	} {
		err := sink.Send(withAckSlot(context.Background(), slot), stamped(testEvents(2, 1)))
		if !errors.Is(err, errHeldByOtherBatch) || !IsAwaitingAck(err) {
			t.Fatalf("%s: Send: %v", name, err)
		}
		if mock.EventRequests() != 0 {
			t.Fatalf("%s: event requests %d", name, mock.EventRequests())
		}
	}
	if outcome, _, msg := testOutcome(errHeldByOtherBatch); outcome != SinkTestFailed || !strings.Contains(msg, "waiting for its Splunk indexer acknowledgement") {
		t.Fatalf("test outcome %s %q", outcome, msg)
	}
	// Past the timeout: sent.
	if err := sink.Send(withAckSlot(context.Background(), slotAt(clock.Now().Add(-2*time.Minute), nil)), stamped(testEvents(2, 1))); err != nil {
		t.Fatalf("stale state: Send: %v", err)
	}
	if mock.EventRequests() != 1 {
		t.Fatalf("stale state: event requests %d", mock.EventRequests())
	}
}

// ack: required against a token without acknowledgement: Splunk answers 200
// with no ackId, so it indexed the events. The POST is not retried within
// the Send, and the sink sends nothing more until its ack_timeout passes.
func TestHECAckRequiredWithoutAckIDIsNotResent(t *testing.T) {
	mock := exporttest.NewHECReceiver(t, hecTestToken)
	mock.AckIDsOmitted()
	clock := newHECClock()
	auth, err := WebhookAuthenticators(AuthModeHECToken, WebhookCredentials{HECToken: FixedHECToken(NewSecretValue(hecTestToken))})
	if err != nil {
		t.Fatal(err)
	}
	sink, err := NewWebhookSink(WebhookConfig{URL: mock.URL(), Authenticators: auth, Client: allowLoopback(t), Format: FormatSplunkHEC,
		HEC: &HECOptions{Ack: AckRequired, AckTimeout: time.Minute}, MaxAttempts: 3, Now: clock.Now,
		Sleep: func(ctx context.Context, d time.Duration) error { clock.Advance(d); return ctx.Err() }})
	if err != nil {
		t.Fatal(err)
	}
	events := stamped(testEvents(2, 1))
	for range 2 {
		if err := sink.Send(context.Background(), events); !errors.Is(err, errHECAckDisabled) {
			t.Fatalf("Send: %v", err)
		}
		if mock.EventRequests() != 1 {
			t.Fatalf("event requests %d, want 1", mock.EventRequests())
		}
	}
	if outcome, _, msg := testOutcome(errHECAckDisabled); outcome != SinkTestFailed || !strings.Contains(msg, "indexer acknowledgement enabled") {
		t.Fatalf("test outcome %s %q", outcome, msg)
	}
	clock.Advance(time.Minute)
	_ = sink.Send(context.Background(), events)
	if mock.EventRequests() != 2 {
		t.Fatalf("after the hold: event requests %d, want 2", mock.EventRequests())
	}
}

// The token never appears in a log or an error: over a refused request, a
// transport failure, a malformed batch and a disabled acknowledgement.
func TestHECTokenNeverAppearsInALogOrAnError(t *testing.T) {
	var logs bytes.Buffer
	check := func(where string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: no error", where)
		}
		if strings.Contains(err.Error(), hecTestToken) || strings.Contains(logs.String(), hecTestToken) {
			t.Fatalf("%s: the token leaked: %v / %s", where, err, logs.String())
		}
	}
	events := stamped(testEvents(2, 1))

	// A refused request: a mock that takes another token answers 401.
	wrong := exporttest.NewHECReceiver(t, "another-token-another-token")
	err := newHECSink(t, wrong.URL(), HECOptions{Ack: AckOff}, nil, &logs).Send(context.Background(), events)
	check("refused", err)
	if wrong.AuthFailures() != 1 {
		t.Fatalf("auth failures %d", wrong.AuthFailures())
	}

	// A transport failure whose text quotes the request's headers.
	auth, _ := WebhookAuthenticators(AuthModeHECToken, WebhookCredentials{HECToken: FixedHECToken(NewSecretValue(hecTestToken))})
	sink, err := NewWebhookSink(WebhookConfig{URL: "https://splunk.example.invalid/services/collector/event", Authenticators: auth,
		Client: &http.Client{Transport: echoingTransport{}}, Format: FormatSplunkHEC, HEC: &HECOptions{Ack: AckOff}, MaxAttempts: 1,
		Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	check("transport", sink.Send(context.Background(), events))

	// A dead endpoint.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	_ = ln.Close()
	check("connection refused", newHECSink(t, "http://"+addr+"/services/collector/event", HECOptions{Ack: AckRequired}, newHECClock(), &logs).Send(context.Background(), events))

	// A malformed batch: an event whose time cannot be projected is refused
	// without a request.
	bad := stamped(testEvents(1, 1))
	bad[0].Time = "not a time"
	mock := exporttest.NewHECReceiver(t, hecTestToken)
	err = newHECSink(t, mock.URL(), HECOptions{Ack: AckOff}, nil, &logs).Send(context.Background(), bad)
	var permanent *PermanentError
	if !errors.As(err, &permanent) {
		t.Fatalf("malformed: %v", err)
	}
	check("malformed", err)

	// A mock with acknowledgement off, a sink with ack: required.
	mock.AckDisabled()
	check("ack disabled", newHECSink(t, mock.URL(), HECOptions{Ack: AckRequired}, newHECClock(), &logs).Send(context.Background(), events))

	// The token printed through its holder is redacted.
	s := NewSecretValue(hecTestToken)
	if printed := fmt.Sprintf("%v %+v %#v %s", s, s, s, s); strings.Contains(printed, hecTestToken) {
		t.Fatal("SecretValue printed the token")
	}
}

// A HEC 400 that is not about the content (an incorrect index) is not a
// content refusal: the events wait, nothing is dead-lettered.
func TestHECConfigurationRefusalIsNotPermanent(t *testing.T) {
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"text":"Incorrect index","code":7,"invalid-event-number":0}`))
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	err = newHECSink(t, "http://"+ln.Addr().String()+"/services/collector/event", HECOptions{Ack: AckOff}, nil, nil).Send(context.Background(), stamped(testEvents(2, 1)))
	var permanent *PermanentError
	if err == nil || errors.As(err, &permanent) || !strings.Contains(err.Error(), "HEC code 7: receiver answered 400") {
		t.Fatalf("Send: %v", err)
	}
}

// The token file: read at build, white space trimmed, refused when empty,
// and the error names the file, never the content.
func TestHECTokenFileIsCheckedAndNeverQuoted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hec.token")
	if err := os.WriteFile(path, []byte("  "+hecTestToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := FileHECTokenSource(path, "the token file", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := src(context.Background()); got.Reveal() != hecTestToken {
		t.Fatal("the token was not trimmed")
	}
	if err := os.WriteFile(path, []byte("a b "+hecTestToken), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = FileHECTokenSource(path, "the token file", nil)
	if !errors.Is(err, ErrInvalidConfig) || strings.Contains(err.Error(), hecTestToken) || !strings.Contains(err.Error(), "the token file") {
		t.Fatalf("bad token file: %v", err)
	}
}

// The acknowledgement endpoint is derived from the event endpoint.
func TestHECAckURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://h:8088/services/collector/event":     "https://h:8088/services/collector/ack",
		"https://h:8088/services/collector/event/":    "https://h:8088/services/collector/ack",
		"https://h/x/services/collector":              "https://h/x/services/collector/ack",
		"https://h:8088/services/collector/event/1.0": "https://h:8088/services/collector/ack",
	} {
		if got, err := hecAckURL(in); err != nil || got != want {
			t.Fatalf("%s: %q, %v", in, got, err)
		}
	}
	if _, err := hecAckURL("https://h/services/collector/raw"); err == nil {
		t.Fatal("the raw endpoint was accepted")
	}
}

// splunk_hec is built in: Build never asks for its projection, so a
// deployment with export on boots once the ocsf projection is installed.
func TestMissingWebhookFormatsNeverNamesSplunkHEC(t *testing.T) {
	for _, name := range missingWebhookFormats() {
		if name == FormatSplunkHEC {
			t.Fatal("splunk_hec is reported as a format with no projection installed")
		}
	}
}
