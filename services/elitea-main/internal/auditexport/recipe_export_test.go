package auditexport

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// RecipeSink is the sink one SIEM recipe's settings build (ADR-0058 E4.10,
// E4.12), and the definition boot made of them.
type RecipeSink struct {
	Sink
	Type, Format, Framing, AuthMode string
	MaxBatchBytes                   int
	Options                         map[string]any
}

// RecipeSinkForTest builds the sink of one main.auditExport.sinks[] entry
// (as JSON) the way boot does: the sinks file check (parseSinksFile, with
// every definition rule and the secret files the auth mode needs), the
// secret file check of the start, and the factory's own builder. secrets
// are the files of the mounted Secret, by name. The built sink then sends to
// mockBase, keeping the path of the entry's target, over a client that
// admits the loopback mock: only the host changes, never the shape.
func RecipeSinkForTest(t *testing.T, entry []byte, secrets map[string]string, mockBase string) RecipeSink {
	t.Helper()
	dir := t.TempDir()
	for name, value := range secrets {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	doc, err := json.Marshal(map[string]any{"secretsDir": dir, "sinks": []json.RawMessage{entry}})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parseSinksFile(doc)
	if err != nil {
		t.Fatalf("the recipe entry is refused at start: %v", err)
	}
	if err := parsed.checkSecretFiles(); err != nil {
		t.Fatalf("the recipe's secret files are refused at start: %v", err)
	}
	def := parsed.Sinks[0]
	target, err := retarget(def.Target, mockBase)
	if err != nil {
		t.Fatal(err)
	}
	f := &SinkFactory{SecretsDir: dir}
	ctx := context.Background()
	record := StoredSink{
		ID: "recipe", Name: def.Name, Type: def.Type, Origin: SinkOriginOperator, Target: def.Target, Format: def.Format,
		Framing: def.Framing, MaxBatchBytes: def.MaxBatchBytes, AuthMode: def.AuthMode, Options: def.Options, Version: 1,
	}
	built, err := f.buildRaw(ctx, record)
	if err != nil {
		t.Fatalf("the recipe sink does not build: %v", err)
	}
	out := RecipeSink{Type: def.Type, Format: def.Format, Framing: def.Framing, AuthMode: def.AuthMode, Options: def.Options}
	if def.MaxBatchBytes != nil {
		out.MaxBatchBytes = *def.MaxBatchBytes
	}
	switch def.Type {
	case SinkTypeWebhook:
		hook, ok := built.sink.(*WebhookSink)
		if named, isNamed := built.sink.(recordNamedSink); isNamed {
			hook, ok = named.Sink.(*WebhookSink)
		}
		if !ok {
			t.Fatalf("the recipe built %T, not a webhook", built.sink)
		}
		hook.cfg.URL = target
		hook.cfg.Client = allowLoopback(t)
		if hook.ackURL != "" {
			if hook.ackURL, err = hecAckURL(target); err != nil {
				t.Fatal(err)
			}
		}
		out.Sink = built.sink
	case SinkTypeOTLP:
		// The exporter holds its endpoint: build it again on the mock with
		// the same definition and headers.
		if built.close != nil {
			_ = built.close(ctx)
		}
		headers, err := readHeadersFileAt(secretPath(dir, def, OptionHeadersFile), "headersFile")
		if err != nil {
			t.Fatal(err)
		}
		def.Target = target
		rebuilt, err := f.newOTLPSink(ctx, def, headers, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rebuilt.close(context.Background()) })
		out.Sink = rebuilt.sink
	default:
		t.Fatalf("no recipe builder for type %s", def.Type)
	}
	return out
}

// CheckRecipeEntryForTest runs the start's check of a sinks file holding
// the one entry (JSON), with a secrets directory, so a recipe that the code
// refuses is caught.
func CheckRecipeEntryForTest(entry []byte) error {
	doc, err := json.Marshal(map[string]any{"secretsDir": "/etc/elitea/audit-export", "sinks": []json.RawMessage{entry}})
	if err != nil {
		return err
	}
	_, err = parseSinksFile(doc)
	return err
}

// retarget keeps the path of target on the scheme and host of base.
func retarget(target, base string) (string, error) {
	t, err := url.Parse(target)
	if err != nil {
		return "", err
	}
	b, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	t.Scheme, t.Host = b.Scheme, b.Host
	return t.String(), nil
}

