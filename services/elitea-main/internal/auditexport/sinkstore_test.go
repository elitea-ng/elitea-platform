package auditexport

// The administrator sink store (ADR-0058 E4.3a, issue 2390) without a
// database: the read model carries the identity mode and never a secret,
// a write that carries a secret fails closed without the vault master key,
// the AAD binds a ciphertext to its sink and name, and the operator switch
// refuses before anything is read. The database paths are in
// sinkstore_postgres_integration_test.go.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// The secret values of these tests: every failing path and read is
// searched for them.
const (
	testSigningSecret = "sink-store-signing-secret-0123456789abcdef"
	testHeaderValue   = "sink-store-otlp-api-key-0123456789abcdef"
)

func testHMACDocument() []byte {
	return fmt.Appendf(nil, `{"keys":[{"id":"k1","secret":%q,"created":"2026-12-01T00:00:00Z"}]}`, testSigningSecret)
}

func testOTLPHeaders() []byte {
	return fmt.Appendf(nil, `{"x-api-key":%q}`, testHeaderValue)
}

// noWriteDB fails the test on any database use: a refusal must come before
// the first statement.
type noWriteDB struct{ t *testing.T }

func (d noWriteDB) Begin(context.Context) (pgx.Tx, error) {
	d.t.Error("the refused call began a transaction")
	return nil, errors.New("no transaction")
}

func (d noWriteDB) QueryRow(context.Context, string, ...any) pgx.Row {
	d.t.Error("the refused call read the database")
	return fakeRow{err: errors.New("no query")}
}

func (d noWriteDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	d.t.Error("the refused call read the database")
	return nil, errors.New("no query")
}

func newUnitSinkService(t *testing.T, sealer *SinkSecretSealer, enabled bool) *SinkService {
	t.Helper()
	identity := mustIdentityService(t, IdentityService{DB: noWriteDB{t: t}, AdminAudit: &recordingRecorder{}, Appender: &recordingAppender{}})
	svc, err := NewSinkService(SinkService{DB: noWriteDB{t: t}, Sealer: sealer, Identity: identity,
		Enabled: func() bool { return enabled },
		Targets: func() TargetPolicy { return TargetPolicy{Targets: []AllowedTarget{{Host: "siem.acme.example"}}} }})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func assertNoSecret(t *testing.T, where string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		for _, secret := range []string{testSigningSecret, testHeaderValue} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s carries a secret value: %s", where, text)
			}
		}
	}
}

// With no vault master key, a create or an update that carries a secret
// is refused with a stable code, writes nothing, and names no value.
func TestSinkWriteWithASecretFailsClosedWithoutTheMasterKey(t *testing.T) {
	svc := newUnitSinkService(t, nil, true)
	actor := SinkActor{UserID: objectids.UserIDFromTestNumber(7)}
	in := SinkInput{Name: "admin_siem", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in",
		Secrets: map[string]SinkSecret{SecretHMACKeys: NewSinkSecret(testHMACDocument())}}
	_, err := svc.Create(context.Background(), in, actor)
	var refusal *SinkError
	if !errors.As(err, &refusal) || refusal.Code != SinkErrSecretKeyUnavailable || !errors.Is(err, ErrSinkSecretKeyUnavailable) {
		t.Fatalf("a create with a secret and no master key: %v", err)
	}
	assertNoSecret(t, "the refusal", err.Error(), fmt.Sprintf("%+v", err))
	_, err = svc.Update(context.Background(), "00000000-0000-4000-8000-000000000001",
		SinkPatch{Secrets: map[string]SinkSecret{SecretHMACKeys: NewSinkSecret(testHMACDocument())}}, actor)
	if !errors.As(err, &refusal) || refusal.Code != SinkErrSecretKeyUnavailable {
		t.Fatalf("an update with a secret and no master key: %v", err)
	}
	assertNoSecret(t, "the refusal", err.Error())
	// The sealer itself refuses too.
	var nilSealer *SinkSecretSealer
	if _, err := nilSealer.seal("id", SecretHMACKeys, []byte("x")); !errors.Is(err, ErrSinkSecretKeyUnavailable) {
		t.Fatalf("a nil sealer sealed: %v", err)
	}
	if _, err := (SealedSinkSecrets{}).OpenSinkSecrets(context.Background(), "id"); !errors.Is(err, ErrSinkSecretKeyUnavailable) {
		t.Fatalf("an opener without a sealer opened: %v", err)
	}
}

