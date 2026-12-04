package securitysignal_test

// ADR-0058 E1.3 (#2344): Main refuses a gateway signal message that is not
// signed by a gateway key it holds, before decode, and counts the refusal by
// reason. The keys are the fixed-seed test keys of
// keys/testdata/key-formats.json, loaded through the real key source of
// E0.14a (#2560); the frames are testdata/signed-frames.json, which the
// gateway's signer test (services/elitea-llm-gateway/internal/signalpub)
// reads too.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

const framesFile = "testdata/signed-frames.json"

type frameCase struct {
	Name        string `json:"name"`
	KeyID       string `json:"key_id"`
	Subject     string `json:"subject"`
	EventID     string `json:"event_id"`
	Body        string `json:"body_base64"`
	Framed      string `json:"framed_hex"`
	Signature   string `json:"signature_header"`
	NewestSigns bool   `json:"newest_signs"`
}

type framesDoc struct {
	KeyFormatsFile  string      `json:"key_formats_file"`
	PrivateKeysCase string      `json:"private_keys_case"`
	PublicKeysCase  string      `json:"public_keys_case"`
	Cases           []frameCase `json:"cases"`
}

func (c frameCase) body(t *testing.T) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(c.Body)
	if err != nil {
		t.Fatalf("%s: body_base64: %v", c.Name, err)
	}
	return b
}

func (c frameCase) header() map[string][]string {
	return map[string][]string{
		securitysignal.HeaderEventID:        {c.EventID},
		securitysignal.HeaderSignatureKeyID: {c.KeyID},
		securitysignal.HeaderSignature:      {c.Signature},
	}
}

// readFrames reads the shared case file and the two key cases it names. A
// missing file fails the test: it pins the framing in two Go modules.
func readFrames(t *testing.T) (doc framesDoc, private, public string) {
	t.Helper()
	raw, err := os.ReadFile(framesFile)
	if err != nil {
		t.Fatalf("the shared frame case file is required: %v", err)
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("the frame case file has no cases")
	}
	formats, err := os.ReadFile(filepath.Join(filepath.Dir(framesFile), doc.KeyFormatsFile))
	if err != nil {
		t.Fatalf("the key format case file is required: %v", err)
	}
	var kf struct {
		Cases []struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(formats, &kf); err != nil {
		t.Fatal(err)
	}
	for _, c := range kf.Cases {
		switch c.Name {
		case doc.PrivateKeysCase:
			private = c.Content
		case doc.PublicKeysCase:
			public = c.Content
		}
	}
	if private == "" || public == "" {
		t.Fatalf("key-formats.json has no case %q or %q", doc.PrivateKeysCase, doc.PublicKeysCase)
	}
	return doc, private, public
}

// gatewayKeys loads the gateway public keys through Main's key source.
func gatewayKeys(t *testing.T, content string) *keys.Set {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gateway-public.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	set := keys.Load(keys.Config{Logger: discardLogger(), Lookup: func(name string) (string, bool) {
		if name == keys.GatewayPublicKeysFileEnv {
			return path, true
		}
		return "", false
	}})
	if _, err := set.GatewayVerifyKeys(); err != nil {
		t.Fatalf("the public keys case does not load: %v", err)
	}
	return set
}

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)) }

type harness struct {
	v      *securitysignal.SignatureVerifier
	reader *sdkmetric.ManualReader
	logs   *syncBuffer
	clock  *fakeClock
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newHarness(src securitysignal.GatewayKeySource) *harness {
	h := &harness{reader: sdkmetric.NewManualReader(), logs: &syncBuffer{}, clock: &fakeClock{t: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}}
	h.v = securitysignal.NewSignatureVerifier(securitysignal.VerifierConfig{
		Keys:   src,
		Meter:  sdkmetric.NewMeterProvider(sdkmetric.WithReader(h.reader)).Meter("test"),
		Logger: slog.New(slog.NewJSONHandler(h.logs, nil)),
		Now:    h.clock.now,
	})
	return h
}

// counter returns the points of a counter by its reason label ("" for an
// unlabelled counter).
func (h *harness) counter(t *testing.T, name string) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := h.reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if m.Name != name || !ok {
				continue
			}
			for _, p := range sum.DataPoints {
				r, _ := p.Attributes.Value("reason")
				out[r.AsString()] += p.Value
			}
		}
	}
	return out
}

