package signalkeys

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
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// caseFile is elitea-main's shared case file. The gateway is a separate
// module, so it is read by its path in the repository; a missing file fails
// the test (a gate that finds nothing and passes has stopped gating).
const caseFile = "../../../elitea-main/internal/securitysignal/keys/testdata/key-formats.json"

type formatCase struct {
	Name         string   `json:"name"`
	Format       Format   `json:"format"`
	Content      string   `json:"content"`
	Valid        bool     `json:"valid"`
	KeyIDs       []string `json:"key_ids"`
	SigningKeyID string   `json:"signing_key_id"`
	Signature    *struct {
		Message      string `json:"message"`
		KeyID        string `json:"key_id"`
		SignatureHex string `json:"signature_hex"`
	} `json:"signature"`
}

type caseDoc struct {
	Kinds []struct {
		Kind   string `json:"kind"`
		Format Format `json:"format"`
		Holder string `json:"holder"`
		Env    string `json:"env"`
	} `json:"kinds"`
	Cases []formatCase `json:"cases"`
}

func readCases(t *testing.T) caseDoc {
	t.Helper()
	raw, err := os.ReadFile(caseFile)
	if err != nil {
		t.Fatalf("the shared key format case file is required: %v", err)
	}
	var doc caseDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse the case file: %v", err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("the case file holds no cases")
	}
	return doc
}

func idsNewestFirst[T any](keys []T, of func(T) (string, time.Time)) []string {
	sorted := slices.Clone(keys)
	slices.SortFunc(sorted, func(a, b T) int {
		_, ca := of(a)
		_, cb := of(b)
		return cb.Compare(ca)
	})
	out := make([]string, len(sorted))
	for n, k := range sorted {
		out[n], _ = of(k)
	}
	return out
}

// TestKeyFormatsCaseFile runs every case of the shared file through this
// copy of the parsers: the documented formats are accepted, a wrong size and
// a bad PEM are refused, and the signer's signature equals the case file's
// byte for byte.
func TestKeyFormatsCaseFile(t *testing.T) {
	doc := readCases(t)
	ran := map[Format]int{}
	signed := 0
	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			var (
				ids     []string
				err     error
				private []PrivateKey
				public  []PublicKey
			)
			switch tc.Format {
			case FormatSymmetric:
				var keys []SymmetricKey
				keys, err = ParseSymmetric([]byte(tc.Content))
				ids = idsNewestFirst(keys, func(k SymmetricKey) (string, time.Time) { return k.ID, k.Created })
			case FormatEd25519Private:
				private, err = ParsePrivate([]byte(tc.Content))
				ids = idsNewestFirst(private, func(k PrivateKey) (string, time.Time) { return k.ID, k.Created })
			case FormatEd25519Public:
				public, err = ParsePublic([]byte(tc.Content))
				ids = idsNewestFirst(public, func(k PublicKey) (string, time.Time) { return k.ID, k.Created })
			default:
				t.Fatalf("unknown format %q: this copy of the parsers is behind the case file", tc.Format)
			}
			ran[tc.Format]++
			if tc.Valid != (err == nil) {
				t.Fatalf("valid = %v, parse error = %v", tc.Valid, err)
			}
			if !tc.Valid {
				if !errors.Is(err, ErrInvalidKeyFile) {
					t.Errorf("the refusal is not ErrInvalidKeyFile: %v", err)
				}
				return
			}
			if !slices.Equal(ids, tc.KeyIDs) {
				t.Errorf("key ids %v, want %v", ids, tc.KeyIDs)
			}
			if tc.Signature == nil {
				return
			}
			want, _ := hex.DecodeString(tc.Signature.SignatureHex)
			msg := []byte(tc.Signature.Message)
			switch {
			case private != nil:
				signer := &fileSigner{src: &source[PrivateKey]{keys: private}}
				sig, err := signer.Sign(msg)
				if err != nil {
					t.Fatal(err)
				}
				if sig.KeyID != tc.SigningKeyID || sig.KeyID != tc.Signature.KeyID {
					t.Errorf("signed with %q, want %q", sig.KeyID, tc.SigningKeyID)
				}
				if !bytes.Equal(sig.Bytes, want) {
					t.Errorf("the gateway's signature differs from the case file's")
				}
				pubs, _ := signer.PublicKeys()
				if err := Verify(pubs, msg, sig); err != nil {
					t.Errorf("own signature does not verify: %v", err)
				}
			case public != nil:
				if err := Verify(public, msg, Signature{KeyID: tc.Signature.KeyID, Bytes: want}); err != nil {
					t.Errorf("the case file's signature does not verify: %v", err)
				}
			}
			signed++
		})
	}
	for _, f := range []Format{FormatSymmetric, FormatEd25519Private, FormatEd25519Public} {
		if ran[f] == 0 {
			t.Errorf("no case of format %s ran", f)
		}
	}
	if signed == 0 {
		t.Error("no signature case ran")
	}
}

