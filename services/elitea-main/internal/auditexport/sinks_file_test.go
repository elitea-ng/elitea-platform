package auditexport

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// secretValue is a distinctive value the tests put in every secret field:
// it must never appear in an error.
const secretValue = "s3cr3t-value-that-must-never-leak-0123456789"

// writeSinksFile writes a sinks file and, in its secrets directory, a valid
// webhook key file keys.json and an OTLP headers file headers.json.
func writeSinksFile(t *testing.T, body string) (path, dir string) {
	t.Helper()
	dir = t.TempDir()
	secrets := filepath.Join(dir, "secrets")
	if err := os.MkdirAll(secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	keys := `{"keys":[{"id":"k1","secret":"` + secretValue + `","created":"2026-12-01T00:00:00Z"}]}`
	if err := os.WriteFile(filepath.Join(secrets, "keys.json"), []byte(keys), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secrets, "headers.json"), []byte(`{"Authorization":"`+secretValue+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	body = strings.ReplaceAll(body, "SECRETS", secrets)
	path = filepath.Join(dir, "sinks.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, secrets
}

func TestSinksFileIsReadIntoOperatorSinks(t *testing.T) {
	path, secrets := writeSinksFile(t, `{"secretsDir":"SECRETS","sinks":[
	  {"name":"siem_eu","type":"webhook","url":"https://siem.example.invalid/in","keysFile":"keys.json"},
	  {"name":"otel","type":"otlp","endpoint":"https://otel.example.invalid","headersFile":"headers.json","options":{"protocol":"http"},"identityMode":"pseudonymous"}
	]}`)
	cfg, err := ConfigFromEnv(env(map[string]string{EnvSinksFile: path}))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled() {
		t.Fatal("a sinks file alone does not enable the export")
	}
	if cfg.OperatorSinks.SecretsDir != secrets || len(cfg.OperatorSinks.Sinks) != 2 {
		t.Fatalf("operator sinks = %+v", cfg.OperatorSinks)
	}
	hook, otel := cfg.OperatorSinks.Sinks[0], cfg.OperatorSinks.Sinks[1]
	if hook.Format != FormatElitea || hook.Framing != FramingEnvelope || hook.AuthMode != AuthModeHMAC || hook.Options[OptionKeysFile] != "keys.json" {
		t.Fatalf("webhook defaults = %+v", hook)
	}
	if otel.AuthMode != AuthModeHeaders || otel.Target != "https://otel.example.invalid" || otel.IdentityMode != IdentityPseudonymous {
		t.Fatalf("otlp = %+v", otel)
	}
	// The administrator sinks switch is on by default, so its marker
	// follows the operator sinks (E4.3a).
	if got := cfg.RunStepsSinks(); strings.Join(got, ",") != "siem_eu,otel,"+AdministratorSinksMarker {
		t.Fatalf("run_steps sinks = %v; the operator and administrator sinks hold run retention too", got)
	}
	if err := cfg.OperatorSinks.checkSecretFiles(); err != nil {
		t.Fatal(err)
	}
}

// A sinks file with a name collision, an invalid name or an unknown type
// refuses the boot, with a message that names the entry and holds no secret
// value.
func TestSinksFileRefusesABadEntryNamingItAndNoSecret(t *testing.T) {
	webhook := func(name string) string {
		return `{"name":"` + name + `","type":"webhook","url":"https://siem.example.invalid/` + secretValue + `","keysFile":"keys.json"}`
	}
	for _, tc := range []struct {
		name, sinks, want string
	}{
		{"collision between entries", webhook("siem") + "," + webhook("siem"), `entry 2 (sink "siem"): the name is also used by entry 1`},
		{"collision with an environment sink", webhook("webhook"), `entry 1 (sink "webhook"): invalid sink definition: the name is reserved`},
		{"collision with the decode label", webhook("decode"), `entry 1 (sink "decode"): invalid sink definition: the name is reserved`},
		{"invalid name", webhook("Siem-EU"), `entry 1: invalid sink definition: name must match`},
		{"unknown type", `{"name":"siem","type":"kafka","url":"tls://` + secretValue + `"}`, `entry 1 (sink "siem"): invalid sink definition: type must be one of otlp, syslog, webhook`},
		{"unknown format", `{"name":"siem","type":"webhook","format":"cef","url":"https://x.invalid","keysFile":"keys.json"}`, `format must be one of elitea, ocsf, splunk_hec`},
		{"a key file on a splunk_hec sink", `{"name":"siem","type":"webhook","format":"splunk_hec","url":"https://x.invalid/services/collector/event","keysFile":"keys.json","options":{"ack":"off"}}`, `keysFile is not read by authMode hec_token`},
		{"ocsf in the envelope", `{"name":"siem","type":"webhook","format":"ocsf","framing":"envelope","url":"https://x.invalid","keysFile":"keys.json"}`, `format ocsf takes framing json_array`},
		{"ocsf on otlp", `{"name":"otel","type":"otlp","format":"ocsf","endpoint":"https://x.invalid"}`, `format must be one of elitea for type otlp`},
		{"unknown framing", `{"name":"siem","type":"webhook","framing":"xml","url":"https://x.invalid","keysFile":"keys.json"}`, `framing must be one of envelope, json_array, ndjson`},
		{"a framing OTLP does not take", `{"name":"siem","type":"otlp","framing":"ndjson","endpoint":"https://x.invalid"}`, `framing must be one of envelope for type otlp`},
		{"a byte limit under 16 KiB", `{"name":"siem","type":"webhook","maxBatchBytes":16383,"url":"https://x.invalid","keysFile":"keys.json"}`, `maxBatchBytes must be 16384 (16 KiB) to 4194304 (4 MiB)`},
		{"a byte limit over 4 MiB", `{"name":"siem","type":"webhook","maxBatchBytes":4194305,"url":"https://x.invalid","keysFile":"keys.json"}`, `maxBatchBytes must be`},
		{"a byte limit on OTLP", `{"name":"siem","type":"otlp","maxBatchBytes":65536,"endpoint":"https://x.invalid"}`, `maxBatchBytes is not supported for type otlp`},
		{"an unknown auth mode", `{"name":"siem","type":"webhook","authMode":"basic","url":"https://x.invalid","keysFile":"keys.json"}`, `authMode must be one of hmac, static_header, static_header_hmac`},
		{"static headers without a headers file", `{"name":"siem","type":"webhook","authMode":"static_header","url":"https://x.invalid"}`, `headersFile is required for type webhook with authMode static_header`},
		{"static headers and hmac without a key file", `{"name":"siem","type":"webhook","authMode":"static_header_hmac","url":"https://x.invalid","headersFile":"h.json"}`, `keysFile is required for type webhook with authMode static_header_hmac`},
		{"a headers file the hmac mode does not read", `{"name":"siem","type":"webhook","url":"https://x.invalid","keysFile":"keys.json","headersFile":"h.json"}`, `headersFile is not read by authMode hmac`},
		{"a key file the static_header mode does not read", `{"name":"siem","type":"webhook","authMode":"static_header","url":"https://x.invalid","keysFile":"keys.json","headersFile":"h.json"}`, `keysFile is not read by authMode static_header`},
		{"credentials in the URL", `{"name":"siem","type":"webhook","url":"https://user:` + secretValue + `@x.invalid","keysFile":"keys.json"}`, `url must be an http(s) URL without credentials`},
		{"a token in the query", `{"name":"siem","type":"webhook","url":"https://x.invalid/in?token=` + secretValue + `","keysFile":"keys.json"}`, `url must not carry a query string or fragment`},
		{"a token in the OTLP endpoint", `{"name":"siem","type":"otlp","endpoint":"https://x.invalid/?key=` + secretValue + `"}`, `endpoint must not carry a query string or fragment`},
		{"plain http without an allowlist", `{"name":"siem","type":"webhook","url":"http://x.invalid/` + secretValue + `","keysFile":"keys.json"}`, `url must be https unless options.egressAllowlist`},
		{"no key file", `{"name":"siem","type":"webhook","url":"https://x.invalid"}`, `keysFile is required for type webhook with authMode hmac`},
		{"a key file outside the Secret", `{"name":"siem","type":"webhook","url":"https://x.invalid","keysFile":"../` + secretValue + `"}`, `keysFile must be a file name in the mounted Secret`},
		{"an unknown option", `{"name":"siem","type":"webhook","url":"https://x.invalid","keysFile":"keys.json","options":{"token":"` + secretValue + `"}}`, `option "token" is not an option of type webhook`},
		{"an unknown key", `{"name":"siem","type":"webhook","url":"https://x.invalid","keysFile":"keys.json","secret":"` + secretValue + `"}`, `is not the expected JSON document`},
		{"the wrong target key", `{"name":"siem","type":"otlp","url":"https://x.invalid"}`, `type otlp takes endpoint`},
		{"a pseudonymous name its key file cannot carry", `{"name":"siem_eu","type":"webhook","identityMode":"pseudonymous","url":"https://x.invalid","keysFile":"keys.json"}`, `pseudonymous sink's name`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := writeSinksFile(t, `{"secretsDir":"SECRETS","sinks":[`+tc.sinks+`]}`)
			_, err := ConfigFromEnv(env(map[string]string{EnvSinksFile: path}))
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("err = %v; want ErrInvalidConfig", err)
			}
			if !strings.Contains(err.Error(), EnvSinksFile) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %q; want it to name %s and say %q", err, EnvSinksFile, tc.want)
			}
			if strings.Contains(err.Error(), secretValue) {
				t.Fatalf("the error holds a value from the file: %q", err)
			}
		})
	}
}