// With the operator switch off, create and update answer
// administrator_sinks_disabled before anything is read.
func TestAdministratorSinksDisabledRefusesCreateAndUpdate(t *testing.T) {
	svc := newUnitSinkService(t, nil, false)
	actor := SinkActor{UserID: objectids.UserIDFromTestNumber(7)}
	var refusal *SinkError
	if _, err := svc.Create(context.Background(), SinkInput{Name: "admin_siem", Type: SinkTypeWebhook}, actor); !errors.As(err, &refusal) ||
		refusal.Code != SinkErrAdministratorSinksDisabled {
		t.Fatalf("a create with the switch off: %v", err)
	}
	if _, err := svc.Update(context.Background(), "x", SinkPatch{}, actor); !errors.As(err, &refusal) ||
		refusal.Code != SinkErrAdministratorSinksDisabled {
		t.Fatalf("an update with the switch off: %v", err)
	}
	for name, lookup := range map[string]map[string]string{"unset": {}, "true": {EnvAdministratorSinksEnabled: "true"}} {
		if on, err := AdministratorSinksFromEnv(env(lookup)); err != nil || !on {
			t.Errorf("%s: %v %v, want on", name, on, err)
		}
	}
	if on, err := AdministratorSinksFromEnv(env(map[string]string{EnvAdministratorSinksEnabled: "false"})); err != nil || on {
		t.Fatalf("false: %v %v", on, err)
	}
	if _, err := AdministratorSinksFromEnv(env(map[string]string{EnvAdministratorSinksEnabled: "maybe"})); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("a bad value: %v", err)
	}
	// A project sink is not behind the operator switch: the platform
	// setting project_sinks_enabled decides it (sink_set.go).
	if got := ServedOrigins(false); len(got) != 2 || got[0] != SinkOriginOperator || got[1] != SinkOriginProject {
		t.Fatalf("served origins with the switch off: %v", got)
	}
	if got := ServedOrigins(true); len(got) != 3 || got[1] != SinkOriginAdministrator || got[2] != SinkOriginProject {
		t.Fatalf("served origins with the switch on: %v", got)
	}
}

// The refusals before the database: names an administrator cannot take,
// mounted secret files, an unknown secret name, a secret that does not
// parse, a missing required secret, a target off the allowlist and a
// private egress name for another host. None names a value.
func TestSinkCreateRefusals(t *testing.T) {
	sealer, err := NewSinkSecretSealer(vaultsealtest.Ring(vaultsealtest.Raw(0x5a)))
	if err != nil {
		t.Fatal(err)
	}
	svc := newUnitSinkService(t, sealer, true)
	svc.OperatorNames = func() []string { return []string{"siem_eu"} }
	hmac := map[string]SinkSecret{SecretHMACKeys: NewSinkSecret(testHMACDocument())}
	cases := []struct {
		name string
		in   SinkInput
		code string
	}{
		{"the otlp environment name", SinkInput{Name: "otlp", Type: SinkTypeOTLP}, SinkErrNameTaken},
		{"the webhook environment name", SinkInput{Name: "webhook", Type: SinkTypeWebhook}, SinkErrNameTaken},
		{"an operator name", SinkInput{Name: "siem_eu", Type: SinkTypeWebhook}, SinkErrNameTaken},
		{"the decode label", SinkInput{Name: DecodeSinkName, Type: SinkTypeWebhook}, SinkErrNameTaken},
		{"a bad name", SinkInput{Name: "Admin SIEM", Type: SinkTypeWebhook}, SinkErrNameInvalid},
		{"a mounted key file", SinkInput{Name: "a", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in",
			Options: map[string]any{OptionKeysFile: "keys.json"}, Secrets: hmac}, SinkErrInvalidDefinition},
		{"an unknown secret", SinkInput{Name: "a", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in",
			Secrets: map[string]SinkSecret{"hmac_keys": hmac[SecretHMACKeys], "otlp_headers": NewSinkSecret(testOTLPHeaders())}}, SinkErrSecretUnknown},
		{"a secret that does not parse", SinkInput{Name: "a", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in",
			Secrets: map[string]SinkSecret{SecretHMACKeys: NewSinkSecret([]byte(testSigningSecret))}}, SinkErrSecretInvalid},
		{"no signing keys", SinkInput{Name: "a", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in"}, SinkErrSecretRequired},
		{"a target off the list", SinkInput{Name: "a", Type: SinkTypeWebhook, Target: "https://evil.example/in", Secrets: hmac}, SinkErrTargetNotAllowed},
		{"another host's private egress", SinkInput{Name: "a", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in",
			Options: map[string]any{OptionEgressAllowlist: []any{"10.0.0.0/8"}}, Secrets: hmac}, SinkErrInvalidDefinition},
		{"an unknown format", SinkInput{Name: "a", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in", Secrets: hmac,
			Format: "splunk_hec"}, SinkErrInvalidDefinition},
		{"ocsf on otlp", SinkInput{Name: "a", Type: SinkTypeOTLP, Target: "https://siem.acme.example", Format: FormatOCSF}, SinkErrInvalidDefinition},
		{"ocsf in the envelope", SinkInput{Name: "a", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in", Secrets: hmac,
			Format: FormatOCSF, Framing: FramingEnvelope}, SinkErrInvalidDefinition},
		{"a bad identity mode", SinkInput{Name: "a", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in", Secrets: hmac,
			IdentityMode: "anonymous"}, SinkErrInvalidIdentityMode},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := svc.Create(context.Background(), c.in, SinkActor{UserID: objectids.UserIDFromTestNumber(7)})
			var refusal *SinkError
			if !errors.As(err, &refusal) || refusal.Code != c.code {
				t.Fatalf("Create: %v, want code %s", err, c.code)
			}
			assertNoSecret(t, "the refusal", err.Error())
		})
	}
	if _, err := svc.Create(context.Background(), SinkInput{Name: "a"}, SinkActor{}); !errors.Is(err, ErrNoActor) {
		t.Fatalf("a create without an actor: %v", err)
	}
}

