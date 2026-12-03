package keys

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

type formatCase struct {
	Name         string   `json:"name"`
	Format       Format   `json:"format"`
	Content      string   `json:"content"`
	Valid        bool     `json:"valid"`
	KeyIDs       []string `json:"key_ids"`
	SigningKeyID string   `json:"signing_key_id"`
	Signature    *struct {
		Message string `json:"message"`
		KeyID   string `json:"key_id"`
		Hex     string `json:"signature_hex"`
	} `json:"signature"`
}

type formatFile struct {
	Kinds []struct {
		Kind   Kind   `json:"kind"`
		Holder string `json:"holder"`
		Format Format `json:"format"`
		Env    string `json:"env"`
	} `json:"kinds"`
	Cases []formatCase `json:"cases"`
}

func readFormatFile(t *testing.T) formatFile {
	t.Helper()
	raw, err := os.ReadFile("testdata/key-formats.json")
	if err != nil {
		t.Fatal(err)
	}
	var f formatFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) == 0 {
		t.Fatal("the case file holds no cases")
	}
	return f
}

// secretsOf are the strings of a case's key material that must never be
// echoed: every secret, and the base64 body of every PEM block.
func secretsOf(t *testing.T, content string) []string {
	t.Helper()
	var doc struct {
		Keys []map[string]any `json:"keys"`
	}
	if json.Unmarshal([]byte(content), &doc) != nil {
		return nil
	}
	var out []string
	for _, k := range doc.Keys {
		for _, field := range []string{"secret", "private_key", "public_key"} {
			v, _ := k[field].(string)
			if v == "" {
				continue
			}
			if block, _ := pem.Decode([]byte(v)); block != nil {
				out = append(out, base64.StdEncoding.EncodeToString(block.Bytes)[:24])
				continue
			}
			if len(v) >= 16 {
				out = append(out, v)
			}
		}
	}
	return out
}