func TestSinksFileRefusesAMissingOrBrokenSecretFileAtBoot(t *testing.T) {
	path, secrets := writeSinksFile(t, `{"secretsDir":"SECRETS","sinks":[
	  {"name":"siem","type":"webhook","url":"https://x.invalid","keysFile":"keys.json"},
	  {"name":"otel","type":"otlp","endpoint":"https://otel.example.invalid","headersFile":"headers.json"}]}`)
	cfg, err := ConfigFromEnv(env(map[string]string{EnvSinksFile: path}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secrets, "keys.json"), []byte(`{"keys":[{"id":"k1","secret":"short-`+secretValue[:5]+`","created":"x"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err = cfg.OperatorSinks.checkSecretFiles()
	if !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), `sink "siem": keysFile`) || strings.Contains(err.Error(), secretValue[:5]) {
		t.Fatalf("broken key file: %v", err)
	}
	if err := os.Remove(filepath.Join(secrets, "keys.json")); err != nil {
		t.Fatal(err)
	}
	if err := cfg.OperatorSinks.checkSecretFiles(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("missing key file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(secrets, "keys.json"), []byte(`{"keys":[{"id":"k1","secret":"`+secretValue+`","created":"2026-12-01T00:00:00Z"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secrets, "headers.json"), []byte(`not json `+secretValue), 0o600); err != nil {
		t.Fatal(err)
	}
	err = cfg.OperatorSinks.checkSecretFiles()
	if !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), `sink "otel" headersFile`) || strings.Contains(err.Error(), secretValue) {
		t.Fatalf("broken headers file: %v", err)
	}
}

func TestSinksFileShapeErrors(t *testing.T) {
	if _, err := ConfigFromEnv(env(map[string]string{EnvSinksFile: "relative/sinks.json"})); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("relative path: %v", err)
	}
	if _, err := ConfigFromEnv(env(map[string]string{EnvSinksFile: filepath.Join(t.TempDir(), "absent.json")})); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("absent file: %v", err)
	}
	path, _ := writeSinksFile(t, `{"secretsDir":"","sinks":[{"name":"siem","type":"webhook","url":"https://x.invalid","keysFile":"keys.json"}]}`)
	if _, err := ConfigFromEnv(env(map[string]string{EnvSinksFile: path})); err == nil || !strings.Contains(err.Error(), "secretsDir") {
		t.Fatalf("a secret file without a secrets directory: %v", err)
	}
	empty, _ := writeSinksFile(t, `{"secretsDir":"","sinks":[]}`)
	cfg, err := ConfigFromEnv(env(map[string]string{EnvSinksFile: empty}))
	if err != nil || cfg.Enabled() {
		t.Fatalf("an empty list: enabled=%v err=%v; want export off", cfg.Enabled(), err)
	}
	many := make([]string, MaxOperatorSinks+1)
	for i := range many {
		many[i] = `{"name":"s` + strings.Repeat("x", i%3) + string(rune('a'+i%26)) + `","type":"otlp","endpoint":"https://x.invalid"}`
	}
	tooMany, _ := writeSinksFile(t, `{"secretsDir":"","sinks":[`+strings.Join(many, ",")+`]}`)
	if _, err := ConfigFromEnv(env(map[string]string{EnvSinksFile: tooMany})); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("too many sinks: %v", err)
	}
}