const (
	refusedMetric  = "elitea.security_signal.signature_refused"
	verifiedMetric = "elitea.security_signal.signature_verified"
)

// TestSignedFramesConformance: the framed bytes and the signatures of the
// shared case file. Main frames the same bytes, the fixed-seed private keys
// produce exactly the recorded signatures (Ed25519 is deterministic), and
// the public keys verify every case, the retiring key of a rotation too.
func TestSignedFramesConformance(t *testing.T) {
	doc, private, public := readFrames(t)
	privs, err := keys.ParsePrivate([]byte(private))
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(gatewayKeys(t, public))
	for _, c := range doc.Cases {
		body := c.body(t)
		framed := securitysignal.FrameSignedBytes(c.KeyID, c.Subject, c.EventID, body)
		if got := hex.EncodeToString(framed); got != c.Framed {
			t.Errorf("%s: framed bytes\n got %s\nwant %s", c.Name, got, c.Framed)
		}
		var signed bool
		for _, k := range privs {
			if k.ID != c.KeyID {
				continue
			}
			signed = true
			if got := securitysignal.SignatureScheme + ":" + base64.StdEncoding.EncodeToString(ed25519.Sign(k.Key, framed)); got != c.Signature {
				t.Errorf("%s: the fixed-seed key %s signs %s, the case file records %s", c.Name, k.ID, got, c.Signature)
			}
		}
		if !signed {
			t.Errorf("%s: no private key %q in the key case", c.Name, c.KeyID)
		}
		keyID, err := h.v.Verify(context.Background(), c.Subject, c.header(), body)
		if err != nil || keyID != c.KeyID {
			t.Errorf("%s: Verify = %q, %v; want %q", c.Name, keyID, err, c.KeyID)
		}
	}
	if got := h.counter(t, verifiedMetric)[""]; got != int64(len(doc.Cases)) {
		t.Errorf("verified counter %d, want %d", got, len(doc.Cases))
	}
	if got := h.counter(t, refusedMetric); len(got) != 0 {
		t.Errorf("nothing may be refused: %v", got)
	}
}

// signWith signs a message the way the gateway does, with any key.
func signWith(key ed25519.PrivateKey, keyID, subject, eventID string, body []byte) map[string][]string {
	sig := ed25519.Sign(key, securitysignal.FrameSignedBytes(keyID, subject, eventID, body))
	return map[string][]string{
		securitysignal.HeaderEventID:        {eventID},
		securitysignal.HeaderSignatureKeyID: {keyID},
		securitysignal.HeaderSignature:      {securitysignal.SignatureScheme + ":" + base64.StdEncoding.EncodeToString(sig)},
	}
}

func withHeader(h map[string][]string, name string, values ...string) map[string][]string {
	out := maps.Clone(h)
	if values == nil {
		delete(out, name)
	} else {
		out[name] = values
	}
	return out
}

