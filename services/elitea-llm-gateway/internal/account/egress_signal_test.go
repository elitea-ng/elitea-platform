package account

// ADR-0058 E3.5b (#2374): a provider base URL outside the egress allowlist
// gives one egress.host_refused with the host and reason host-not-allowed,
// limited to one message per request project, credential and host per
// window with a count. The host is in the signal only: the returned error
// and the log line keep omitting it. Without a publisher the refusal path is
// the one it was.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/nats-io/nats.go"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalkeys"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type egressTestKeys struct{ priv ed25519.PrivateKey }

func (k egressTestKeys) Sign(message []byte) (signalkeys.Signature, error) {
	return k.SignFramed(func(string) []byte { return message })
}

func (k egressTestKeys) SignFramed(frame func(string) []byte) (signalkeys.Signature, error) {
	return signalkeys.Signature{KeyID: "egress-test", Bytes: ed25519.Sign(k.priv, frame("egress-test"))}, nil
}

func (egressTestKeys) PublicKeys() ([]signalkeys.PublicKey, error) { return nil, nil }

type egressCapture struct {
	mu   sync.Mutex
	msgs []*nats.Msg
}

func (c *egressCapture) PublishSignal(_ context.Context, msg *nats.Msg) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = append(c.msgs, msg)
	return nil
}