// fakeBuilt counts what the factory builds and closes.
type fakeBuilt struct {
	built  map[string]int
	closed map[string]int
	fail   map[string]error
}

func (f *fakeBuilt) build(_ context.Context, r StoredSink) (builtSink, error) {
	if err := f.fail[r.Name]; err != nil {
		return builtSink{}, err
	}
	f.built[r.Name]++
	name := r.Name
	return builtSink{sink: &flakySink{name: name}, close: func(context.Context) error { f.closed[name]++; return nil }}, nil
}

// The factory builds a record once per (id, version): an unchanged record
// keeps its instance, a new version builds a new one and closes the old one
// after the retirement delay, and a record no longer listed (removed or
// disabled) has its instance closed.
func TestSinkFactoryCachesByIDAndVersion(t *testing.T) {
	fake := &fakeBuilt{built: map[string]int{}, closed: map[string]int{}, fail: map[string]error{}}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	f := &SinkFactory{build: fake.build, Now: func() time.Time { return now }, Pipeline: PipelineConfig{Metrics: NewMetrics()}}
	ctx := context.Background()
	a := StoredSink{ID: "a", Name: "a", Type: SinkTypeWebhook, Version: 1}
	b := StoredSink{ID: "b", Name: "b", Type: SinkTypeWebhook, Version: 1}

	first := f.For(ctx, []StoredSink{a, b})
	again := f.For(ctx, []StoredSink{a, b})
	if len(first) != 2 || first[0] != again[0] || first[1] != again[1] || fake.built["a"] != 1 || fake.built["b"] != 1 {
		t.Fatalf("an unchanged record was rebuilt: built %v", fake.built)
	}
	a.Version = 2
	changed := f.For(ctx, []StoredSink{a, b})
	if changed[0] == first[0] || changed[1] != first[1] || fake.built["a"] != 2 {
		t.Fatalf("a new version did not build a new instance (built %v)", fake.built)
	}
	if fake.closed["a"] != 0 {
		t.Fatal("the replaced instance was closed before the retirement delay")
	}
	now = now.Add(retireDelay)
	f.For(ctx, []StoredSink{a}) // b removed or disabled
	if fake.closed["a"] != 1 {
		t.Fatalf("the replaced instance was not closed after the delay: %v", fake.closed)
	}
	now = now.Add(retireDelay)
	f.For(ctx, []StoredSink{a})
	if fake.closed["b"] != 1 {
		t.Fatalf("a record no longer listed was not closed: %v", fake.closed)
	}
	if err := f.Close(ctx); err != nil || fake.closed["a"] != 2 {
		t.Fatalf("Close: %v, closed %v", err, fake.closed)
	}
}