// TestChangedByteIsRefusedAndCounted: a changed byte in the body, the
// subject, the event id or the key id, an unknown key id, another key, a
// missing header and a wrong scheme are each refused with their reason, and
// the refusal counter moves by reason.
func TestChangedByteIsRefusedAndCounted(t *testing.T) {
	doc, _, public := readFrames(t)
	c := doc.Cases[0]
	body := c.body(t)
	_, stranger, _ := ed25519.GenerateKey(rand.Reader)

	changedBody := bytes.Clone(body)
	changedBody[0] ^= 0x01
	otherHeld := "sign-a"
	if c.KeyID == otherHeld {
		otherHeld = "sign-b"
	}
	sig := c.header()[securitysignal.HeaderSignature][0]
	rawSig, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(sig, securitysignal.SignatureScheme+":"))

	cases := []struct {
		name    string
		subject string
		header  map[string][]string
		body    []byte
		reason  string
	}{
		{"one body byte changed", c.Subject, c.header(), changedBody, securitysignal.SignatureBad},
		{"one body byte appended", c.Subject, c.header(), append(bytes.Clone(body), ' '), securitysignal.SignatureBad},
		{"the subject changed", c.Subject + "x", c.header(), body, securitysignal.SignatureBad},
		{"another subject of the stream", "gateway.security.signal.v1.other", c.header(), body, securitysignal.SignatureBad},
		{"the event id changed", c.Subject, withHeader(c.header(), securitysignal.HeaderEventID, c.EventID[:len(c.EventID)-1]+"0"), body, securitysignal.SignatureBad},
		{"the key id changed to the other held key", c.Subject, withHeader(c.header(), securitysignal.HeaderSignatureKeyID, otherHeld), body, securitysignal.SignatureBad},
		{"an unknown key id", c.Subject, withHeader(c.header(), securitysignal.HeaderSignatureKeyID, "sign-z"), body, securitysignal.SignatureUnknownKey},
		{"another key under a held key id", c.Subject, signWith(stranger, c.KeyID, c.Subject, c.EventID, body), body, securitysignal.SignatureBad},
		{"one signature byte changed", c.Subject, withHeader(c.header(), securitysignal.HeaderSignature,
			securitysignal.SignatureScheme+":"+base64.StdEncoding.EncodeToString(append([]byte{rawSig[0] ^ 0x80}, rawSig[1:]...))), body, securitysignal.SignatureBad},
		{"no signature header", c.Subject, withHeader(c.header(), securitysignal.HeaderSignature), body, securitysignal.SignatureUnsigned},
		{"no key id header", c.Subject, withHeader(c.header(), securitysignal.HeaderSignatureKeyID), body, securitysignal.SignatureUnsigned},
		{"no headers at all", c.Subject, nil, body, securitysignal.SignatureUnsigned},
		{"an empty signature", c.Subject, withHeader(c.header(), securitysignal.HeaderSignature, ""), body, securitysignal.SignatureUnsigned},
		{"no event id", c.Subject, withHeader(c.header(), securitysignal.HeaderEventID), body, securitysignal.SignatureMalformed},
		{"two event ids", c.Subject, withHeader(c.header(), securitysignal.HeaderEventID, c.EventID, c.EventID), body, securitysignal.SignatureMalformed},
		{"two signatures", c.Subject, withHeader(c.header(), securitysignal.HeaderSignature, sig, sig), body, securitysignal.SignatureMalformed},
		{"a wrong scheme", c.Subject, withHeader(c.header(), securitysignal.HeaderSignature, "rsa:"+strings.TrimPrefix(sig, securitysignal.SignatureScheme+":")), body, securitysignal.SignatureMalformed},
		{"no scheme", c.Subject, withHeader(c.header(), securitysignal.HeaderSignature, strings.TrimPrefix(sig, securitysignal.SignatureScheme+":")), body, securitysignal.SignatureMalformed},
		{"a signature that is not base64", c.Subject, withHeader(c.header(), securitysignal.HeaderSignature, securitysignal.SignatureScheme+":!!"), body, securitysignal.SignatureMalformed},
		{"a short signature", c.Subject, withHeader(c.header(), securitysignal.HeaderSignature, securitysignal.SignatureScheme+":"+base64.StdEncoding.EncodeToString(rawSig[:63])), body, securitysignal.SignatureMalformed},
		{"a key id with a line break", c.Subject, withHeader(c.header(), securitysignal.HeaderSignatureKeyID, c.KeyID+"\n"), body, securitysignal.SignatureMalformed},
		{"an event id with a line break", c.Subject, withHeader(c.header(), securitysignal.HeaderEventID, c.EventID+"\n"), body, securitysignal.SignatureMalformed},
	}
	h := newHarness(gatewayKeys(t, public))
	want := map[string]int64{}
	for _, tc := range cases {
		keyID, err := h.v.Verify(context.Background(), tc.subject, tc.header, tc.body)
		if got := securitysignal.SignatureReason(err); got != tc.reason || keyID != "" {
			t.Errorf("%s: Verify = %q, %v (reason %q); want a refusal with reason %q", tc.name, keyID, err, got, tc.reason)
		}
		want[tc.reason]++
	}
	if got := h.counter(t, refusedMetric); !maps.Equal(got, want) {
		t.Errorf("refusal counter by reason %v, want %v", got, want)
	}
	gotCounts := map[string]int64{}
	for r, n := range h.v.RefusedCounts() {
		gotCounts[r] = int64(n)
	}
	if !maps.Equal(gotCounts, want) {
		t.Errorf("RefusedCounts %v, want %v", gotCounts, want)
	}
	if got := h.counter(t, verifiedMetric)[""]; got != 0 {
		t.Errorf("verified counter %d, want 0", got)
	}
}