// TestCaseFileNamesTheGatewayVariables: the variables and formats the case
// file lists for the gateway are the ones this package reads.
func TestCaseFileNamesTheGatewayVariables(t *testing.T) {
	doc := readCases(t)
	want := map[string]Format{ContentDigestKeyFileEnv: FormatSymmetric, SigningKeyFileEnv: FormatEd25519Private}
	kinds := map[string]Kind{ContentDigestKeyFileEnv: KindGatewayContentDigest, SigningKeyFileEnv: KindGatewaySigning}
	got := map[string]Format{}
	for _, k := range doc.Kinds {
		if k.Holder != "elitea-llm-gateway" {
			continue
		}
		got[k.Env] = k.Format
		if Kind(k.Kind) != kinds[k.Env] {
			t.Errorf("%s: kind %q, want %q", k.Env, k.Kind, kinds[k.Env])
		}
	}
	if len(got) != len(want) {
		t.Fatalf("the case file lists %v for the gateway, want %v", got, want)
	}
	for env, format := range want {
		if got[env] != format {
			t.Errorf("%s: format %q, want %q", env, got[env], format)
		}
	}
}

// testKeys makes key files in the documented formats.
type testKeys struct {
	digest  []byte
	signing []byte
	secret  string
	seed    []byte
	pemBody []string
}

func newTestKeys(t *testing.T) testKeys {
	t.Helper()
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	secret := base64.StdEncoding.EncodeToString(raw)
	digest, _ := json.Marshal(map[string]any{"keys": []map[string]string{{"id": "dig-1", "secret": secret, "created": "2026-12-01T00:00:00Z"}}})
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(priv)
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	signing, _ := json.Marshal(map[string]any{"keys": []map[string]string{{"id": "sig-1", "private_key": pemText, "created": "2026-12-01T00:00:00Z"}}})
	var body []string
	for line := range strings.SplitSeq(pemText, "\n") {
		if line != "" && !strings.HasPrefix(line, "-----") {
			body = append(body, line)
		}
	}
	return testKeys{digest: digest, signing: signing, secret: secret, seed: priv.Seed(), pemBody: body}
}