// The read model carries the identity mode, every secret name the type
// takes with whether it is set and when it changed, never a value, and
// whether the export delivers to the sink.
func TestSinkReadModelCarriesTheIdentityModeAndNoSecret(t *testing.T) {
	at := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	for _, mode := range []string{IdentityIdentified, IdentityPseudonymous} {
		record := AdminSink{ID: "s1", Name: "admin_siem", Type: SinkTypeWebhook, Origin: SinkOriginAdministrator,
			Enabled: true, IdentityMode: mode}
		view := sinkView(record, []storedSecret{{sink: "s1", name: SecretHMACKeys, at: at}, {sink: "s2", name: SecretPseudonymKey, at: at}}, true)
		if view.IdentityMode != mode {
			t.Fatalf("the read model's identity mode %q, want %q", view.IdentityMode, mode)
		}
		want := map[string]bool{SecretHMACKeys: true, SecretPseudonymKey: false, SecretStaticHeaders: false, SecretHECToken: false,
			SecretOAuthClientSecret: false, SecretOAuthClientKey: false}
		if len(view.Secrets) != len(want) {
			t.Fatalf("secrets %+v, want every name the type takes", view.Secrets)
		}
		for _, s := range view.Secrets {
			if s.Set != want[s.Name] || (s.Set && (s.UpdatedAt == nil || !s.UpdatedAt.Equal(at))) {
				t.Fatalf("secret %+v", s)
			}
		}
		if view.Delivery != SinkDeliveryActive {
			t.Fatalf("delivery %q", view.Delivery)
		}
		if off := sinkView(record, nil, false); off.Delivery != SinkDeliveryAdministratorSinksDisabled || off.IdentityMode != mode {
			t.Fatalf("with the switch off: %q %q", off.Delivery, off.IdentityMode)
		}
		record.Enabled = false
		if disabled := sinkView(record, nil, true); disabled.Delivery != SinkDeliveryDisabled {
			t.Fatalf("a disabled record: %q", disabled.Delivery)
		}
	}
	operator := sinkView(AdminSink{ID: "o", Name: "siem_eu", Type: SinkTypeOTLP, Origin: SinkOriginOperator, Enabled: true, IdentityMode: IdentityIdentified}, nil, false)
	if operator.Delivery != SinkDeliveryActive {
		t.Fatalf("an operator sink with the administrator switch off: %q", operator.Delivery)
	}
	// A secret wrapper never prints, marshals or logs its value.
	secret := NewSinkSecret([]byte(testSigningSecret))
	encoded, _ := json.Marshal(struct{ S SinkSecret }{secret})
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("x", "secret", secret)
	assertNoSecret(t, "the secret wrapper", fmt.Sprint(secret), fmt.Sprintf("%v %+v %#v %s %q", secret, secret, secret, secret, secret),
		string(encoded), logged.String())
	if string(secret.Reveal()) != testSigningSecret {
		t.Fatal("Reveal does not return the value")
	}
}

