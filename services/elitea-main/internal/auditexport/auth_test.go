package auditexport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// headerSecret is a distinctive header value: it must never appear in a
// log, an error or a dead letter.
const headerSecret = "dd-api-key-9f8e7d6c5b4a3f2e1d0c-never-print"

func headers(pairs ...string) []StaticHeader {
	out := make([]StaticHeader, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, StaticHeader{Name: pairs[i], Value: NewSecretValue(pairs[i+1])})
	}
	return out
}

// Five headers, an invalid name and a value with a line break are refused
// at save, and no refusal quotes a value.
func TestCheckStaticHeadersRefusesAtSave(t *testing.T) {
	for _, tc := range []struct {
		name    string
		headers []StaticHeader
		want    string
	}{
		{"none", nil, "1 to 4 headers, not 0"},
		{"five headers", headers("A", headerSecret, "B", headerSecret, "C", headerSecret, "D", headerSecret, "E", headerSecret), "1 to 4 headers, not 5"},
		{"a name with a space", headers("DD API KEY", headerSecret), "header 1: the name is not an HTTP token"},
		{"a name with a colon", headers("X-Key:", headerSecret), "the name is not an HTTP token"},
		{"a name with a line break", headers("X-Key\r\nX-Injected", headerSecret), "the name is not an HTTP token"},
		{"an empty name", headers("", headerSecret), "the name is not an HTTP token"},
		{"Content-Type", headers("content-type", headerSecret), "header 1 (Content-Type): the name is reserved"},
		{"Content-Length", headers("Content-Length", headerSecret), "the name is reserved"},
		{"Host", headers("Host", headerSecret), "the name is reserved"},
		{"a signature header", headers("X-Elitea-Signature", headerSecret), "the name is reserved"},
		{"the batch id header", headers("x-elitea-batch-id", headerSecret), "the name is reserved"},
		{"a name twice", headers("DD-API-KEY", headerSecret, "dd-api-key", headerSecret), "header 2 (Dd-Api-Key): the name is given twice"},
		{"an empty value", headers("DD-API-KEY", ""), "the value is shorter than 8 bytes"},
		{"a value too short to be a credential", headers("DD-API-KEY", "7"), "the value is shorter than 8 bytes"},
		{"Content-Encoding", headers("Content-Encoding", headerSecret), "the name is reserved"},
		{"Expect", headers("expect", headerSecret), "the name is reserved"},
		{"Te", headers("TE", headerSecret), "the name is reserved"},
		{"Trailer", headers("Trailer", headerSecret), "the name is reserved"},
		{"Upgrade", headers("Upgrade", headerSecret), "the name is reserved"},
		{"a value with a line feed", headers("DD-API-KEY", headerSecret+"\nX-Injected: 1"), "the value holds a line break"},
		{"a value with a carriage return", headers("DD-API-KEY", headerSecret+"\r"), "the value holds a line break"},
		{"a value with a NUL", headers("DD-API-KEY", headerSecret+"\x00"), "the value holds a line break, NUL"},
		{"a value with trailing space", headers("DD-API-KEY", headerSecret+" "), "the value holds a line break"},
		{"a value too long", headers("DD-API-KEY", strings.Repeat("a", maxStaticHeaderValue+1)), "longer than"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckStaticHeaders(tc.headers)
			if !errors.Is(err, ErrInvalidStaticHeaders) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v; want ErrInvalidStaticHeaders saying %q", err, tc.want)
			}
			if strings.Contains(err.Error(), headerSecret) {
				t.Fatalf("the refusal quotes a value: %q", err)
			}
		})
	}
	// The Google SecOps webhook feed shape: an API key and a feed secret.
	if err := CheckStaticHeaders(headers("X-goog-api-key", "k-"+headerSecret, "X-Webhook-Access-Key", "s-"+headerSecret)); err != nil {
		t.Fatalf("two valid headers: %v", err)
	}
	if err := CheckStaticHeaders(headers("A", "value-one", "B", "value-two", "C", "value-three", "Authorization", "Bearer x\ty-token")); err != nil {
		t.Fatalf("four valid headers (a tab is a valid field character): %v", err)
	}
}

// A SecretValue prints "[redacted]" in every format, in JSON and in slog.
func TestSecretValueNeverPrints(t *testing.T) {
	v := NewSecretValue(headerSecret)
	h := StaticHeader{Name: "DD-API-KEY", Value: v}
	var logged bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logged, nil))
	logger.Info("headers", "value", v, "header", h, "list", []StaticHeader{h})
	logger.Info("text", "v", fmt.Sprint(v))
	encoded, err := json.Marshal(map[string]any{"h": h, "list": []StaticHeader{h}})
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{
		fmt.Sprint(v), fmt.Sprintf("%s %v %+v %#v %q %x %d", v, v, h, h, v, v, v), fmt.Sprintf("%v", []StaticHeader{h}),
		v.String(), v.GoString(), string(encoded), logged.String(),
		fmt.Errorf("wrapped: %v", h).Error(),
	} {
		if strings.Contains(out, headerSecret) {
			t.Fatalf("a credential printed: %s", out)
		}
		if !strings.Contains(out, "[redacted]") {
			t.Fatalf("no redaction marker in %q", out)
		}
	}
	if v.Reveal() != headerSecret {
		t.Fatal("Reveal lost the value")
	}
}

