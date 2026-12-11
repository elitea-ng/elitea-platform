package securitysignal

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// testReferenceKeys is a signing key set for tests: the first key signs,
// every key verifies.
type testReferenceKeys struct {
	ids  []string
	priv []ed25519.PrivateKey
	err  error
}

func newTestReferenceKeys(t *testing.T, ids ...string) *testReferenceKeys {
	t.Helper()
	k := &testReferenceKeys{ids: ids}
	for range ids {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		k.priv = append(k.priv, priv)
	}
	return k
}

func (k *testReferenceKeys) SignReference(message func(string) []byte) (LinkSignature, error) {
	if k.err != nil || len(k.ids) == 0 {
		return LinkSignature{}, errors.Join(errors.New("no key"), k.err)
	}
	return LinkSignature{KeyID: k.ids[0], Bytes: ed25519.Sign(k.priv[0], message(k.ids[0]))}, nil
}

func (k *testReferenceKeys) ReferencePublicKeys() ([]LinkPublicKey, error) {
	if k.err != nil {
		return nil, k.err
	}
	out := make([]LinkPublicKey, len(k.ids))
	for i, id := range k.ids {
		pub, _ := k.priv[i].Public().(ed25519.PublicKey)
		out[i] = LinkPublicKey{ID: id, Key: pub}
	}
	return out, nil
}

var (
	refNow  = time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	refStep = uuid.MustParse("0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c")
)

func codecOf(k *testReferenceKeys) ReferenceCodec { return ReferenceCodec{Signer: k, Keys: k} }

func mintTestToken(t *testing.T, c ReferenceCodec) string {
	t.Helper()
	token, err := c.Mint(42, "exec-7", refStep, SideOutputs, refNow)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	return token
}