// A ciphertext sealed for one sink or one name does not open for another,
// nor under another key version.
func TestSealedSinkSecretIsBoundToItsSinkAndName(t *testing.T) {
	sealer, err := NewSinkSecretSealer(vaultsealtest.Ring(vaultsealtest.Raw(0x5a)))
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := sealer.seal("sink-a", SecretHMACKeys, testHMACDocument())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ciphertext, []byte(testSigningSecret)) {
		t.Fatal("the ciphertext holds the plaintext")
	}
	plain, err := sealer.open("sink-a", SecretHMACKeys, currentSinkSecretKeyVersion, ciphertext)
	if err != nil || !bytes.Equal(plain, testHMACDocument()) {
		t.Fatalf("open: %v", err)
	}
	for name, open := range map[string]func() ([]byte, error){
		"another sink":        func() ([]byte, error) { return sealer.open("sink-b", SecretHMACKeys, 1, ciphertext) },
		"another name":        func() ([]byte, error) { return sealer.open("sink-a", SecretOTLPHeaders, 1, ciphertext) },
		"another key version": func() ([]byte, error) { return sealer.open("sink-a", SecretHMACKeys, 2, ciphertext) },
	} {
		if _, err := open(); !errors.Is(err, ErrSinkSecretIntegrity) {
			t.Errorf("%s: %v, want ErrSinkSecretIntegrity", name, err)
		}
	}
	other, _ := NewSinkSecretSealer(vaultsealtest.Ring(vaultsealtest.Raw(0x6b)))
	if _, err := other.open("sink-a", SecretHMACKeys, 1, ciphertext); !errors.Is(err, ErrSinkSecretIntegrity) {
		t.Fatalf("another master key: %v", err)
	}
	// The rotation's table reads the same additional data.
	aad, err := SinkSecretsTable().AAD("ciphertext", []any{"sink-a", SecretHMACKeys, int32(1)})
	if err != nil || !bytes.Equal(aad, sinkSecretAAD("sink-a", SecretHMACKeys, 1)) {
		t.Fatalf("the rotation table's additional data differs: %v", err)
	}
	if err := SinkSecretsTable().Validate(); err != nil {
		t.Fatal(err)
	}
}

// fakeSecrets is a SinkSecretOpener over fixed plaintexts.
type fakeSecrets map[string][]byte

func (f fakeSecrets) OpenSinkSecrets(context.Context, string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for k, v := range f {
		out[k] = bytes.Clone(v)
	}
	return out, nil
}