// RecipeOAuth points an oauth2_client_credentials recipe sink's token
// request at a mock token endpoint (ADR-0058 E4.11).
type RecipeOAuth struct {
	// TokenURL replaces options.tokenUrl (the mock's URL, so a client
	// assertion's aud is the mock's).
	TokenURL string
	// TokenClient dials the token endpoint (one that trusts the mock's
	// certificate).
	TokenClient *http.Client
	// Sleep, when set, replaces the webhook's wait (a Retry-After or the
	// back-off), so a test observes the wait without sleeping.
	Sleep func(ctx context.Context, d time.Duration) error
	// AssertionFile, when set, replaces options.clientAssertionFile of a
	// client_assertion_file recipe: the recipe names the pod's projected
	// token path, the test a file it wrote (#3623).
	AssertionFile string
}

// RecipeOAuthSinkForTest is RecipeSinkForTest for an OAuth2 recipe: the
// entry is checked and built the way boot does, then only the hosts
// change (the intake to mockBase, the token endpoint to o.TokenURL). What
// the definition made of the target, the api-version of a Logs Ingestion
// target included, is kept.
func RecipeOAuthSinkForTest(t *testing.T, entry []byte, secrets map[string]string, mockBase string, o RecipeOAuth) RecipeSink {
	t.Helper()
	out := RecipeSinkForTest(t, entry, secrets, mockBase)
	hook, ok := out.Sink.(*WebhookSink)
	if named, isNamed := out.Sink.(recordNamedSink); isNamed {
		hook, ok = named.Sink.(*WebhookSink)
	}
	if !ok || hook.oauth2() == nil {
		t.Fatalf("the recipe built %T without an OAuth2 authenticator", out.Sink)
	}
	auth := hook.oauth2()
	auth.cfg.Options.TokenURL = o.TokenURL
	client := *o.TokenClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	auth.cfg.Client = &client
	if o.Sleep != nil {
		hook.cfg.Sleep = o.Sleep
	}
	if o.AssertionFile != "" {
		if auth.cfg.Options.ClientAuth != OAuth2ClientAssertionFile {
			t.Fatalf("RecipeOAuth.AssertionFile on a %s recipe", auth.cfg.Options.ClientAuth)
		}
		auth.cfg.Options.AssertionFile = o.AssertionFile
	}
	return out
}

// RecipeSyslogNG is a recipe syslog sink sending to the syslog-ng
// container of the audit-export-syslog CI job (syslog_integration_test.go).
type RecipeSyslogNG struct {
	Sink    Sink
	Options SyslogOptions
	r       syslogNG
}

// RecipeSyslogSinkForTest checks the syslog entry the way boot does and
// builds its sink with the entry's format and options against the
// container: only the address, the CA and the name the certificate holds
// change. It skips (or, with ELITEA_REQUIRE_SYSLOG_TEST=1, fails) without
// the container.
func RecipeSyslogSinkForTest(t *testing.T, entry []byte) RecipeSyslogNG {
	t.Helper()
	r := requireSyslogNG(t)
	parsed, err := parseSinksFile(mustSinksDoc(t, entry))
	if err != nil {
		t.Fatalf("the recipe entry is refused at start: %v", err)
	}
	def := parsed.Sinks[0]
	if def.Type != SinkTypeSyslog {
		t.Fatalf("the recipe entry is type %s, not syslog", def.Type)
	}
	opts, err := syslogOptions(def.Options)
	if err != nil {
		t.Fatal(err)
	}
	opts.CAFile, opts.ServerName = "", "syslog-ng.test"
	dialer, err := guardedDialer([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSyslogSink(SyslogConfig{Target: "syslog+tls://" + r.addr, Format: def.Format, Options: opts, Dial: dialer.DialContext, RootCAs: r.roots})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return RecipeSyslogNG{Sink: s, Options: opts, r: r}
}

// WaitFor answers the parsed records of the events, by event id, once
// syslog-ng holds every one.
func (r RecipeSyslogNG) WaitFor(t *testing.T, ids []string) map[string][]map[string]string {
	t.Helper()
	return r.r.waitFor(t, ids, r.Options.StructuredDataID)
}

func mustSinksDoc(t *testing.T, entry []byte) []byte {
	t.Helper()
	doc, err := json.Marshal(map[string]any{"secretsDir": "/etc/elitea/audit-export", "sinks": []json.RawMessage{entry}})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}
