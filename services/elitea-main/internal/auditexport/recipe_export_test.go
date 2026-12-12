package auditexport

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"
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