// leaks are every form these keys could appear in.
func (k testKeys) leaks() []string {
	out := []string{k.secret, hex.EncodeToString(k.seed), base64.StdEncoding.EncodeToString(k.seed), string(k.digest), string(k.signing)}
	out = append(out, k.pemBody...)
	raw, _ := base64.StdEncoding.DecodeString(k.secret)
	return append(out, hex.EncodeToString(raw))
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func load(t *testing.T, env map[string]string, c *clock, out io.Writer) *Set {
	t.Helper()
	if out == nil {
		out = io.Discard
	}
	cfg := Config{
		Lookup: func(name string) (string, bool) { v, ok := env[name]; return v, ok },
		Logger: slog.New(slog.NewJSONHandler(out, nil)),
	}
	if c != nil {
		cfg.Now = c.Now
	}
	return Load(cfg)
}

func TestMissingKeysAreReportedAndTheFeatureIsOff(t *testing.T) {
	dir := t.TempDir()
	set := load(t, map[string]string{SigningKeyFileEnv: filepath.Join(dir, "absent.json")}, nil, nil)
	states := set.States()
	if states[0].State != StateMissing || states[0].Reason != ReasonNotConfigured {
		t.Errorf("unset variable: %+v", states[0])
	}
	if states[1].State != StateMissing || states[1].Reason != ReasonNotFound {
		t.Errorf("absent file: %+v", states[1])
	}
	if _, err := set.ContentDigestKeys(); !errors.Is(err, ErrKeyMissing) {
		t.Errorf("digest keys: %v, want ErrKeyMissing", err)
	}
	if _, err := set.Signer().Sign([]byte("x")); !errors.Is(err, ErrKeyMissing) {
		t.Errorf("sign: %v, want ErrKeyMissing", err)
	}
	if _, err := set.Signer().SignFramed(func(string) []byte { return []byte("x") }); !errors.Is(err, ErrKeyMissing) {
		t.Errorf("SignFramed with no key: %v, want ErrKeyMissing", err)
	}
	if StateMissing.GaugeValue() != 0 || StatePresent.GaugeValue() != 1 || StateInvalid.GaugeValue() != -1 {
		t.Error("the gauge encoding is present 1, missing 0, invalid -1")
	}
}

func TestLoadersRefuseAWrongSizeAndABadPEM(t *testing.T) {
	dir := t.TempDir()
	short := filepath.Join(dir, "digest.json")
	write(t, short, []byte(`{"keys":[{"id":"k","secret":"0123456789abcdef0123456789abcde","created":"2026-12-01T00:00:00Z"}]}`))
	badPEM := filepath.Join(dir, "signing.json")
	write(t, badPEM, []byte(`{"keys":[{"id":"k","private_key":"-----BEGIN PRIVATE KEY-----\nnot base64\n-----END PRIVATE KEY-----\n","created":"2026-12-01T00:00:00Z"}]}`))
	set := load(t, map[string]string{ContentDigestKeyFileEnv: short, SigningKeyFileEnv: badPEM}, nil, nil)
	for _, e := range set.States() {
		if e.State != StateInvalid || e.Reason != ReasonBadFormat {
			t.Errorf("%s: %+v, want invalid bad_format", e.Kind, e)
		}
	}
	if _, err := set.ContentDigestKeys(); !errors.Is(err, ErrKeyMissing) {
		t.Errorf("an invalid key behaves as missing: %v", err)
	}
}

func TestAReloadWithAnUnreadableFileKeepsTheLastGoodKey(t *testing.T) {
	dir := t.TempDir()
	k := newTestKeys(t)
	digestPath, signingPath := filepath.Join(dir, "digest.json"), filepath.Join(dir, "signing.json")
	write(t, digestPath, k.digest)
	write(t, signingPath, k.signing)
	c := &clock{now: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)}
	var logs bytes.Buffer
	set := load(t, map[string]string{ContentDigestKeyFileEnv: digestPath, SigningKeyFileEnv: signingPath}, c, &logs)
	before, err := set.Signer().Sign([]byte("m"))
	if err != nil {
		t.Fatal(err)
	}

	// The files become unreadable: a directory where the file was (a read
	// error), and a truncated file.
	if err := os.Remove(digestPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(digestPath, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, signingPath, []byte("{"))
	// Not due yet: nothing is read.
	set.Refresh()
	if e := set.States()[0]; e.Reason != "" {
		t.Fatalf("a refresh before the interval read the file: %+v", e)
	}
	c.Add(ReloadInterval)
	set.Refresh()
	for _, e := range set.States() {
		if e.State != StatePresent || e.Reason != ReasonReloadFailed || len(e.KeyIDs) != 1 {
			t.Errorf("%s after a failed reload: %+v, want present with the last good key", e.Kind, e)
		}
	}
	keys, err := set.ContentDigestKeys()
	if err != nil || len(keys) != 1 || keys[0].ID != "dig-1" {
		t.Errorf("the last good digest key is not kept: %v", err)
	}
	after, err := set.Signer().Sign([]byte("m"))
	if err != nil || !bytes.Equal(before.Bytes, after.Bytes) {
		t.Errorf("the last good signing key is not kept: %v", err)
	}
	if !strings.Contains(logs.String(), ReasonReloadFailed) {
		t.Errorf("the failed reload is not logged:\n%s", logs.String())
	}

	// The file comes back: the reason clears.
	if err := os.Remove(digestPath); err != nil {
		t.Fatal(err)
	}
	write(t, digestPath, k.digest)
	c.Add(ReloadInterval)
	set.Refresh()
	if e := set.States()[0]; e.State != StatePresent || e.Reason != "" {
		t.Errorf("after the file returns: %+v", e)
	}
}

// TestEveryTickReadsTheFiles: a tick that arrives before a full interval has
// passed on the reload clock still reads the files (no skipped tick).
func TestEveryTickReadsTheFiles(t *testing.T) {
	dir := t.TempDir()
	k := newTestKeys(t)
	path := filepath.Join(dir, "digest.json")
	c := &clock{now: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)}
	set := load(t, map[string]string{ContentDigestKeyFileEnv: path}, c, nil)
	if set.States()[0].State != StateMissing {
		t.Fatal("the digest key should start missing")
	}
	write(t, path, k.digest)
	c.Add(ReloadInterval - time.Second) // the tick is early on the reload clock
	ctx, cancel := context.WithCancel(t.Context())
	ticks := make(chan time.Time)
	done := make(chan struct{})
	go func() { set.run(ctx, ticks); close(done) }()
	ticks <- time.Now()
	ticks <- time.Now() // the second send returns once the first tick was handled
	cancel()
	<-done
	if e := set.States()[0]; e.State != StatePresent {
		t.Errorf("an early tick did not read the file: %+v", e)
	}
}