// A record that cannot be built is served by a sink whose every Send fails
// transiently: its events stay pending, it is never left out silently, and
// it is not dead-lettered.
func TestSinkFactoryServesAnUnbuildableRecordAsUnavailable(t *testing.T) {
	fake := &fakeBuilt{built: map[string]int{}, closed: map[string]int{}, fail: map[string]error{"bad": errors.New("key file gone")}}
	dead := &memoryDeadLetters{}
	f := &SinkFactory{build: fake.build, Pipeline: PipelineConfig{Metrics: NewMetrics(), DeadLetters: dead, MaxPermanentAttempts: 1}}
	sinks := f.For(context.Background(), []StoredSink{{ID: "x", Name: "bad", Type: SinkTypeWebhook, Version: 1}})
	if len(sinks) != 1 || sinks[0].Name() != "bad" {
		t.Fatalf("sinks = %v", sinkNames(sinks))
	}
	err := sinks[0].Send(context.Background(), testEvents(1, 1))
	var permanent *PermanentError
	if err == nil || errors.As(err, &permanent) || settledCount(err, 1) != 0 {
		t.Fatalf("Send = %v; want a transient failure that settles nothing", err)
	}
	if len(dead.records) != 0 {
		t.Fatal("an unavailable sink dead-lettered an event")
	}
}

