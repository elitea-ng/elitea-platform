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
	if got := cfg.RunStepsSinks(); strings.Join(got, ",") != "siem_eu,otel" {
		t.Fatalf("run_steps sinks = %v; the operator sinks hold run retention too", got)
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
		{"unknown type", `{"name":"siem","type":"syslog","url":"tls://` + secretValue + `"}`, `entry 1 (sink "siem"): invalid sink definition: type must be one of otlp, webhook`},
		{"unknown format", `{"name":"siem","type":"webhook","format":"ocsf","url":"https://x.invalid","keysFile":"keys.json"}`, `format must be one of elitea`},
		{"unknown framing", `{"name":"siem","type":"webhook","framing":"ndjson","url":"https://x.invalid","keysFile":"keys.json"}`, `framing must be one of envelope`},
		{"byte limit not yet read", `{"name":"siem","type":"webhook","maxBatchBytes":65536,"url":"https://x.invalid","keysFile":"keys.json"}`, `maxBatchBytes is not supported`},
		{"credentials in the URL", `{"name":"siem","type":"webhook","url":"https://user:` + secretValue + `@x.invalid","keysFile":"keys.json"}`, `url must be an http(s) URL without credentials`},
		{"a token in the query", `{"name":"siem","type":"webhook","url":"https://x.invalid/in?token=` + secretValue + `","keysFile":"keys.json"}`, `url must not carry a query string or fragment`},
		{"a token in the OTLP endpoint", `{"name":"siem","type":"otlp","endpoint":"https://x.invalid/?key=` + secretValue + `"}`, `endpoint must not carry a query string or fragment`},
		{"plain http without an allowlist", `{"name":"siem","type":"webhook","url":"http://x.invalid/` + secretValue + `","keysFile":"keys.json"}`, `url must be https unless options.egressAllowlist`},
		{"no key file", `{"name":"siem","type":"webhook","url":"https://x.invalid"}`, `keysFile is required for type webhook`},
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