// The factory builds an administrator record from its sealed secrets and
// hands their credential values to the allowlist check, so a target that
// pins a credential fingerprint admits it; without the opener the record
// is unavailable, its events wait, and the log names no value.
func TestSinkFactoryBuildsAnAdministratorSinkFromItsSealedSecrets(t *testing.T) {
	approved := CredentialFingerprint(policyKey, []byte(testHeaderValue))
	policy := TargetPolicy{Keys: staticKeys{policyKey}, Targets: []AllowedTarget{
		{Host: "http-intake.logs.datadoghq.eu", CredentialFingerprints: []string{approved}},
	}}
	record := StoredSink{ID: "s1", Name: "dd", Type: SinkTypeOTLP, Origin: SinkOriginAdministrator,
		Target: "https://http-intake.logs.datadoghq.eu", Format: FormatElitea, Framing: FramingEnvelope, AuthMode: AuthModeHeaders,
		Options: map[string]any{}, Version: 1}
	f := &SinkFactory{Secrets: fakeSecrets{SecretOTLPHeaders: testOTLPHeaders()}, Targets: func() TargetPolicy { return policy },
		Pipeline: PipelineConfig{Metrics: NewMetrics()}}
	built, err := f.buildRaw(context.Background(), record)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	defer func() { _ = built.close(context.Background()) }()
	if len(built.credentials) != 1 || string(built.credentials[0]) != testHeaderValue {
		t.Fatalf("the built credentials are not the sealed header value (%d)", len(built.credentials))
	}
	if err := policy.Check(TargetSink{Origin: record.Origin, Type: record.Type, Target: record.Target, Credentials: built.credentials}); err != nil {
		t.Fatalf("the built credential is not approved: %v", err)
	}
	if _, err := built.pseudonymKeys.PseudonymKeys("dd"); !errors.Is(err, ErrPseudonymKeyUnavailable) {
		t.Fatalf("a sink with no sealed pseudonym key has keys: %v", err)
	}
	webhook := StoredSink{ID: "s2", Name: "hook", Type: SinkTypeWebhook, Origin: SinkOriginAdministrator,
		Target: "https://siem.acme.example/in", Options: map[string]any{}, Version: 1}
	hooked, err := (&SinkFactory{Secrets: fakeSecrets{SecretHMACKeys: testHMACDocument()}}).buildRaw(context.Background(), webhook)
	if err != nil || len(hooked.credentials) != 1 || string(hooked.credentials[0]) != testSigningSecret {
		t.Fatalf("the webhook's credentials: %v", err)
	}
	// An administrator ocsf record builds through the same factory. The
	// projection is installed by ocsf_format_test.go's init (elitea-main
	// installs it at boot; this package cannot import the mapper).
	ocsfHook := webhook
	ocsfHook.Format, ocsfHook.Framing = FormatOCSF, FramingJSONArray
	if _, err := (&SinkFactory{Secrets: fakeSecrets{SecretHMACKeys: testHMACDocument()}}).buildRaw(context.Background(), ocsfHook); err != nil {
		t.Fatalf("an ocsf webhook: %v", err)
	}
	// A record whose signing keys are not set cannot be built.
	if _, err := (&SinkFactory{Secrets: fakeSecrets{}}).buildRaw(context.Background(), webhook); err == nil ||
		!strings.Contains(err.Error(), SecretHMACKeys) {
		t.Fatalf("a webhook without its keys: %v", err)
	}
	// Without an opener (no vault master key) the record is unavailable.
	var logged bytes.Buffer
	unavailable := &SinkFactory{Logger: slog.New(slog.NewTextHandler(&logged, nil)), Targets: func() TargetPolicy { return policy },
		Pipeline: PipelineConfig{Metrics: NewMetrics()}}
	sinks := unavailable.For(context.Background(), []StoredSink{record})
	if len(sinks) != 1 {
		t.Fatalf("%d sinks", len(sinks))
	}
	// The target check refuses first (no credential to match the pin);
	// the unavailable sink behind it would refuse too. Both are transient.
	if err := sinks[0].Send(context.Background(), testEvents(1, 1)); !errors.Is(err, ErrCredentialNotApproved) {
		t.Fatalf("a send without the master key: %v", err)
	}
	if !strings.Contains(logged.String(), ErrSinkSecretKeyUnavailable.Error()) {
		t.Fatalf("the build log does not say why: %s", logged.String())
	}
	assertNoSecret(t, "the build log", logged.String())
}

// A rotation of an administrator sink's pseudonym key generates a newer
// key beside the one in effect.
func TestNewPseudonymKeyDocumentKeepsTheKeyInEffect(t *testing.T) {
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	first, id, err := newPseudonymKeyDocument(nil, now)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := keys.ParseSymmetric(first)
	if err != nil || len(parsed) != 1 || parsed[0].ID != id {
		t.Fatalf("the first document: %v %+v", err, parsed)
	}
	second, next, err := newPseudonymKeyDocument(parsed, now) // same second: the new key is still newer
	if err != nil {
		t.Fatal(err)
	}
	both, err := keys.ParseSymmetric(second)
	if err != nil || len(both) != 2 || both[0].ID != id || both[1].ID != next || !both[1].Created.After(both[0].Created) {
		t.Fatalf("the rotated document: %v %+v", err, both)
	}
}

