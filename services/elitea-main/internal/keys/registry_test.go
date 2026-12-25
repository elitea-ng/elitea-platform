package keys_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/keys"
)

const testSecret = "an-application-secret-key-of-32-bytes-or-more"

func fileKey(fill byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32))
}

func newRegistry(t *testing.T, file string, now func() time.Time) *keys.Registry {
	t.Helper()
	options := keys.Options{ApplicationSecret: testSecret, Now: now}
	if file != "" {
		options.File = []byte(file)
	}
	registry, err := keys.New(options)
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

// The fallback must give today's run-token key, or every in-flight run
// token breaks at the upgrade.
func TestTheFallbackEqualsTodaysRunTokenKey(t *testing.T) {
	registry := newRegistry(t, "", nil)
	got := registry.Purpose(keys.RunToken).Key(runtoken.KeyDerivationLabel)
	mac := hmac.New(sha256.New, []byte(testSecret))
	mac.Write([]byte("elitea/run-token/v1"))
	if want := mac.Sum(nil); !bytes.Equal(got, want) {
		t.Fatal("the run_token fallback is not HMAC(APPLICATION_SECRET_KEY, \"elitea/run-token/v1\")")
	}
	if !bytes.Equal(got, runtoken.DeriveKey([]byte(testSecret))) {
		t.Fatal("the run_token fallback differs from runtoken.DeriveKey")
	}
	if registry.Purpose(keys.RunToken).ActiveKeyID() != keys.FallbackKeyID {
		t.Fatalf("the fallback kid is %q", registry.Purpose(keys.RunToken).ActiveKeyID())
	}
}

// Every consumer that used the secret directly gets it back from the
// fallback, so nothing an existing install signed is refused.
func TestTheFallbackKeepsEveryOtherConsumerKey(t *testing.T) {
	registry := newRegistry(t, "", nil)
	if got := registry.Purpose(keys.PAT).Key(keys.RawKey); string(got) != testSecret {
		t.Fatal("the pat fallback is not the secret itself (legacy tokens would stop validating)")
	}
	for _, label := range []string{"elitea-vector-platform-token-v1", "elitea/publish-validation-token/v1"} {
		mac := hmac.New(sha256.New, []byte(testSecret))
		mac.Write([]byte(label))
		purpose := keys.VectorToken
		if strings.Contains(label, "publish") {
			purpose = keys.PublishValidation
		}
		if !bytes.Equal(registry.Purpose(purpose).Key(label), mac.Sum(nil)) {
			t.Fatalf("%s: the fallback is not today's key", label)
		}
	}
	// sso_session signs with the derived key; the raw secret (the pat key)
	// only verifies, until SSOSessionRawSecretUntil.
	sso := registry.Purpose(keys.SSOSession)
	mac := hmac.New(sha256.New, []byte(testSecret))
	mac.Write([]byte("elitea/keys/sso_session/v1"))
	derived := mac.Sum(nil)
	if !keys.SSOSessionSignsDerived || !bytes.Equal(sso.Key(keys.RawKey), derived) {
		t.Fatal("sso_session does not sign with its derived key")
	}
	if !sso.Verify(keys.RawKey, func(key []byte) bool { return string(key) == testSecret }) {
		t.Fatal("sso_session no longer verifies the raw secret inside its window")
	}
}

func TestDistinctPurposesNeverShareAKey(t *testing.T) {
	owner := map[string]keys.Name{}
	for _, purpose := range keys.Names() {
		for _, label := range keys.Labels(purpose) {
			if other, dup := owner[label]; dup && label != keys.RawKey {
				t.Fatalf("label %q belongs to %s and %s", label, other, purpose)
			}
			owner[label] = purpose
		}
	}
	file := `{"purposes":{"run_token":{"active":"k1","keys":{"k1":{"key":"` + fileKey(1) + `"}}},` +
		`"vector_token":{"active":"k1","keys":{"k1":{"key":"` + fileKey(2) + `"}}},` +
		`"sso_session":{"active":"k1","keys":{"k1":{"key":"` + fileKey(6) + `"}}}}}`
	for name, registry := range map[string]*keys.Registry{
		"fallback": newRegistry(t, "", nil),
		"file":     newRegistry(t, file, nil),
	} {
		seen := map[string]keys.Name{}
		for _, purpose := range keys.Names() {
			for _, label := range keys.Labels(purpose) {
				for _, key := range registry.Purpose(purpose).VerificationKeys(label) {
					if name == "fallback" && purpose == keys.SSOSession && key.ID == "app-raw" {
						// The one documented overlap: the raw secret (the
						// pat key) verifies sso_session cookies signed
						// before the derived key signed them, until
						// keys.SSOSessionRawSecretUntil. A keys file entry
						// separates them at once.
						continue
					}
					if other, dup := seen[string(key.Secret)]; dup && other != purpose {
						t.Fatalf("%s: %s and %s share a key", name, other, purpose)
					}
					seen[string(key.Secret)] = purpose
				}
			}
		}
		// A label another purpose declares gets no key.
		if registry.Purpose(keys.VectorToken).Key(runtoken.KeyDerivationLabel) != nil {
			t.Fatalf("%s: vector_token derived a key under run_token's label", name)
		}
		if registry.Purpose(keys.RunToken).Key(keys.RawKey) != nil {
			t.Fatalf("%s: run_token answered the raw root", name)
		}
	}
}

func TestFileKeysWin(t *testing.T) {
	file := `{"purposes":{"run_token":{"active":"k2","keys":{"k2":{"key":"` + fileKey(7) + `"}}}}}`
	registry := newRegistry(t, file, nil)
	run := registry.Purpose(keys.RunToken)
	if run.Source() != keys.SourceFile || run.ActiveKeyID() != "k2" {
		t.Fatalf("run_token = %v", run)
	}
	if bytes.Equal(run.Key(runtoken.KeyDerivationLabel), runtoken.DeriveKey([]byte(testSecret))) {
		t.Fatal("the file key did not win over APPLICATION_SECRET_KEY")
	}
	mac := hmac.New(sha256.New, bytes.Repeat([]byte{7}, 32))
	mac.Write([]byte(runtoken.KeyDerivationLabel))
	if !bytes.Equal(run.Key(runtoken.KeyDerivationLabel), mac.Sum(nil)) {
		t.Fatal("the file key is not derived as HMAC(file key, label)")
	}
	// Without the fallback kid in the file, a token of the old key is refused.
	if _, ok := run.VerificationKey(keys.FallbackKeyID, runtoken.KeyDerivationLabel); ok {
		t.Fatal("the fallback kid verifies although the file does not keep it")
	}
	// A purpose the file does not name keeps the fallback.
	if registry.Purpose(keys.VectorToken).Source() != keys.SourceFallback {
		t.Fatal("an unnamed purpose lost its fallback")
	}
	if got := registry.FilePurposes(); len(got) != 1 || got[0] != keys.RunToken {
		t.Fatalf("file purposes = %v", got)
	}
	// A file key is never handed out as itself.
	sso := newRegistry(t, `{"purposes":{"sso_session":{"active":"k1","keys":{"k1":{"key":"`+fileKey(8)+`"}}}}}`, nil)
	if got := sso.Purpose(keys.SSOSession).Key(keys.RawKey); got == nil || bytes.Equal(got, bytes.Repeat([]byte{8}, 32)) {
		t.Fatal("RawKey answered a file key itself")
	}
}

// A run token signed under kid A verifies while A is inside its overlap
// window and is refused after it.
func TestARunTokenOfARetiredKidVerifiesOnlyInsideItsWindow(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := now
	tick := func() time.Time { return clock }
	before := newRegistry(t, `{"purposes":{"run_token":{"active":"a","keys":{"a":{"key":"`+fileKey(3)+`"}}}}}`, tick)
	signerA := rotatingSigner(t, before.Purpose(keys.RunToken))
	token, err := signerA.Issue(testBinding())
	if err != nil {
		t.Fatal(err)
	}

	rotated := newRegistry(t, `{"purposes":{"run_token":{"active":"b","keys":{`+
		`"b":{"key":"`+fileKey(4)+`"},`+
		`"a":{"key":"`+fileKey(3)+`","verify_until":"2026-12-10T18:00:00Z"}}}}}`, tick)
	signerB := rotatingSigner(t, rotated.Purpose(keys.RunToken))
	if _, err := signerB.Verify(token, runtoken.AudienceModelGateway); err != nil {
		t.Fatalf("a token of kid a is refused inside its window: %v", err)
	}
	fresh, err := signerB.Issue(testBinding())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := signerA.Verify(fresh, runtoken.AudienceModelGateway); err == nil {
		t.Fatal("a signer without kid b accepted a kid b token")
	}
	clock = now.Add(6 * time.Hour)
	if _, err := signerB.Verify(token, runtoken.AudienceModelGateway); err == nil {
		t.Fatal("a token of kid a verified after its window")
	}
	if _, err := signerB.Verify(fresh, runtoken.AudienceModelGateway); err != nil {
		t.Fatalf("a token of the active kid is refused: %v", err)
	}
}

// Moving from APPLICATION_SECRET_KEY to a file key is a rotation: the "app"
// kid (no key) keeps verifying the tokens signed before, which carry no kid.
func TestMovingToAFileKeyKeepsTodaysTokensForTheWindow(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := now
	legacy, err := runtoken.NewSigner(runtoken.DeriveKey([]byte(testSecret)))
	if err != nil {
		t.Fatal(err)
	}
	token, err := legacy.Issue(testBinding())
	if err != nil {
		t.Fatal(err)
	}
	registry := newRegistry(t, `{"purposes":{"run_token":{"active":"k1","keys":{`+
		`"k1":{"key":"`+fileKey(5)+`"},"app":{"verify_until":"2026-12-11T12:00:00Z"}}}}}`,
		func() time.Time { return clock })
	signer := rotatingSigner(t, registry.Purpose(keys.RunToken))
	if _, err := signer.Verify(token, runtoken.AudienceModelGateway); err != nil {
		t.Fatalf("a token from before the move is refused: %v", err)
	}
	clock = now.Add(25 * time.Hour)
	if _, err := signer.Verify(token, runtoken.AudienceModelGateway); err == nil {
		t.Fatal("a token from before the move verified after the window")
	}
}

func TestTheFormRootReplacesTheRunTokenFallback(t *testing.T) {
	registry := newRegistry(t, "", nil).WithFallbackRoot(keys.RunToken, []byte("form-pat-signing-key"))
	if !bytes.Equal(registry.Purpose(keys.RunToken).Key(runtoken.KeyDerivationLabel),
		runtoken.DeriveKey([]byte("form-pat-signing-key"))) {
		t.Fatal("the Form deployment's run-token key changed")
	}
	if registry.Purpose(keys.VectorToken).Key("elitea-vector-platform-token-v1") == nil {
		t.Fatal("another purpose lost its fallback")
	}
}

func TestTheFileIsRefusedWhenUnsafe(t *testing.T) {
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	cases := map[string]string{
		"not json":           `{`,
		"unknown field":      `{"purposes":{},"extra":1}`,
		"unknown purpose":    `{"purposes":{"mystery":{"active":"k","keys":{"k":{"key":"` + fileKey(1) + `"}}}}}`,
		"callback purpose":   `{"purposes":{"subapp_callback":{"active":"k","keys":{"k":{"key":"` + fileKey(1) + `"}}}}}`,
		"pat purpose":        `{"purposes":{"pat":{"active":"k","keys":{"k":{"key":"` + fileKey(1) + `"}}}}}`,
		"short key":          `{"purposes":{"run_token":{"active":"k","keys":{"k":{"key":"c2hvcnQ"}}}}}`,
		"no active":          `{"purposes":{"run_token":{"active":"x","keys":{"k":{"key":"` + fileKey(1) + `"}}}}}`,
		"open-ended old key": `{"purposes":{"run_token":{"active":"k","keys":{"k":{"key":"` + fileKey(1) + `"},"j":{"key":"` + fileKey(2) + `"}}}}}`,
		"active with window": `{"purposes":{"run_token":{"active":"k","keys":{"k":{"key":"` + fileKey(1) + `","verify_until":"` + future + `"}}}}}`,
		"window far ahead":   `{"purposes":{"run_token":{"active":"k","keys":{"k":{"key":"` + fileKey(1) + `"},"j":{"key":"` + fileKey(2) + `","verify_until":"2099-01-01T00:00:00Z"}}}}}`,
		"key reused by kids": `{"purposes":{"run_token":{"active":"k","keys":{"k":{"key":"` + fileKey(1) + `"},"j":{"key":"` + fileKey(1) + `","verify_until":"` + future + `"}}}}}`,
		"key reused by purposes": `{"purposes":{"run_token":{"active":"k","keys":{"k":{"key":"` + fileKey(1) + `"}}},` +
			`"vector_token":{"active":"k","keys":{"k":{"key":"` + fileKey(1) + `"}}}}}`,
		"application secret reused": `{"purposes":{"run_token":{"active":"k","keys":{"k":{"key":"` +
			base64.RawURLEncoding.EncodeToString([]byte(testSecret)) + `"}}}}}`,
		"fallback kid with a key": `{"purposes":{"run_token":{"active":"app","keys":{"app":{"key":"` + fileKey(1) + `"}}}}}`,
		"purpose listed twice": `{"purposes":{"run_token":{"active":"k","keys":{"k":{"key":"` + fileKey(1) + `"}}},` +
			`"run_token":{"active":"k","keys":{"k":{"key":"` + fileKey(2) + `"}}}}}`,
	}
	for name, file := range cases {
		_, err := keys.New(keys.Options{ApplicationSecret: testSecret, File: []byte(file)})
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), fileKey(1)) || strings.Contains(err.Error(), testSecret) {
			t.Errorf("%s: the error carries key material", name)
		}
	}
	// The fallback kid needs APPLICATION_SECRET_KEY behind it.
	if _, err := keys.New(keys.Options{File: []byte(`{"purposes":{"run_token":{"active":"k","keys":{` +
		`"k":{"key":"` + fileKey(1) + `"},"app":{"verify_until":"` + future + `"}}}}}`)}); err == nil {
		t.Error("the fallback kid was accepted without APPLICATION_SECRET_KEY")
	}
}