// The loaders accept every documented format of the shared case file and
// refuse every other case, with an error that echoes no key material.
func TestKeyFormatsCaseFile(t *testing.T) {
	f := readFormatFile(t)
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			ids, signing, err := parseCase(c)
			if !c.Valid {
				if !errors.Is(err, ErrInvalidKeyFile) {
					t.Fatalf("accepted (err %v), want a refusal", err)
				}
				for _, s := range secretsOf(t, c.Content) {
					if strings.Contains(err.Error(), s) {
						t.Fatalf("the error %q echoes key material", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !slices.Equal(ids, c.KeyIDs) || signing != c.SigningKeyID {
				t.Fatalf("ids %v signing %q, want %v and %q", ids, signing, c.KeyIDs, c.SigningKeyID)
			}
			if c.Signature != nil {
				checkCaseSignature(t, c)
			}
		})
	}
}

func parseCase(c formatCase) (ids []string, signing string, err error) {
	switch c.Format {
	case FormatSymmetric:
		keys, err := ParseSymmetric([]byte(c.Content))
		if err != nil {
			return nil, "", err
		}
		return symmetricIDs(keys), keys[newest(keys, func(k SymmetricKey) time.Time { return k.Created })].ID, nil
	case FormatEd25519Private:
		keys, err := ParsePrivate([]byte(c.Content))
		if err != nil {
			return nil, "", err
		}
		return privateIDs(keys), keys[newest(keys, func(k PrivateKey) time.Time { return k.Created })].ID, nil
	case FormatEd25519Public:
		keys, err := ParsePublic([]byte(c.Content))
		if err != nil {
			return nil, "", err
		}
		return publicIDs(keys), keys[newest(keys, func(k PublicKey) time.Time { return k.Created })].ID, nil
	}
	return nil, "", fmt.Errorf("unknown format %q", c.Format)
}

// checkCaseSignature: the private key signs exactly the case's signature
// (Ed25519 is deterministic, so the gateway's signer must give the same
// bytes), and the public key verifies it.
func checkCaseSignature(t *testing.T, c formatCase) {
	t.Helper()
	want, err := hex.DecodeString(c.Signature.Hex)
	if err != nil {
		t.Fatal(err)
	}
	sig := Signature{KeyID: c.Signature.KeyID, Bytes: want}
	switch c.Format {
	case FormatEd25519Private:
		path := writeFile(t, t.TempDir(), "signing.json", c.Content)
		set := Load(Config{Lookup: env(map[string]string{SigningKeyFileEnv: path}), Logger: discard()})
		got, err := set.Signer().Sign([]byte(c.Signature.Message))
		if err != nil || got.KeyID != sig.KeyID || !bytes.Equal(got.Bytes, want) {
			t.Fatalf("signature %+v %v, want the case's", got, err)
		}
		pubs, err := set.Signer().PublicKeys()
		if err != nil || Verify(pubs, []byte(c.Signature.Message), sig) != nil {
			t.Fatalf("the signer's public keys do not verify its signature: %v", err)
		}
	case FormatEd25519Public:
		pubs, err := ParsePublic([]byte(c.Content))
		if err != nil || Verify(pubs, []byte(c.Signature.Message), sig) != nil {
			t.Fatalf("the public keys do not verify the case's signature: %v", err)
		}
	}
}

// The case file names the environment variable of each of Main's files, and
// they are the constants this package reads.
func TestKeyFormatsCaseFileNamesMainsVariables(t *testing.T) {
	want := map[Kind]string{
		KindDeploymentHMAC: HMACKeyFileEnv, KindSigning: SigningKeyFileEnv,
		KindGatewaySigning: GatewayPublicKeysFileEnv, KindSinkPseudonym: SinkKeysDirEnv,
	}
	seen := map[Kind]bool{}
	for _, k := range readFormatFile(t).Kinds {
		if !slices.Contains(Kinds, k.Kind) {
			t.Errorf("unknown kind %q", k.Kind)
		}
		seen[k.Kind] = true
		if k.Holder == "elitea-main" && want[k.Kind] != k.Env {
			t.Errorf("%s: env %q, want %q", k.Kind, k.Env, want[k.Kind])
		}
	}
	for _, k := range Kinds {
		if !seen[k] {
			t.Errorf("the case file does not describe %s", k)
		}
	}
}

// --- loader tests ---

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(ioDiscard{}, nil)) }

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func symmetricFile(keys ...SymmetricKey) string {
	type k struct {
		ID      string `json:"id"`
		Secret  string `json:"secret"`
		Created string `json:"created"`
	}
	var out []k
	for _, key := range keys {
		out = append(out, k{key.ID, string(key.Secret), key.Created.UTC().Format(time.RFC3339)})
	}
	b, _ := json.Marshal(map[string]any{"keys": out})
	return string(b)
}