// TestRotationAcceptsBothKeysAndRefusesAThird: with the two public keys of
// a rotation, a message signed by the old key and one signed by the new key
// verify; one signed by a third key is refused (its id is not held).
func TestRotationAcceptsBothKeysAndRefusesAThird(t *testing.T) {
	doc, private, public := readFrames(t)
	privs, err := keys.ParsePrivate([]byte(private))
	if err != nil || len(privs) != 2 {
		t.Fatalf("the private keys case must hold the two keys of a rotation: %v", err)
	}
	h := newHarness(gatewayKeys(t, public))
	c := doc.Cases[0]
	body := c.body(t)
	for _, k := range privs {
		if keyID, err := h.v.Verify(context.Background(), c.Subject, signWith(k.Key, k.ID, c.Subject, c.EventID, body), body); err != nil || keyID != k.ID {
			t.Errorf("key %s of the rotation: Verify = %q, %v", k.ID, keyID, err)
		}
	}
	_, third, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := h.v.Verify(context.Background(), c.Subject, signWith(third, "sign-c", c.Subject, c.EventID, body), body); securitysignal.SignatureReason(err) != securitysignal.SignatureUnknownKey {
		t.Errorf("a third key: %v, want %s", err, securitysignal.SignatureUnknownKey)
	}
	if got := h.counter(t, verifiedMetric)[""]; got != 2 {
		t.Errorf("verified %d, want 2", got)
	}
}

// TestNoGatewayKeyRefusesWithoutCrashing: with no gateway public key (the
// variable unset, or no key source at all) a signed message is refused as
// key_missing, an unsigned one as unsigned, and nothing panics.
func TestNoGatewayKeyRefusesWithoutCrashing(t *testing.T) {
	doc, _, _ := readFrames(t)
	c := doc.Cases[0]
	body := c.body(t)
	unconfigured := keys.Load(keys.Config{Logger: discardLogger()})
	for name, src := range map[string]securitysignal.GatewayKeySource{"keys.Set with no file": unconfigured, "no key source": nil} {
		h := newHarness(src)
		if _, err := h.v.Verify(context.Background(), c.Subject, c.header(), body); securitysignal.SignatureReason(err) != securitysignal.SignatureKeyMissing {
			t.Errorf("%s, signed: %v, want %s", name, err, securitysignal.SignatureKeyMissing)
		}
		if _, err := h.v.Verify(context.Background(), c.Subject, map[string][]string{securitysignal.HeaderEventID: {c.EventID}}, body); securitysignal.SignatureReason(err) != securitysignal.SignatureUnsigned {
			t.Errorf("%s, unsigned: %v, want %s", name, err, securitysignal.SignatureUnsigned)
		}
		// A nil header and a nil body are refused, not a panic.
		if _, err := h.v.Verify(context.Background(), "", nil, nil); securitysignal.SignatureReason(err) != securitysignal.SignatureUnsigned {
			t.Errorf("%s, empty message: %v", name, err)
		}
	}
}