// The credentials of an administrator webhook are the values its auth mode
// sends: the static header values, the signing secrets, or both. A secret
// the mode does not read cannot satisfy a fingerprint pin, and a write of
// one is refused.
func TestSealedWebhookCredentialsFollowTheAuthMode(t *testing.T) {
	headers := []byte(`{"X-Api-Key":"intake-api-key-0001"}`)
	secrets := map[string][]byte{SecretHMACKeys: testHMACDocument(), SecretStaticHeaders: headers}
	for mode, want := range map[string][]string{
		AuthModeHMAC:             {testSigningSecret},
		AuthModeStaticHeader:     {"intake-api-key-0001"},
		AuthModeStaticHeaderHMAC: {"intake-api-key-0001", testSigningSecret},
	} {
		var got []string
		for _, c := range sinkCredentials(SinkDefinition{Type: SinkTypeWebhook, AuthMode: mode}, secrets) {
			got = append(got, string(c))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: credentials %d, want %d in order", mode, len(got), len(want))
		}
	}
	svc := &SinkService{Sealer: &SinkSecretSealer{}}
	def := SinkDefinition{Type: SinkTypeWebhook, AuthMode: AuthModeHMAC}
	var refusal *SinkError
	if _, err := svc.checkSecrets(def, map[string]SinkSecret{SecretStaticHeaders: NewSinkSecret(headers)}, nil); !errors.As(err, &refusal) || refusal.Code != SinkErrSecretUnknown {
		t.Fatalf("static_headers on an hmac sink: %v", err)
	}
	def.AuthMode = AuthModeStaticHeader
	if err := checkRequiredSecrets(def, map[string][]byte{SecretHMACKeys: testHMACDocument()}); !errors.As(err, &refusal) || refusal.Code != SinkErrSecretRequired {
		t.Fatalf("a static_header sink without its headers: %v", err)
	}
	for _, bad := range []string{`{"X-Elitea-Key-Id":"intake-api-key-0001"}`, `{"X-Api-Key":"short"}`, `{"X-Api-Key":"bad\r\nvalue-0001"}`, `{}`} {
		err := parseSealedSecret(SecretStaticHeaders, []byte(bad))
		if err == nil {
			t.Errorf("static headers of %d bytes accepted", len(bad))
			continue
		}
		if strings.Contains(err.Error(), "intake-api-key") {
			t.Errorf("a refusal names the value: %v", err)
		}
	}
}

// No key held is no key in effect, never a panic, with or without a pin.
func TestASwitchToOCSFWithFormatAloneTakesItsDefaultFraming(t *testing.T) {
	before := sinkRow{Name: "a", Type: SinkTypeWebhook, Format: FormatElitea, Framing: FramingEnvelope, AuthMode: AuthModeHMAC}
	def, _, _, _ := applyPatch(before, SinkPatch{Format: ptr(FormatOCSF)})
	if def.Framing != FramingJSONArray {
		t.Fatalf("framing %q, want json_array", def.Framing)
	}
	def, _, _, _ = applyPatch(before, SinkPatch{Format: ptr(FormatOCSF), Framing: ptr(FramingEnvelope)})
	if def.Framing != FramingEnvelope {
		t.Fatalf("a stated framing was replaced: %q", def.Framing)
	}
	before.Framing = FramingNDJSON
	if def, _, _, _ = applyPatch(before, SinkPatch{Format: ptr(FormatOCSF)}); def.Framing != FramingNDJSON {
		t.Fatalf("a stored ndjson was replaced: %q", def.Framing)
	}
}

func TestKeyInEffectOfNoKeys(t *testing.T) {
	for _, pinned := range []string{"", "pk-1"} {
		if _, ok := keyInEffect(nil, pinned); ok {
			t.Fatalf("pin %q: a key is in effect of none", pinned)
		}
	}
}

// Step record retention waits for the administrator sinks while the
// export serves them: RunStepsSinks names them by the marker, which no
// sink name can equal.
func TestRunStepsSinksNameTheAdministratorSinks(t *testing.T) {
	cfg := Config{AuditEvents: true, RunSteps: true, AdministratorSinks: true, AllowedTargets: []AllowedTarget{{Host: "siem.acme.example"}}}
	if !slices.Contains(cfg.RunStepsSinks(), AdministratorSinksMarker) {
		t.Fatalf("RunStepsSinks %v does not name the administrator sinks", cfg.RunStepsSinks())
	}
	if sinkNameRe.MatchString(AdministratorSinksMarker) {
		t.Fatal("the marker is a valid sink name")
	}
	cfg.AdministratorSinks = false
	cfg.WebhookURL = "https://siem.acme.example/in"
	if slices.Contains(cfg.RunStepsSinks(), AdministratorSinksMarker) {
		t.Fatal("RunStepsSinks names the administrator sinks with the switch off")
	}
}