func newPrivateKey(t *testing.T) (ed25519.PrivateKey, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return priv, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func publicPEM(t *testing.T, priv ed25519.PrivateKey) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func pemFile(field string, id, material string, created time.Time) string {
	b, _ := json.Marshal(map[string]any{"keys": []map[string]string{{"id": id, field: material, "created": created.UTC().Format(time.RFC3339)}}})
	return string(b)
}

var (
	day1 = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	day2 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
)

func keyA() SymmetricKey {
	return SymmetricKey{ID: "2026-11-a", Secret: []byte("secret-A-" + strings.Repeat("a", 32)), Created: day1}
}
func keyB() SymmetricKey {
	return SymmetricKey{ID: "2026-12-b", Secret: []byte("secret-B-" + strings.Repeat("b", 32)), Created: day2}
}

func entryOf(set *Set, kind Kind) Entry {
	for _, e := range set.KeyPosture() {
		if e.Kind == kind {
			return e
		}
	}
	return Entry{}
}

// Load with nothing configured never fails: every key is missing, and the
// feature that needs it reports ErrKeyMissing.
func TestLoadWithNoKeyConfigured(t *testing.T) {
	set := Load(Config{Logger: discard()})
	posture := set.KeyPosture()
	if len(posture) != 3 {
		t.Fatalf("posture %+v, want the HMAC key, the signing key and the gateway public keys", posture)
	}
	for _, e := range posture {
		if e.State != StateMissing || e.Reason != ReasonNotConfigured || len(e.KeyIDs) != 0 {
			t.Errorf("entry %+v, want missing and not configured", e)
		}
	}
	if _, err := set.DigestKeys(); !errors.Is(err, ErrKeyMissing) {
		t.Errorf("DigestKeys: %v", err)
	}
	if _, err := securitysignal.DedupKey(set, securitysignal.DedupFields{Type: "platform.sink_test"}); !errors.Is(err, securitysignal.ErrNoDigestKey) {
		t.Errorf("DedupKey without a key: %v", err)
	}
	if _, err := set.Signer().Sign([]byte("x")); !errors.Is(err, ErrKeyMissing) {
		t.Errorf("Sign: %v", err)
	}
	if _, err := set.GatewayPublicKeys(); !errors.Is(err, ErrKeyMissing) {
		t.Errorf("GatewayPublicKeys: %v", err)
	}
	if _, err := set.PseudonymKeys("siem"); !errors.Is(err, ErrKeyMissing) {
		t.Errorf("PseudonymKeys: %v", err)
	}
}

// A configured file that does not exist is missing; one that does not parse
// is invalid and behaves as missing.
func TestMissingAndInvalidFiles(t *testing.T) {
	dir := t.TempDir()
	short := writeFile(t, dir, "hmac.json", symmetricFile(SymmetricKey{ID: "short", Secret: []byte(strings.Repeat("s", 31)), Created: day1}))
	badPEM := writeFile(t, dir, "signing.json", pemFile("private_key", "sign", "-----BEGIN PRIVATE KEY-----\n!!!\n-----END PRIVATE KEY-----\n", day1))
	set := Load(Config{Logger: discard(), Lookup: env(map[string]string{
		HMACKeyFileEnv: short, SigningKeyFileEnv: badPEM, GatewayPublicKeysFileEnv: filepath.Join(dir, "absent.json"),
	})})
	if e := entryOf(set, KindDeploymentHMAC); e.State != StateInvalid || e.Reason != ReasonBadFormat {
		t.Errorf("short secret: %+v", e)
	}
	if e := entryOf(set, KindSigning); e.State != StateInvalid || e.Reason != ReasonBadFormat {
		t.Errorf("bad PEM: %+v", e)
	}
	if e := entryOf(set, KindGatewaySigning); e.State != StateMissing || e.Reason != ReasonNotFound {
		t.Errorf("absent file: %+v", e)
	}
	if _, err := set.DigestKeys(); !errors.Is(err, ErrKeyMissing) {
		t.Errorf("an invalid key must behave as missing: %v", err)
	}
	if _, err := set.Signer().Sign([]byte("x")); !errors.Is(err, ErrKeyMissing) {
		t.Errorf("an invalid signing key must behave as missing: %v", err)
	}
}

// A reload that fails keeps the last good keys; a good reload replaces them.
func TestReloadKeepsTheLastGoodKey(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "hmac.json", symmetricFile(keyA()))
	c := &clock{t: day2}
	set := Load(Config{Logger: discard(), Now: c.now, Lookup: env(map[string]string{HMACKeyFileEnv: path})})

	for _, broken := range []func(){
		func() {
			writeFile(t, dir, "hmac.json", `{"keys":[{"id":"x","secret":"short","created":"2026-12-01T00:00:00Z"}]}`)
		},
		func() { writeFile(t, dir, "hmac.json", "-----BEGIN PRIVATE KEY-----\n") },
		func() { _ = os.Remove(path) },
	} {
		broken()
		c.advance(ReloadInterval)
		keys, err := set.DigestKeys()
		if err != nil || len(keys) != 1 || keys[0].ID != keyA().ID {
			t.Fatalf("after a failed reload: %+v %v, want the last good key", keys, err)
		}
		if e := entryOf(set, KindDeploymentHMAC); e.State != StatePresent || e.Reason != ReasonReloadFailed {
			t.Fatalf("posture after a failed reload: %+v", e)
		}
	}

	writeFile(t, dir, "hmac.json", symmetricFile(keyA(), keyB()))
	c.advance(ReloadInterval - time.Second)
	if keys, _ := set.DigestKeys(); len(keys) != 1 {
		t.Fatalf("read again before the interval: %+v", keys)
	}
	c.advance(time.Second)
	if e := entryOf(set, KindDeploymentHMAC); e.State != StatePresent || e.Reason != "" || !slices.Equal(e.KeyIDs, []string{"2026-12-b", "2026-11-a"}) {
		t.Fatalf("posture after a good reload: %+v", e)
	}
}