func TestAStateChangeIsLoggedOnce(t *testing.T) {
	c := &clock{now: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)}
	var logs bytes.Buffer
	set := load(t, map[string]string{}, c, &logs)
	for range 3 {
		c.Add(ReloadInterval)
		set.Refresh()
	}
	if n := strings.Count(logs.String(), "\n"); n != 2 {
		t.Errorf("%d log lines for two keys that never changed, want 2:\n%s", n, logs.String())
	}
}

func TestTheSignerSignsAndAChangedByteFails(t *testing.T) {
	dir := t.TempDir()
	k := newTestKeys(t)
	path := filepath.Join(dir, "signing.json")
	write(t, path, k.signing)
	set := load(t, map[string]string{SigningKeyFileEnv: path}, nil, nil)
	body := []byte(`{"type":"content.prompt_injection_blocked"}`)
	sig, err := set.Signer().Sign(body)
	if err != nil {
		t.Fatal(err)
	}
	pubs, err := set.Signer().PublicKeys()
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(pubs, body, sig); err != nil {
		t.Fatalf("the signature does not verify: %v", err)
	}
	for n := range body {
		changed := bytes.Clone(body)
		changed[n] ^= 0x01
		if err := Verify(pubs, changed, sig); !errors.Is(err, ErrBadSignature) {
			t.Fatalf("a body with byte %d changed verifies: %v", n, err)
		}
	}
	if err := Verify(pubs, body, Signature{KeyID: "other", Bytes: sig.Bytes}); !errors.Is(err, ErrUnknownKeyID) {
		t.Errorf("an unknown key id: %v", err)
	}
}

func TestTheNewestOfTwoKeysSigns(t *testing.T) {
	doc := readCases(t)
	for _, tc := range doc.Cases {
		if tc.Format != FormatEd25519Private || !tc.Valid || len(tc.KeyIDs) != 2 {
			continue
		}
		path := filepath.Join(t.TempDir(), "signing.json")
		write(t, path, []byte(tc.Content))
		set := load(t, map[string]string{SigningKeyFileEnv: path}, nil, nil)
		sig, err := set.Signer().Sign([]byte("m"))
		if err != nil || sig.KeyID != tc.SigningKeyID {
			t.Fatalf("signed with %q (%v), want the newest %q", sig.KeyID, err, tc.SigningKeyID)
		}
		// SignFramed (E1.3, #2344) signs, with the newest key, the bytes
		// framed over that same key's id.
		var framedFor string
		framed, err := set.Signer().SignFramed(func(id string) []byte { framedFor = id; return []byte(id + "\nm") })
		if err != nil || framed.KeyID != tc.SigningKeyID || framedFor != tc.SigningKeyID {
			t.Fatalf("SignFramed signed with %q over %q (%v), want the newest %q", framed.KeyID, framedFor, err, tc.SigningKeyID)
		}
		pubs, _ := set.Signer().PublicKeys()
		if err := Verify(pubs, []byte(tc.SigningKeyID+"\nm"), framed); err != nil {
			t.Fatalf("the framed signature does not verify: %v", err)
		}
		if got := set.States()[1].KeyIDs; !slices.Equal(got, tc.KeyIDs) {
			t.Errorf("key ids %v, want %v", got, tc.KeyIDs)
		}
		return
	}
	t.Fatal("the case file holds no two-key private case")
}