// The scrub replaces every value an authenticator set and keeps the chain.
func TestScrubHeaderValuesKeepsTheChain(t *testing.T) {
	inner := fmt.Errorf("dial with %s: %w", headerSecret, ErrCredentialRefused)
	err := scrubHeaderValues(inner, []string{headerSecret, ""})
	if strings.Contains(err.Error(), headerSecret) || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("not scrubbed: %q", err)
	}
	if !errors.Is(err, ErrCredentialRefused) {
		t.Fatal("the scrub lost the error chain")
	}
	plain := errors.New("no value here")
	if scrubHeaderValues(plain, []string{headerSecret}) != plain {
		t.Fatal("an error without a value was wrapped")
	}
	if scrubHeaderValues(nil, []string{headerSecret}) != nil {
		t.Fatal("nil became an error")
	}
}

// The modes build their authenticators in the fixed order: static headers,
// then the signature; a mode without its source is refused.
func TestWebhookAuthenticatorsOrderAndSources(t *testing.T) {
	keys := fixedKeys(newKey)
	hdrs := FixedStaticHeaders(headers("DD-API-KEY", headerSecret))
	for _, tc := range []struct {
		mode  string
		creds WebhookCredentials
		want  []string
	}{
		{AuthModeHMAC, WebhookCredentials{Keys: keys}, []string{"hmac"}},
		{AuthModeStaticHeader, WebhookCredentials{Headers: hdrs}, []string{"static"}},
		{AuthModeStaticHeaderHMAC, WebhookCredentials{Keys: keys, Headers: hdrs}, []string{"static", "hmac"}},
	} {
		got, err := WebhookAuthenticators(tc.mode, tc.creds)
		if err != nil {
			t.Fatalf("%s: %v", tc.mode, err)
		}
		kinds := make([]string, len(got))
		for i, a := range got {
			switch a.(type) {
			case HMACAuthenticator:
				kinds[i] = "hmac"
			case StaticHeaderAuthenticator:
				kinds[i] = "static"
			}
		}
		if strings.Join(kinds, ",") != strings.Join(tc.want, ",") {
			t.Fatalf("%s: authenticators %v, want %v", tc.mode, kinds, tc.want)
		}
	}
	for mode, creds := range map[string]WebhookCredentials{
		AuthModeHMAC:             {Headers: hdrs},
		AuthModeStaticHeader:     {Keys: keys},
		AuthModeStaticHeaderHMAC: {Headers: hdrs},
		"oauth2":                 {Keys: keys},
	} {
		if _, err := WebhookAuthenticators(mode, creds); err == nil {
			t.Fatalf("%s without its source was accepted", mode)
		}
	}
}

// A static header set that fails the check (a file edited after the start)
// is not sent, and the refusal holds no value.
func TestStaticHeaderAuthenticatorRefusesAnInvalidSet(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "https://x.invalid", nil)
	a := StaticHeaderAuthenticator{Headers: FixedStaticHeaders(headers("DD-API-KEY", headerSecret+"\n"))}
	err := a.Apply(context.Background(), req)
	if !errors.Is(err, ErrInvalidStaticHeaders) || strings.Contains(err.Error(), headerSecret) {
		t.Fatalf("err = %v", err)
	}
	if req.Header.Get("DD-API-KEY") != "" {
		t.Fatal("an invalid set was applied")
	}
}

// The headers file is checked when read, read again after the reload
// interval (a rotated Secret applies), and a broken rewrite keeps the last
// good set.
func TestFileStaticHeaderSourceReloadsAndChecks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "h.json")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"A":"value-one","B":"value-two","C":"value-three","D":"value-four","E":"` + headerSecret + `"}`)
	if _, err := FileStaticHeaderSource(path, "sink \"siem\" headersFile", nil); !errors.Is(err, ErrInvalidConfig) ||
		!strings.Contains(err.Error(), `sink "siem" headersFile`) || strings.Contains(err.Error(), headerSecret) {
		t.Fatalf("five headers: %v", err)
	}
	write(`{"DD-API-KEY":"` + headerSecret + `"}`)
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	src, err := FileStaticHeaderSource(path, "h", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	write(`{"DD-API-KEY":"rotated-` + headerSecret + `"}`)
	got, _ := src(context.Background())
	if got[0].Value.Reveal() != headerSecret {
		t.Fatal("re-read before the reload interval")
	}
	now = now.Add(staticHeadersReloadInterval)
	got, _ = src(context.Background())
	if got[0].Value.Reveal() != "rotated-"+headerSecret {
		t.Fatal("a rotated value did not apply")
	}
	write(`{"DD-API-KEY":"bad-` + headerSecret + `\nvalue"}`)
	now = now.Add(staticHeadersReloadInterval)
	var logs bytes.Buffer
	previous, previousOut, previousFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	got, _ = src(context.Background())
	// SetDefault also points the log package at the handler; putting the
	// logger back does not undo that, so every later default log line of
	// the process would land in logs.
	slog.SetDefault(previous)
	log.SetOutput(previousOut)
	log.SetFlags(previousFlags)
	if got[0].Value.Reveal() != "rotated-"+headerSecret {
		t.Fatal("a broken rewrite replaced the last good set")
	}
	// The rejected rewrite is logged, naming the file, never a value.
	if !strings.Contains(logs.String(), "the last valid headers stay in effect") || !strings.Contains(logs.String(), "file=h") ||
		strings.Contains(logs.String(), headerSecret) {
		t.Fatalf("the rejected rewrite was not logged safely: %s", logs.String())
	}
}