// Two keys are accepted during a rotation: the newest signs, a value made
// with either verifies.
func TestTwoKeysDuringARotation(t *testing.T) {
	dir := t.TempDir()
	old := Load(Config{Logger: discard(), Lookup: env(map[string]string{HMACKeyFileEnv: writeFile(t, dir, "old.json", symmetricFile(keyA()))})})
	both := Load(Config{Logger: discard(), Lookup: env(map[string]string{HMACKeyFileEnv: writeFile(t, dir, "both.json", symmetricFile(keyB(), keyA()))})})
	f := securitysignal.DedupFields{Type: "platform.sink_test", Disposition: securitysignal.DispositionObserved}
	before, err := securitysignal.DedupKey(old, f)
	if err != nil {
		t.Fatal(err)
	}
	after, err := securitysignal.DedupKey(both, f)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(before, keyA().ID+":") || !strings.HasPrefix(after, keyB().ID+":") {
		t.Fatalf("prefixes %q %q: the newest key must sign", before, after)
	}
	for _, v := range []string{before, after} {
		if ok, err := securitysignal.VerifyDedupKey(both, f, v); !ok || err != nil {
			t.Fatalf("%q does not verify during the rotation: %v", v, err)
		}
	}
	// The signing key and the gateway public keys rotate the same way.
	privA, pemA := newPrivateKey(t)
	privB, pemB := newPrivateKey(t)
	signing := fmt.Sprintf(`{"keys":[{"id":"sign-a","private_key":%q,"created":%q},{"id":"sign-b","private_key":%q,"created":%q}]}`,
		pemA, day1.Format(time.RFC3339), pemB, day2.Format(time.RFC3339))
	public := fmt.Sprintf(`{"keys":[{"id":"sign-a","public_key":%q,"created":%q},{"id":"sign-b","public_key":%q,"created":%q}]}`,
		publicPEM(t, privA), day1.Format(time.RFC3339), publicPEM(t, privB), day2.Format(time.RFC3339))
	set := Load(Config{Logger: discard(), Lookup: env(map[string]string{
		SigningKeyFileEnv: writeFile(t, dir, "signing.json", signing), GatewayPublicKeysFileEnv: writeFile(t, dir, "public.json", public),
	})})
	sig, err := set.Signer().Sign([]byte("checkpoint"))
	if err != nil || sig.KeyID != "sign-b" {
		t.Fatalf("signature %+v %v: the newest key must sign", sig, err)
	}
	pubs, err := set.GatewayPublicKeys()
	if err != nil {
		t.Fatal(err)
	}
	oldSig := Signature{KeyID: "sign-a", Bytes: ed25519.Sign(privA, []byte("event"))}
	for _, s := range []Signature{oldSig, {KeyID: "sign-b", Bytes: ed25519.Sign(privB, []byte("event"))}} {
		if err := Verify(pubs, []byte("event"), s); err != nil {
			t.Fatalf("%s does not verify during the rotation: %v", s.KeyID, err)
		}
	}
}