// signRaw signs a hand-made payload with the first key: a validly signed
// token whose payload the codec would never mint.
func signRaw(k *testReferenceKeys, payload string) string {
	sig := ed25519.Sign(k.priv[0], referenceSignedBytes([]byte(payload)))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestReferenceTokenRoundTrips(t *testing.T) {
	keys := newTestReferenceKeys(t, "sign-a")
	c := codecOf(keys)
	token := mintTestToken(t, c)
	got, err := c.Verify(token, refNow.Add(time.Hour))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	want := EvidenceReference{SignalID: 42, RunID: "exec-7", StepID: refStep, Side: SideOutputs, Expires: refNow.Add(ReferenceTTL), KeyID: "sign-a"}
	if got != want {
		t.Fatalf("Verify = %+v, want %+v", got, want)
	}
	if len(token) > 300 {
		t.Fatalf("a token is %d bytes; it must fit a SIEM field (a few hundred bytes)", len(token))
	}
}

// Both keys of a rotation verify: a token minted with the old key still
// resolves after the new key starts to sign.
func TestReferenceTokenVerifiesAcrossARotation(t *testing.T) {
	old := newTestReferenceKeys(t, "sign-a")
	token := mintTestToken(t, codecOf(old))
	rotated := &testReferenceKeys{ids: []string{"sign-b", "sign-a"}, priv: []ed25519.PrivateKey{newTestReferenceKeys(t, "x").priv[0], old.priv[0]}}
	if _, err := codecOf(rotated).Verify(token, refNow); err != nil {
		t.Fatalf("a token of the old key is refused after a rotation: %v", err)
	}
}

func TestReferenceTokenRefusesEveryChangedByte(t *testing.T) {
	keys := newTestReferenceKeys(t, "sign-a")
	c := codecOf(keys)
	token := mintTestToken(t, c)
	head, tail, _ := strings.Cut(token, ".")
	payload, _ := base64.RawURLEncoding.DecodeString(head)
	sig, _ := base64.RawURLEncoding.DecodeString(tail)
	enc := base64.RawURLEncoding
	for i := range payload {
		changed := append([]byte(nil), payload...)
		changed[i] ^= 0x01
		if _, err := c.Verify(enc.EncodeToString(changed)+"."+tail, refNow); !errors.Is(err, ErrReferenceInvalid) {
			t.Fatalf("payload byte %d changed: %v, want a refusal", i, err)
		}
	}
	for i := range sig {
		changed := append([]byte(nil), sig...)
		changed[i] ^= 0x01
		if _, err := c.Verify(head+"."+enc.EncodeToString(changed), refNow); !errors.Is(err, ErrReferenceInvalid) {
			t.Fatalf("signature byte %d changed: %v, want a refusal", i, err)
		}
	}
}

// The expiry is signed and has no tolerance: valid one second before it,
// refused at it.
func TestReferenceTokenExpiresExactly(t *testing.T) {
	c := codecOf(newTestReferenceKeys(t, "sign-a"))
	token := mintTestToken(t, c)
	expiry := refNow.Add(ReferenceTTL)
	if _, err := c.Verify(token, expiry.Add(-time.Second)); err != nil {
		t.Fatalf("one second before the expiry: %v", err)
	}
	for _, at := range []time.Time{expiry, expiry.Add(time.Nanosecond), expiry.Add(24 * time.Hour)} {
		if _, err := c.Verify(token, at); !errors.Is(err, errReferenceExpired) || !errors.Is(err, ErrReferenceInvalid) {
			t.Fatalf("at %s: %v, want expired", at, err)
		}
	}
}

func TestReferenceTokenRefusesAnUnknownKeyAndAWrongVersion(t *testing.T) {
	keys := newTestReferenceKeys(t, "sign-a")
	token := mintTestToken(t, codecOf(keys))
	other := newTestReferenceKeys(t, "sign-a")
	if _, err := codecOf(other).Verify(token, refNow); !errors.Is(err, ErrReferenceInvalid) {
		t.Fatalf("a key that is not held: %v", err)
	}
	exp := refNow.Add(time.Hour).Unix()
	const step = "0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c"
	for name, tc := range map[string]struct {
		payload string
		detail  error
	}{
		"wrong version":       {fmt.Sprintf(`{"v":2,"k":"sign-a","s":42,"r":"exec-7","t":%q,"d":"outputs","x":%d}`, step, exp), errReferenceVersion},
		"key id of another":   {fmt.Sprintf(`{"v":1,"k":"sign-z","s":42,"r":"exec-7","t":%q,"d":"outputs","x":%d}`, step, exp), errReferenceKeyID},
		"unknown field":       {fmt.Sprintf(`{"v":1,"k":"sign-a","s":42,"r":"exec-7","t":%q,"d":"outputs","x":%d,"u":7}`, step, exp), errReferenceForm},
		"bad side":            {fmt.Sprintf(`{"v":1,"k":"sign-a","s":42,"r":"exec-7","t":%q,"d":"both","x":%d}`, step, exp), errReferenceForm},
		"non-canonical step":  {fmt.Sprintf(`{"v":1,"k":"sign-a","s":42,"r":"exec-7","t":%q,"d":"outputs","x":%d}`, strings.ToUpper(step), exp), errReferenceForm},
		"no signal":           {fmt.Sprintf(`{"v":1,"k":"sign-a","s":0,"r":"exec-7","t":%q,"d":"outputs","x":%d}`, step, exp), errReferenceForm},
		"trailing json value": {fmt.Sprintf(`{"v":1,"k":"sign-a","s":42,"r":"exec-7","t":%q,"d":"outputs","x":%d}{}`, step, exp), errReferenceForm},
	} {
		_, err := codecOf(keys).Verify(signRaw(keys, tc.payload), refNow)
		if !errors.Is(err, ErrReferenceInvalid) || !errors.Is(err, tc.detail) {
			t.Errorf("%s: %v, want %v", name, err, tc.detail)
		}
	}
	for name, token := range map[string]string{
		"empty": "", "no dot": "abc", "two dots": "a.b.c", "padding": token + "=", "too long": strings.Repeat("a", 2000) + ".b",
	} {
		if _, err := codecOf(keys).Verify(token, refNow); !errors.Is(err, ErrReferenceInvalid) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}
}

// With no signing key there is no token at all, never an unsigned one.
func TestReferenceTokenWithoutAKey(t *testing.T) {
	for name, c := range map[string]ReferenceCodec{
		"no signer":   {},
		"key missing": codecOf(&testReferenceKeys{err: errors.New("missing")}),
	} {
		token, err := c.Mint(42, "exec-7", refStep, SideInputs, refNow)
		if !errors.Is(err, ErrReferenceKeyMissing) || token != "" {
			t.Errorf("%s: %q %v, want no token and ErrReferenceKeyMissing", name, token, err)
		}
	}
	if _, err := (ReferenceCodec{}).Verify(mintTestToken(t, codecOf(newTestReferenceKeys(t, "a"))), refNow); !errors.Is(err, ErrReferenceInvalid) {
		t.Fatalf("Verify with no keys: %v", err)
	}
}

func TestReferenceTokenRefusesBadInputs(t *testing.T) {
	c := codecOf(newTestReferenceKeys(t, "sign-a"))
	for name, mint := range map[string]func() (string, error){
		"no signal": func() (string, error) { return c.Mint(0, "exec-7", refStep, SideInputs, refNow) },
		"no run":    func() (string, error) { return c.Mint(1, "", refStep, SideInputs, refNow) },
		"no step":   func() (string, error) { return c.Mint(1, "exec-7", uuid.Nil, SideInputs, refNow) },
		"bad side":  func() (string, error) { return c.Mint(1, "exec-7", refStep, "all", refNow) },
		"long run":  func() (string, error) { return c.Mint(1, strings.Repeat("r", 129), refStep, SideInputs, refNow) },
	} {
		if token, err := mint(); err == nil || token != "" {
			t.Errorf("%s: %q, want a refusal", name, token)
		}
	}
}

// A token holds ids only: the payload's members are exactly the version,
// the key id, the signal row id, the run id, the step id, the side and the
// expiry. No user id, no address, no content can be added without this
// test failing.
func TestReferenceTokenHoldsIDsOnly(t *testing.T) {
	typ := reflect.TypeFor[referencePayload]()
	allowed := map[string]reflect.Kind{"v": reflect.Int, "k": reflect.String, "s": reflect.Int64, "r": reflect.String, "t": reflect.String, "d": reflect.String, "x": reflect.Int64}
	if typ.NumField() != len(allowed) {
		t.Fatalf("the payload has %d fields, want %d", typ.NumField(), len(allowed))
	}
	for i := range typ.NumField() {
		f := typ.Field(i)
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if kind, ok := allowed[name]; !ok || f.Type.Kind() != kind {
			t.Errorf("payload field %s (%s %s) is not an id field", f.Name, name, f.Type)
		}
	}
	token := mintTestToken(t, codecOf(newTestReferenceKeys(t, "sign-a")))
	head, _, _ := strings.Cut(token, ".")
	raw, _ := base64.RawURLEncoding.DecodeString(head)
	var walked map[string]any
	if err := json.Unmarshal(raw, &walked); err != nil {
		t.Fatal(err)
	}
	idValue := regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	for key, value := range walked {
		if _, ok := allowed[key]; !ok {
			t.Errorf("member %q is not an id member", key)
		}
		switch v := value.(type) {
		case float64:
		case string:
			if !idValue.MatchString(v) || strings.Contains(v, "@") {
				t.Errorf("member %q holds %q, not an id", key, v)
			}
		default:
			t.Errorf("member %q holds a %T", key, value)
		}
	}
}

func TestParseStepRef(t *testing.T) {
	for ref, ok := range map[string]bool{
		refStep.String() + ":outputs":                 true,
		refStep.String() + ":inputs":                  true,
		refStep.String():                              false,
		refStep.String() + ":both":                    false,
		strings.ToUpper(refStep.String()) + ":inputs": false,
		"00000000-0000-0000-0000-000000000000:inputs": false,
		"step-1:inputs":                               false,
		"":                                            false,
	} {
		step, side, got := ParseStepRef(ref)
		if got != ok || (ok && (step != refStep || side == "")) {
			t.Errorf("ParseStepRef(%q) = %v %q %v, want %v", ref, step, side, got, ok)
		}
	}
}