// An environment record is served by the environment instance of this
// replica, and by nothing where the replica does not configure it.
func TestSinkFactoryServesTheEnvironmentSinks(t *testing.T) {
	otlp := &flakySink{name: "otlp"}
	f := &SinkFactory{Environment: map[string]Sink{"otlp": otlp}, Pipeline: PipelineConfig{Metrics: NewMetrics()}}
	sinks := f.For(context.Background(), []StoredSink{
		{ID: "1", Name: "otlp", Type: SinkTypeOTLP, Origin: SinkOriginOperator, Version: 1},
		{ID: "2", Name: "webhook", Type: SinkTypeWebhook, Origin: SinkOriginOperator, Version: 1},
	})
	if got := sinkNames(sinks); len(got) != 1 || got[0] != "otlp" {
		t.Fatalf("sinks = %v; want the configured environment sink only", got)
	}
	if err := sinks[0].Send(context.Background(), testEvents(1, 1)); err != nil || len(otlp.refs()) != 1 {
		t.Fatalf("the environment instance was not used: %v %v", err, otlp.refs())
	}
}

// A built operator sink carries its record's name, not its type's.
func TestSinkFactoryNamesASinkAfterItsRecord(t *testing.T) {
	_, secrets := writeSinksFile(t, `{}`)
	f := &SinkFactory{SecretsDir: secrets, Pipeline: PipelineConfig{Metrics: NewMetrics()}}
	sinks := f.For(context.Background(), []StoredSink{{
		ID: "1", Name: "siem_eu", Type: SinkTypeWebhook, Origin: SinkOriginOperator, Target: "https://siem.example.invalid/in",
		Format: FormatElitea, Framing: FramingEnvelope, AuthMode: AuthModeHMAC, Options: map[string]any{OptionKeysFile: "keys.json"}, Version: 1,
	}})
	if len(sinks) != 1 || sinks[0].Name() != "siem_eu" {
		t.Fatalf("sinks = %v", sinkNames(sinks))
	}
	if _, unavailable := sinks[0].(*pipeline).inner.(unavailableSink); unavailable {
		t.Fatal("a valid record was not built")
	}
}

func TestSinkTypeRegistryIsConsistent(t *testing.T) {
	for name, spec := range sinkTypes {
		if !sinkNameRe.MatchString(name) || len(spec.formats) == 0 || len(spec.framings) == 0 || len(spec.authModes) == 0 {
			t.Fatalf("type %s is incomplete", name)
		}
		for _, f := range spec.formats {
			if !strings.Contains(strings.Join(sinkFormats, ","), f) {
				t.Fatalf("type %s accepts format %s that sinkFormats does not list", name, f)
			}
		}
		if spec.checkTarget == nil || spec.checkOptions == nil || (spec.targetKey != "url" && spec.targetKey != "endpoint") {
			t.Fatalf("type %s has no target or option check", name)
		}
	}
}

// A record whose build failed is built again after rebuildFailedAfter with
// no change of its version: a secret file that comes back is picked up.
func TestSinkFactoryRetriesAFailedBuild(t *testing.T) {
	fake := &fakeBuilt{built: map[string]int{}, closed: map[string]int{}, fail: map[string]error{"flaky": errors.New("key file not mounted yet")}}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	f := &SinkFactory{build: fake.build, Now: func() time.Time { return now }, Pipeline: PipelineConfig{Metrics: NewMetrics()}}
	ctx := context.Background()
	record := StoredSink{ID: "f", Name: "flaky", Type: SinkTypeWebhook, Version: 1}
	if err := f.For(ctx, []StoredSink{record})[0].Send(ctx, testEvents(1, 1)); err == nil {
		t.Fatal("the unavailable sink accepted an event")
	}
	delete(fake.fail, "flaky")
	now = now.Add(rebuildFailedAfter / 2)
	if err := f.For(ctx, []StoredSink{record})[0].Send(ctx, testEvents(1, 1)); err == nil || fake.built["flaky"] != 0 {
		t.Fatalf("rebuilt before the retry delay (built %d, err %v)", fake.built["flaky"], err)
	}
	now = now.Add(rebuildFailedAfter)
	if err := f.For(ctx, []StoredSink{record})[0].Send(ctx, testEvents(1, 1)); err != nil || fake.built["flaky"] != 1 {
		t.Fatalf("a recovered record was not rebuilt (built %d, err %v)", fake.built["flaky"], err)
	}
	f.For(ctx, []StoredSink{record})
	if fake.built["flaky"] != 1 {
		t.Fatalf("a built record was rebuilt again: %d", fake.built["flaky"])
	}
}