// The Ed25519 signer signs, its public key verifies, and a forged signature,
// another message or an unknown key id fail.
func TestSignerSignsAndAForgeryFails(t *testing.T) {
	priv, pemKey := newPrivateKey(t)
	path := writeFile(t, t.TempDir(), "signing.json", pemFile("private_key", "sign-1", pemKey, day2))
	set := Load(Config{Logger: discard(), Lookup: env(map[string]string{SigningKeyFileEnv: path})})
	signer := set.Signer()
	msg := []byte("chain.checkpoint partition=7 head=abc length=42")
	sig, err := signer.Sign(msg)
	if err != nil || sig.KeyID != "sign-1" || len(sig.Bytes) != ed25519.SignatureSize {
		t.Fatalf("Sign: %+v %v", sig, err)
	}
	pubs, err := signer.PublicKeys()
	if err != nil || len(pubs) != 1 || !pubs[0].Key.Equal(priv.Public()) {
		t.Fatalf("PublicKeys: %+v %v", pubs, err)
	}
	if err := Verify(pubs, msg, sig); err != nil {
		t.Fatalf("the public key does not verify the signature: %v", err)
	}
	forged := Signature{KeyID: sig.KeyID, Bytes: slices.Clone(sig.Bytes)}
	forged.Bytes[0] ^= 0x01
	if err := Verify(pubs, msg, forged); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("a forged signature: %v", err)
	}
	if err := Verify(pubs, append(slices.Clone(msg), '!'), sig); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("another message: %v", err)
	}
	_, other := newPrivateKey(t)
	otherSet := Load(Config{Logger: discard(), Lookup: env(map[string]string{SigningKeyFileEnv: writeFile(t, t.TempDir(), "s.json", pemFile("private_key", "sign-1", other, day2))})})
	impostor, _ := otherSet.Signer().Sign(msg)
	if err := Verify(pubs, msg, impostor); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("a signature by another key under the same id: %v", err)
	}
	if err := Verify(pubs, msg, Signature{KeyID: "sign-2", Bytes: sig.Bytes}); !errors.Is(err, ErrUnknownKeyID) {
		t.Fatalf("an unknown key id: %v", err)
	}
}

// Each listed sink has its own key file and posture entry; an unlisted sink
// and a sink without its file get ErrKeyMissing.
func TestSinkPseudonymKeys(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "siem-a.json", symmetricFile(keyA()))
	set := Load(Config{Logger: discard(), Lookup: env(map[string]string{SinkKeysDirEnv: dir, SinkNamesEnv: "siem-b, siem-a,siem-a"})})
	posture := set.KeyPosture()
	if len(posture) != 5 {
		t.Fatalf("posture %+v, want three keys and two sinks", posture)
	}
	if a, b := posture[3], posture[4]; a.Sink != "siem-a" || a.State != StatePresent || b.Sink != "siem-b" || b.State != StateMissing || b.Reason != ReasonNotFound {
		t.Fatalf("sink entries %+v %+v", a, b)
	}
	if keys, err := set.PseudonymKeys("siem-a"); err != nil || keys[0].ID != keyA().ID {
		t.Fatalf("siem-a: %+v %v", keys, err)
	}
	for _, sink := range []string{"siem-b", "unlisted", "../siem-a"} {
		if _, err := set.PseudonymKeys(sink); !errors.Is(err, ErrKeyMissing) {
			t.Fatalf("%s: %v", sink, err)
		}
	}
	bad := Load(Config{Logger: discard(), Lookup: env(map[string]string{SinkKeysDirEnv: dir, SinkNamesEnv: "../etc,Bad Name"})})
	if p := bad.KeyPosture(); len(p) != 4 || p[3].State != StateInvalid || p[3].Reason != ReasonBadSinkName || p[3].Sink != InvalidSinkName {
		t.Fatalf("bad sink names: %+v", p)
	}
}