func TestWithoutAnyKeyAPurposeIsUnconfigured(t *testing.T) {
	registry, err := keys.New(keys.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range keys.Names() {
		if registry.Purpose(name).Configured() || registry.Purpose(name).Key(keys.Labels(name)[0]) != nil {
			t.Fatalf("%s has a key without any source", name)
		}
	}
	if keys.Ephemeral(keys.PublishValidation).Key(keys.Labels(keys.PublishValidation)[0]) == nil {
		t.Fatal("an ephemeral purpose has no key")
	}
}

func TestFromEnvReadsTheMountedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "keys.json")
	file := `{"purposes":{"vector_token":{"active":"k1","keys":{"k1":{"key":"` + fileKey(9) + `"}}}}}`
	if err := os.WriteFile(path, []byte(file), 0o444); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{keys.ApplicationSecretEnv: testSecret, keys.FileEnv: path}
	registry, err := keys.FromEnv(func(name string) (string, bool) { value, ok := env[name]; return value, ok })
	if err != nil {
		t.Fatal(err)
	}
	if registry.Purpose(keys.VectorToken).Source() != keys.SourceFile || !registry.FileSet() {
		t.Fatal("the file was not read")
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := keys.FromEnv(func(name string) (string, bool) { value, ok := env[name]; return value, ok }); err == nil ||
		!strings.Contains(err.Error(), keys.FileEnv) || !strings.Contains(err.Error(), "keys file") ||
		strings.Contains(err.Error(), "key ring") {
		t.Fatalf("a file others can write was accepted, or the refusal misnames the file: %v", err)
	}
	env = map[string]string{keys.ApplicationSecretEnv: "short"}
	if _, err := keys.FromEnv(func(name string) (string, bool) { value, ok := env[name]; return value, ok }); err == nil {
		t.Fatal("a weak APPLICATION_SECRET_KEY was accepted")
	}
}