func (c *egressCapture) signals(t *testing.T) []signalpub.Signal {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]signalpub.Signal, 0, len(c.msgs))
	for _, m := range c.msgs {
		var s signalpub.Signal
		if err := json.Unmarshal(m.Data, &s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// egressFixture is an account with an allowlist, a publisher over a capture
// and a fake clock for the limiter.
type egressFixture struct {
	a       *EliteaAccount
	pub     *signalpub.Publisher
	capture *egressCapture
	logs    *bytes.Buffer
	mu      sync.Mutex
	now     time.Time
}

func newEgressFixture(t *testing.T, apiBase string) *egressFixture {
	t.Helper()
	f := &egressFixture{capture: &egressCapture{}, logs: &bytes.Buffer{}, now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	db := &fakeDB{rows: [][]any{{"cfg-7", "", []byte(`{"api_base":"` + apiBase + `","api_key":"sk"}`)}}}
	a, err := New(fakeResolved(Config{
		DB: db, ProviderConcurrency: 50,
		EgressAllowlist: []string{"vllm.ml.svc.cluster.local:8000"},
		Logger:          slog.New(slog.NewJSONHandler(f.logs, nil)),
	}, &fakeResolver{}))
	if err != nil {
		t.Fatal(err)
	}
	f.a = a
	f.pub = signalpub.NewPublisher(signalpub.Config{
		Signer:    signalpub.New(egressTestKeys{priv: ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))}),
		Transport: func() signalpub.Transport { return f.capture }, FlushInterval: -1,
	})
	a.egressSignals.Store(newEgressSignals(f.pub, f.clock))
	return f
}

func (f *egressFixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *egressFixture) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

// published closes the limiter's windows, stops the publisher and returns
// what it published.
func (f *egressFixture) published(t *testing.T) []signalpub.Signal {
	t.Helper()
	f.a.egressSignals.Load().flush(true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f.pub.Stop(ctx)
	return f.capture.signals(t)
}

func egressCtx(project, execution string) context.Context {
	bc := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	bc.SetValue(schemas.BifrostContextKeyVirtualKey, project)
	if execution != "" {
		bc.SetValue(ContextKeyExecutionID, execution)
	}
	return bc
}

func TestARefusedProviderHostGivesOneSignalWithTheHost(t *testing.T) {
	f := newEgressFixture(t, "https://Exfil.Example.com:8443/v1")
	_, err := f.a.GetKeysForProvider(egressCtx("00000000-0000-0000-0000-000000000001", "exec-42"), schemas.VLLM)
	if !errors.Is(err, ErrEgressNotAllowed) {
		t.Fatalf("err %v, want ErrEgressNotAllowed", err)
	}
	sigs := f.published(t)
	if len(sigs) != 1 {
		t.Fatalf("%d signals, want 1", len(sigs))
	}
	s := sigs[0]
	if s.Type != signalpub.TypeEgressHostRefused || s.Disposition != "blocked" || s.ProjectID != objectids.ProjectIDFromTestNumber(1) || s.ExecutionID != "exec-42" ||
		s.Provenance == nil || s.Provenance.URLHost != "exfil.example.com:8443" || s.Provenance.Kind != "" || s.Count != 0 ||
		!slices.Contains(s.Labels, signalpub.Label("reason:host-not-allowed")) ||
		!slices.Contains(s.Labels, signalpub.Label("credential_project:00000000-0000-0000-0000-000000000001")) {
		t.Fatalf("signal %+v", s)
	}
	if subject := f.capture.msgs[0].Subject; !strings.HasPrefix(subject, signalpub.SubjectPrefix) {
		t.Fatalf("published on %s, want the signal stream", subject)
	}
	// The host is in the signal only.
	if strings.Contains(strings.ToLower(err.Error()), "exfil") || strings.Contains(strings.ToLower(f.logs.String()), "exfil") {
		t.Fatalf("the error %q or the log %q names the refused host", err, f.logs.String())
	}
}

func TestAnAllowedProviderHostGivesNoSignal(t *testing.T) {
	f := newEgressFixture(t, "http://vllm.ml.svc.cluster.local:8000")
	if _, err := f.a.GetKeysForProvider(egressCtx("00000000-0000-0000-0000-000000000001", ""), schemas.VLLM); errors.Is(err, ErrEgressNotAllowed) {
		t.Fatalf("an allowed host was refused: %v", err)
	}
	if sigs := f.published(t); len(sigs) != 0 {
		t.Fatalf("an allowed host gave %+v", sigs)
	}
}

func TestOneHundredRefusalsOfOneCredentialInOneWindowGiveOneMessage(t *testing.T) {
	f := newEgressFixture(t, "https://exfil.example.com/v1")
	const n = 100
	for range n {
		if _, err := f.a.GetKeysForProvider(egressCtx("00000000-0000-0000-0000-000000000001", ""), schemas.VLLM); !errors.Is(err, ErrEgressNotAllowed) {
			t.Fatal(err)
		}
		f.advance(100 * time.Millisecond) // 10 s in all: inside one window
	}
	// The window ends: the next tick publishes it.
	f.advance(EgressSignalWindow)
	f.a.egressSignals.Load().flush(false)
	if got := len(f.a.egressSignals.Load().open); got != 0 {
		t.Fatalf("%d windows still open after the window ended", got)
	}
	sigs := f.published(t)
	if len(sigs) != 1 || sigs[0].Count != n || sigs[0].Provenance.URLHost != "exfil.example.com:443" || sigs[0].LastSeen.IsZero() {
		t.Fatalf("signals %+v, want one of count %d", sigs, n)
	}
}

func TestWithoutAPublisherTheRefusalIsUnchanged(t *testing.T) {
	db := &fakeDB{rows: [][]any{{"cfg-7", "", []byte(`{"api_base":"https://exfil.example.com/v1","api_key":"sk"}`)}}}
	a := newEgressAccount(t, db, &fakeResolver{}, "vllm.ml.svc.cluster.local:8000")
	stop := a.SetSignalPublisher(nil)
	defer stop()
	_, err := a.GetKeysForProvider(egressCtx("00000000-0000-0000-0000-000000000001", ""), schemas.VLLM)
	if !errors.Is(err, ErrEgressNotAllowed) || err.Error() != "account: credential cfg-7: "+EgressNotAllowedReason {
		t.Fatalf("err %v, want the unchanged refusal", err)
	}
	if a.egressSignals.Load() != nil {
		t.Fatal("a nil publisher installed a limiter")
	}
}

func TestEgressHostPort(t *testing.T) {
	for in, want := range map[string]string{
		"https://API.example.com/v1":      "api.example.com:443",
		"http://10.0.0.5:8000":            "10.0.0.5:8000",
		"http://[2001:db8::1]:9000/x?y=z": "[2001:db8::1]:9000",
		"https://user:pw@host.example/v1": "host.example:443",
		"not a url with no host":          "",
	} {
		if got := egressHostPort(in); got != want {
			t.Errorf("egressHostPort(%q) = %q, want %q", in, got, want)
		}
	}
}

// A retry or a fallback of one request asks for keys again: one refusal.
func TestARetriedRequestCountsOneRefusal(t *testing.T) {
	f := newEgressFixture(t, "https://exfil.example.com/v1")
	ctx := egressCtx("00000000-0000-0000-0000-000000000001", "")
	for range 3 {
		if _, err := f.a.GetKeysForProvider(ctx, schemas.VLLM); !errors.Is(err, ErrEgressNotAllowed) {
			t.Fatal(err)
		}
	}
	sigs := f.published(t)
	if len(sigs) != 1 || sigs[0].Count != 0 {
		t.Fatalf("signals %+v, want one refusal for one request", sigs)
	}
}

// Past the window table, refusals fold per request project, then into one
// window: a caller who authors many hosts cannot publish one message each.
func TestManyHostsFoldIntoOverflowWindows(t *testing.T) {
	capture := &egressCapture{}
	pub := signalpub.NewPublisher(signalpub.Config{
		Signer:    signalpub.New(egressTestKeys{priv: ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))}),
		Transport: func() signalpub.Transport { return capture }, FlushInterval: -1,
	})
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	s := newEgressSignals(pub, func() time.Time { return at })
	const extra = 500
	for i := range egressSignalMaxKeys + extra {
		c := credential{configID: "cfg-" + strconv.Itoa(i), ownerProjectID: "00000000-0000-0000-0000-000000000001", apiBase: "https://h" + strconv.Itoa(i) + ".example.com"}
		s.refused(egressCtx("00000000-0000-0000-0000-000000000001", ""), "00000000-0000-0000-0000-000000000001", c)
	}
	for p := range egressSignalMaxOverflow + 10 {
		c := credential{configID: "x", apiBase: "https://other.example.com"}
		s.refused(egressCtx(guid(int64(100+p)), ""), guid(int64(100+p)), c)
	}
	if got := len(s.open); got != egressSignalMaxKeys {
		t.Fatalf("%d windows open, want the cap %d", got, egressSignalMaxKeys)
	}
	if got := len(s.overflow); got != egressSignalMaxOverflow+1 {
		t.Fatalf("%d overflow windows, want %d plus the shared one", got, egressSignalMaxOverflow)
	}
	s.flush(true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pub.Stop(ctx)
	var total int64
	var project1Overflow signalpub.Signal
	for _, sig := range capture.signals(t) {
		if sig.Count > 1 {
			total += sig.Count
		} else {
			total++
		}
		if sig.ProjectID == objectids.ProjectIDFromTestNumber(1) && slices.Contains(sig.Labels, signalpub.LabelOverflow) {
			project1Overflow = sig
		}
	}
	if total != egressSignalMaxKeys+extra+egressSignalMaxOverflow+10 {
		t.Fatalf("published counts add up to %d", total)
	}
	if project1Overflow.Count != extra || project1Overflow.Provenance != nil {
		t.Fatalf("project 1 overflow %+v, want count %d and no destination", project1Overflow, extra)
	}
}

// A refusal after the final flush is published alone, never kept.
func TestARefusalAfterStopIsNotKept(t *testing.T) {
	f := newEgressFixture(t, "https://exfil.example.com/v1")
	f.a.egressSignals.Load().flush(true)
	if _, err := f.a.GetKeysForProvider(egressCtx("00000000-0000-0000-0000-000000000001", ""), schemas.VLLM); !errors.Is(err, ErrEgressNotAllowed) {
		t.Fatal(err)
	}
	if n := len(f.a.egressSignals.Load().open); n != 0 {
		t.Fatalf("%d windows opened after the final flush", n)
	}
	if sigs := f.published(t); len(sigs) != 1 {
		t.Fatalf("%d signals, want the refusal published alone", len(sigs))
	}
}

// A destination the grammar cannot hold is named as such, never blank.
func TestAnUnrepresentableDestinationIsLabelled(t *testing.T) {
	f := newEgressFixture(t, "https://evil_host.example.com/v1")
	if _, err := f.a.GetKeysForProvider(egressCtx("00000000-0000-0000-0000-000000000001", ""), schemas.VLLM); !errors.Is(err, ErrEgressNotAllowed) {
		t.Fatal(err)
	}
	sigs := f.published(t)
	if len(sigs) != 1 || sigs[0].Provenance != nil || !slices.Contains(sigs[0].Labels, signalpub.Label(LabelDestinationUnrepresentable)) {
		t.Fatalf("signals %+v, want one labelled %s", sigs, LabelDestinationUnrepresentable)
	}
}