// An operator webhook record in each auth mode builds through the real
// builder: static_header reads its headers file, puts the values in the
// built credentials (for the allowlist's fingerprints), and reaches an
// intake that requires them; framing and the byte limit come from the
// record.
func TestSinkFactoryBuildsAStaticHeaderWebhook(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "h.json"), []byte(`{"DD-API-KEY":"`+secretValue+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	limit := 64 << 10
	f := &SinkFactory{SecretsDir: dir}
	built, err := f.buildRaw(context.Background(), StoredSink{
		ID: "1", Name: "datadog", Type: SinkTypeWebhook, Origin: SinkOriginOperator, Target: "https://intake.invalid/v1",
		Framing: FramingJSONArray, MaxBatchBytes: &limit, AuthMode: AuthModeStaticHeader,
		Options: map[string]any{OptionHeadersFile: "h.json"}, Version: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(built.credentials) != 1 || string(built.credentials[0]) != secretValue {
		t.Fatal("the static header values are not the built credentials")
	}
	hook := built.sink.(recordNamedSink).Sink.(*WebhookSink)
	if hook.cfg.Framing != FramingJSONArray || hook.cfg.MaxBatchBytes != limit || len(hook.cfg.Authenticators) != 1 {
		t.Fatalf("built %+v", hook.cfg)
	}
	// A broken headers file refuses the build, naming the sink, not a value.
	if err := os.WriteFile(filepath.Join(dir, "h.json"), []byte(`{"DD-API-KEY":"`+secretValue+`\n"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = f.buildRaw(context.Background(), StoredSink{
		ID: "1", Name: "datadog", Type: SinkTypeWebhook, Origin: SinkOriginOperator, Target: "https://intake.invalid/v1",
		AuthMode: AuthModeStaticHeader, Options: map[string]any{OptionHeadersFile: "h.json"}, Version: 2,
	})
	if err == nil || !strings.Contains(err.Error(), `sink "datadog" headersFile`) || strings.Contains(err.Error(), secretValue) {
		t.Fatalf("a broken headers file: %v", err)
	}
}

// The sinks file accepts the new framings, the byte limit and the
// static_header modes, and the boot check reads a webhook headers file
// with the static header rules.
func TestSinksFileAcceptsFramingsLimitAndStaticHeaders(t *testing.T) {
	path, secrets := writeSinksFile(t, `{"secretsDir":"SECRETS","sinks":[
	  {"name":"secops","type":"webhook","url":"https://x.invalid","framing":"ndjson","maxBatchBytes":4194304,"authMode":"static_header","headersFile":"headers.json"},
	  {"name":"both","type":"webhook","url":"https://y.invalid","framing":"json_array","authMode":"static_header_hmac","headersFile":"headers.json","keysFile":"keys.json"}]}`)
	cfg, err := ConfigFromEnv(env(map[string]string{EnvSinksFile: path}))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.OperatorSinks.checkSecretFiles(); err != nil {
		t.Fatalf("valid headers file: %v", err)
	}
	if s := cfg.OperatorSinks.Sinks[0]; s.Framing != FramingNDJSON || *s.MaxBatchBytes != MaxMaxBatchBytes || s.AuthMode != AuthModeStaticHeader {
		t.Fatalf("entry = %+v", s)
	}
	if err := os.WriteFile(filepath.Join(secrets, "headers.json"), []byte(`{"Content-Type":"`+secretValue+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err = cfg.OperatorSinks.checkSecretFiles()
	if !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), "the name is reserved") || strings.Contains(err.Error(), secretValue) {
		t.Fatalf("a reserved header name: %v", err)
	}
}