// TestNoKeyBytesInLogsOrErrors drives every path (present, invalid, missing,
// failed reload, the accessors' errors, every refusal of the case file) and
// scans the captured output for the key in every encoding.
func TestNoKeyBytesInLogsOrErrors(t *testing.T) {
	dir := t.TempDir()
	k := newTestKeys(t)
	digestPath, signingPath := filepath.Join(dir, "digest.json"), filepath.Join(dir, "signing.json")
	write(t, digestPath, k.digest)
	write(t, signingPath, k.signing)
	c := &clock{now: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)}
	var out bytes.Buffer
	env := map[string]string{ContentDigestKeyFileEnv: digestPath, SigningKeyFileEnv: signingPath}
	set := load(t, env, c, &out)

	// A key file whose secret is one byte short and a private key whose PEM
	// is damaged: their refusals must not quote them.
	short := strings.Replace(string(k.digest), k.secret, k.secret[:31], 1)
	write(t, digestPath, []byte(short))
	damaged := strings.Replace(string(k.signing), k.pemBody[0], k.pemBody[0][:len(k.pemBody[0])-4]+"!!!!", 1)
	write(t, signingPath, []byte(damaged))
	c.Add(ReloadInterval)
	set.Refresh()
	// A fresh load of the same damaged files: invalid, not kept.
	invalidSet := load(t, env, c, &out)
	for _, e := range invalidSet.States() {
		out.WriteString(e.detail + "\n")
	}
	if _, err := invalidSet.ContentDigestKeys(); err != nil {
		out.WriteString(err.Error() + "\n")
	}
	if _, err := invalidSet.Signer().Sign([]byte("m")); err != nil {
		out.WriteString(err.Error() + "\n")
	}
	if _, err := ParseSymmetric([]byte(short)); err != nil {
		out.WriteString(err.Error() + "\n")
	}
	if _, err := ParsePrivate([]byte(damaged)); err != nil {
		out.WriteString(err.Error() + "\n")
	}
	// Missing.
	_ = load(t, map[string]string{}, c, &out)

	all := out.String()
	if !strings.Contains(all, "invalid") || !strings.Contains(all, ReasonReloadFailed) {
		t.Fatalf("the capture does not hold every path:\n%s", all)
	}
	for _, leak := range append(k.leaks(), k.secret[:31]) {
		if len(leak) >= 16 && strings.Contains(all, leak) {
			t.Fatalf("the output holds key material (%d characters of it)", len(leak))
		}
	}
	for _, tc := range readCases(t).Cases {
		var err error
		switch tc.Format {
		case FormatSymmetric:
			_, err = ParseSymmetric([]byte(tc.Content))
		case FormatEd25519Private:
			_, err = ParsePrivate([]byte(tc.Content))
		case FormatEd25519Public:
			_, err = ParsePublic([]byte(tc.Content))
		}
		if err == nil {
			continue
		}
		var doc struct {
			Keys []map[string]any `json:"keys"`
		}
		if json.Unmarshal([]byte(tc.Content), &doc) != nil {
			continue
		}
		for _, key := range doc.Keys {
			for _, field := range []string{"secret", "private_key", "public_key"} {
				if v, ok := key[field].(string); ok && len(v) >= 16 && strings.Contains(err.Error(), v) {
					t.Errorf("%s: the refusal quotes the %s", tc.Name, field)
				}
			}
		}
	}
}