// TestRefusalLogIsRateLimitedAndHoldsNoMaterial: refusals are logged at most
// once per interval with the counts by reason, and no log line, error or
// metric attribute holds a signature, a key, the body or a header value.
func TestRefusalLogIsRateLimitedAndHoldsNoMaterial(t *testing.T) {
	doc, _, public := readFrames(t)
	c := doc.Cases[0]
	body := c.body(t)
	h := newHarness(gatewayKeys(t, public))
	changed := append(bytes.Clone(body), 'x')
	var errs []error
	for range 5 {
		_, err := h.v.Verify(context.Background(), c.Subject, c.header(), changed)
		errs = append(errs, err)
	}
	_, err := h.v.Verify(context.Background(), c.Subject, withHeader(c.header(), securitysignal.HeaderSignatureKeyID, "attacker-chosen"), body)
	errs = append(errs, err)
	if n := strings.Count(h.logs.String(), "\n"); n != 1 {
		t.Fatalf("%d log lines inside one interval, want 1:\n%s", n, h.logs.String())
	}
	h.clock.advance(time.Minute)
	_, err = h.v.Verify(context.Background(), c.Subject, nil, body)
	errs = append(errs, err)
	lines := strings.Split(strings.TrimSpace(h.logs.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d log lines after the interval, want 2:\n%s", len(lines), h.logs.String())
	}
	var second map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatal(err)
	}
	// The second line carries what was suppressed since the first: 4 more
	// bad signatures, 1 unknown key, 1 unsigned.
	if second[securitysignal.SignatureBad] != float64(4) || second[securitysignal.SignatureUnknownKey] != float64(1) || second[securitysignal.SignatureUnsigned] != float64(1) {
		t.Errorf("second log line counts: %v", second)
	}
	// A burst that ends inside the interval is not held back: after the
	// interval, the next message (a good one) or the consumer's tick writes it.
	for range 3 {
		_, err := h.v.Verify(context.Background(), c.Subject, c.header(), changed)
		errs = append(errs, err)
	}
	h.v.FlushRefusalLog() // inside the interval: nothing
	if n := strings.Count(h.logs.String(), "\n"); n != 2 {
		t.Fatalf("%d log lines, want 2 (the burst waits for the interval)", n)
	}
	h.clock.advance(time.Minute)
	if _, err := h.v.Verify(context.Background(), c.Subject, c.header(), body); err != nil {
		t.Fatalf("a good message: %v", err)
	}
	lines = strings.Split(strings.TrimSpace(h.logs.String()), "\n")
	var third map[string]any
	if len(lines) != 3 || json.Unmarshal([]byte(lines[2]), &third) != nil || third[securitysignal.SignatureBad] != float64(3) {
		t.Fatalf("a good message after the interval must flush the burst's 3 refusals:\n%s", h.logs.String())
	}
	h.v.FlushRefusalLog() // nothing pending: nothing
	if n := strings.Count(h.logs.String(), "\n"); n != 3 {
		t.Fatalf("a flush with nothing pending wrote a line")
	}

	sig := strings.TrimPrefix(c.Signature, securitysignal.SignatureScheme+":")
	var all strings.Builder
	all.WriteString(h.logs.String())
	for _, err := range errs {
		all.WriteString(err.Error())
	}
	var rm metricdata.ResourceMetrics
	if err := h.reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(rm)
	all.Write(raw)
	for _, secret := range []string{sig, sig[:16], string(body), c.EventID, "attacker-chosen", "PUBLIC KEY", c.Subject} {
		if strings.Contains(all.String(), secret) {
			t.Errorf("a log line, error or metric holds %q", secret)
		}
	}
}