func TestNoFormCarriesKeyMaterial(t *testing.T) {
	purpose := newRegistry(t, "", nil).Purpose(keys.PAT)
	for _, form := range []string{purpose.String(), purpose.GoString(),
		purpose.VerificationKeys(keys.RawKey)[0].String()} {
		if strings.Contains(form, testSecret) {
			t.Fatalf("a string form carries the key: %s", form)
		}
	}
}

func rotatingSigner(t *testing.T, purpose *keys.Purpose) *runtoken.Signer {
	t.Helper()
	signer, err := runtoken.NewRotatingSigner(purpose.ActiveKeyID(), purpose.Key(runtoken.KeyDerivationLabel),
		func(kid string) ([]byte, bool) { return purpose.VerificationKey(kid, runtoken.KeyDerivationLabel) })
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func testBinding() runtoken.Binding {
	return runtoken.Binding{ExecutionID: "exec-1", Generation: 1, ClaimID: "claim-1",
		FenceToken: bytes.Repeat([]byte{1}, 32), ProjectID: objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(3), TokenID: objectids.V4FromTestNumber[objectids.TokenID](9)}
}

// Under the fallback kid a token carries no kid tag, so its form is the one
// a replica of the previous release verifies; a keys-file kid carries its tag.
func TestActiveKeyIDTagIsEmptyUnderTheFallbackKid(t *testing.T) {
	fallback, err := keys.New(keys.Options{ApplicationSecret: testSecret})
	if err != nil {
		t.Fatal(err)
	}
	if tag := fallback.Purpose(keys.PublishValidation).ActiveKeyIDTag(); tag != "" {
		t.Fatalf("fallback tag = %q, want empty", tag)
	}
	if tag := keys.Ephemeral(keys.PublishValidation).WithoutKeys().ActiveKeyIDTag(); tag != "" {
		t.Fatalf("unconfigured tag = %q, want empty", tag)
	}
	file := []byte(`{"purposes":{"publish_validation":{"active":"k2","keys":{` +
		`"k2":{"key":"` + strings.Repeat("A", 42) + `w"}}}}}`)
	rotated, err := keys.New(keys.Options{ApplicationSecret: testSecret, File: file})
	if err != nil {
		t.Fatal(err)
	}
	if tag := rotated.Purpose(keys.PublishValidation).ActiveKeyIDTag(); tag != keys.KeyIDTag("k2") {
		t.Fatalf("file tag = %q, want %q", tag, keys.KeyIDTag("k2"))
	}
}