// No log line, error or metric label holds key bytes: neither of a good key
// nor of a key that failed to parse.
func TestNoKeyBytesInLogsErrorsOrMetrics(t *testing.T) {
	dir := t.TempDir()
	good := keyA()
	shortSecret := "short-secret-XYZ-0123456789"
	_, pemKey := newPrivateKey(t)
	block, _ := pem.Decode([]byte(pemKey))
	pemBody := base64.StdEncoding.EncodeToString(block.Bytes)
	priv, goodPEM := newPrivateKey(t)
	goodBlock, _ := pem.Decode([]byte(goodPEM))

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	c := &clock{t: day2}

	hmac := writeFile(t, dir, "hmac.json", symmetricFile(good))
	signing := writeFile(t, dir, "signing.json", pemFile("private_key", "sign", goodPEM, day2))
	public := writeFile(t, dir, "public.json", pemFile("public_key", "pub", pemKey, day2)) // a private key in the public file
	writeFile(t, dir, "siem.json", fmt.Sprintf(`{"keys":[{"id":"s","secret":%q,"created":"2026-12-01T00:00:00Z"}]}`, shortSecret))
	set := Load(Config{Logger: logger, Meter: meter, Now: c.now, Lookup: env(map[string]string{
		HMACKeyFileEnv: hmac, SigningKeyFileEnv: signing, GatewayPublicKeysFileEnv: public, SinkKeysDirEnv: dir, SinkNamesEnv: "siem",
	})})

	var errs []error
	collect := func(_ any, err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	// Break the good files, so the reload paths log too.
	writeFile(t, dir, "hmac.json", fmt.Sprintf(`{"keys":[{"id":"h","secret":%q,"created":"x"}]}`, shortSecret))
	writeFile(t, dir, "signing.json", pemFile("private_key", "sign", strings.Replace(goodPEM, "M", "#", 1), day2))
	c.advance(ReloadInterval)
	collect(set.DigestKeys())
	collect(set.Signer().Sign([]byte("m")))
	collect(set.GatewayPublicKeys())
	collect(set.PseudonymKeys("siem"))
	collect(set.PseudonymKeys("other"))
	collect(securitysignal.DedupKey(set, securitysignal.DedupFields{}))
	_, err := ParseSymmetric([]byte(fmt.Sprintf(`{"keys":[{"id":"h","secret":%q,"created":"2026-12-01T00:00:00Z"}]}`, shortSecret)))
	errs = append(errs, err)
	_, err = ParsePublic([]byte(pemFile("public_key", "pub", pemKey, day2)))
	errs = append(errs, err)
	_ = set.KeyPosture()

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	var labels strings.Builder
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range d.DataPoints {
					fmt.Fprintln(&labels, p.Attributes.Encoded(nil))
				}
			case metricdata.Gauge[int64]:
				for _, p := range d.DataPoints {
					fmt.Fprintln(&labels, p.Attributes.Encoded(nil))
				}
			}
		}
	}
	if labels.Len() == 0 || logs.Len() == 0 {
		t.Fatal("nothing was logged or counted; the capture proves nothing")
	}
	var errText strings.Builder
	for _, e := range errs {
		fmt.Fprintln(&errText, e)
	}
	forbidden := []string{
		string(good.Secret), shortSecret, pemBody[:24], base64.StdEncoding.EncodeToString(goodBlock.Bytes)[:24],
		hex.EncodeToString(priv.Seed()), "BEGIN PRIVATE KEY",
	}
	for name, out := range map[string]string{"log": logs.String(), "error": errText.String(), "metric label": labels.String()} {
		for _, f := range forbidden {
			if strings.Contains(out, f) {
				t.Errorf("a %s holds key bytes %q:\n%s", name, f, out)
			}
		}
	}
	if !strings.Contains(logs.String(), `"key":"deployment_hmac"`) || !strings.Contains(logs.String(), `"key_ids":["2026-11-a"]`) {
		t.Errorf("the log does not name the key and its id:\n%s", logs.String())
	}
}

// A state change is logged once: reads that find the same state log
// nothing.
func TestStateChangeIsLoggedOnce(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	c := &clock{t: day2}
	dir := t.TempDir()
	path := filepath.Join(dir, "hmac.json")
	set := Load(Config{Logger: logger, Now: c.now, Lookup: env(map[string]string{HMACKeyFileEnv: path})})
	count := func() int { return strings.Count(logs.String(), `"key":"deployment_hmac"`) }
	if count() != 1 {
		t.Fatalf("start: %d lines", count())
	}
	for range 3 {
		c.advance(ReloadInterval)
		set.Refresh()
	}
	if count() != 1 {
		t.Fatalf("an unchanged missing key logged %d lines", count())
	}
	writeFile(t, dir, "hmac.json", symmetricFile(keyA()))
	c.advance(ReloadInterval)
	set.Refresh()
	c.advance(ReloadInterval)
	set.Refresh()
	if count() != 2 || !strings.Contains(logs.String(), "security signal key loaded") {
		t.Fatalf("the key arriving logged %d lines:\n%s", count(), logs.String())
	}
}

// The key accessors never read the file, so ingest never waits on a
// stalled Secret volume; Refresh does the reads.
func TestAccessorsNeverReadTheFile(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "hmac.json", symmetricFile(keyA()))
	c := &clock{t: day2}
	set := Load(Config{Logger: discard(), Now: c.now, Lookup: env(map[string]string{HMACKeyFileEnv: path})})
	writeFile(t, dir, "hmac.json", symmetricFile(keyB()))
	c.advance(10 * ReloadInterval)
	if keys, err := set.DigestKeys(); err != nil || keys[0].ID != keyA().ID {
		t.Fatalf("an accessor read the file: %+v %v", keys, err)
	}
	set.Refresh()
	if keys, err := set.DigestKeys(); err != nil || keys[0].ID != keyB().ID {
		t.Fatalf("Refresh did not read the file: %+v %v", keys, err)
	}
	// A path that blocks on open (a FIFO with no writer) stalls only
	// Refresh, never an accessor.
	fifo := filepath.Join(dir, "stalled")
	if err := mkfifo(fifo); err != nil {
		t.Skipf("no FIFO: %v", err)
	}
	stalled := Load(Config{Logger: discard(), Now: c.now, Lookup: env(map[string]string{SigningKeyFileEnv: path})})
	stalled.signing.path = fifo
	c.advance(ReloadInterval)
	go stalled.Refresh()
	done := make(chan struct{})
	go func() {
		_, _ = stalled.DigestKeys()
		_, _ = stalled.Signer().Sign([]byte("m"))
		_ = stalled.snapshot()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("an accessor waited on a stalled key file")
	}
	// Unblock the reader so the goroutine ends.
	if f, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
		_ = f.Close()
	}
}

// A failed reload is visible on its own gauge, while key_state stays 1.
func TestReloadFailureIsOnTheGauge(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "hmac.json", symmetricFile(keyA()))
	c := &clock{t: day2}
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	set := Load(Config{Logger: discard(), Meter: meter, Now: c.now, Lookup: env(map[string]string{HMACKeyFileEnv: path})})
	gauge := func(name string) int64 {
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(context.Background(), &rm); err != nil {
			t.Fatal(err)
		}
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				g, ok := m.Data.(metricdata.Gauge[int64])
				if m.Name != name || !ok {
					continue
				}
				for _, p := range g.DataPoints {
					if k, _ := p.Attributes.Value("key"); k.AsString() == string(KindDeploymentHMAC) {
						return p.Value
					}
				}
			}
		}
		t.Fatalf("no %s point", name)
		return 0
	}
	if gauge(metricKeyState) != 1 || gauge(metricKeyReloadFailed) != 0 {
		t.Fatal("a good key must read state 1, reload_failed 0")
	}
	writeFile(t, dir, "hmac.json", "not json")
	c.advance(ReloadInterval)
	set.Refresh()
	if gauge(metricKeyState) != 1 || gauge(metricKeyReloadFailed) != 1 {
		t.Fatal("a failed reload must read state 1 (the key still works) and reload_failed 1")
	}
}

// QuietMissing logs a missing key at debug, for one-shot commands.
func TestQuietMissing(t *testing.T) {
	var logs bytes.Buffer
	Load(Config{Logger: slog.New(slog.NewJSONHandler(&logs, nil)), QuietMissing: true})
	if logs.Len() != 0 {
		t.Fatalf("a quiet load logged at info or above:\n%s", logs.String())
	}
}
