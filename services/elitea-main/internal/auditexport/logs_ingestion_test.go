package auditexport

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

const (
	testDCE      = "acme-dce-1a2b.westeurope-1.ingest.monitor.azure.com"
	testDCR      = "dcr-0123456789abcdef0123456789abcdef"
	testTenant   = "00000000-0000-0000-0000-00000000000a"
	testDCRURL   = "https://" + testDCE + "/dataCollectionRules/" + testDCR + "/streams/Custom-EliteaAudit_CL"
	testTokenURL = "https://login.microsoftonline.com/" + testTenant + "/oauth2/v2.0/token"
)

// logsIngestionDef is a valid Logs Ingestion webhook definition; tweak
// changes it.
func logsIngestionDef(tweak func(*SinkDefinition)) SinkDefinition {
	def := SinkDefinition{
		Name: "sentinel", Type: SinkTypeWebhook, Target: testDCRURL, Format: FormatElitea, Framing: FramingJSONArray,
		AuthMode: AuthModeOAuth2,
		Options: map[string]any{
			OptionDataCollectionRuleID: testDCR, OptionEntraTenantID: testTenant,
			OptionOAuth2TokenURL: testTokenURL, OptionOAuth2ClientID: "11111111-2222-3333-4444-555555555555",
			OptionOAuth2Scope: "https://monitor.azure.com//.default", OptionOAuth2ClientAuth: OAuth2ClientSecret,
			OptionOAuth2SecretFile: "sentinel-client-secret",
		},
	}
	if tweak != nil {
		tweak(&def)
	}
	return def
}

func TestLogsIngestionTargetIsOneHelper(t *testing.T) {
	for target, want := range map[string]bool{
		testDCRURL: true,
		"https://ingest.monitor.azure.com/dataCollectionRules/x/streams/y":             true,
		"https://" + strings.ToUpper(testDCE) + "/dataCollectionRules/x/streams/y":     true,
		"https://ingest.monitor.azure.com.example.com/dataCollectionRules/x/streams/y": false,
		"https://notingest.monitor.azure.com/x":                                        false,
		"https://siem.example.com/in":                                                  false,
	} {
		if got := logsIngestionTarget(SinkTypeWebhook, target); got != want {
			t.Errorf("%s: %v, want %v", target, got, want)
		}
	}
	if logsIngestionTarget(SinkTypeOTLP, testDCRURL) {
		t.Error("an OTLP sink is not a Logs Ingestion target")
	}
}

func TestLogsIngestionDefinitionPinsTheURLAndTheTenant(t *testing.T) {
	ok := logsIngestionDef(nil)
	if err := checkDefinition(&ok); err != nil {
		t.Fatalf("the valid definition was refused: %v", err)
	}
	for name, c := range map[string]struct {
		tweak func(*SinkDefinition)
		want  string
	}{
		"no rule id":      {func(d *SinkDefinition) { delete(d.Options, OptionDataCollectionRuleID) }, "options.dataCollectionRuleId is required"},
		"no tenant id":    {func(d *SinkDefinition) { delete(d.Options, OptionEntraTenantID) }, "options.entraTenantId is required"},
		"rule id not url": {func(d *SinkDefinition) { d.Options[OptionDataCollectionRuleID] = "dcr-9999" }, "not the data collection rule id of the url"},
		"tenant not token url": {func(d *SinkDefinition) { d.Options[OptionEntraTenantID] = "00000000-0000-0000-0000-00000000000b" },
			"not the tenant of options.tokenUrl"},
		"a path without the rule": {func(d *SinkDefinition) { d.Target = "https://" + testDCE + "/streams/Custom-EliteaAudit_CL" },
			"https://<endpoint>/dataCollectionRules/<rule id>/streams/<stream>"},
		"api-version in the url": {func(d *SinkDefinition) { d.Target = testDCRURL + "?api-version=2023-01-01" }, "query string"},
		"an id with a slash": {func(d *SinkDefinition) { d.Options[OptionDataCollectionRuleID] = "dcr/x" },
			"options.dataCollectionRuleId is required"},
	} {
		def := logsIngestionDef(c.tweak)
		err := checkDefinition(&def)
		if !errors.Is(err, errDefinition) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), testDCR) {
			t.Errorf("%s: the refusal names a value: %v", name, err)
		}
	}
	// Azure Monitor accepts only Entra ID tokens: another token endpoint,
	// whose tenant cannot be compared, and another auth mode are refused,
	// so the tenant pin always binds the token request.
	proxy := logsIngestionDef(func(d *SinkDefinition) { d.Options[OptionOAuth2TokenURL] = "https://idp.example.com/token" })
	if err := checkDefinition(&proxy); err == nil || !strings.Contains(err.Error(), "must be an Entra ID token endpoint") {
		t.Fatalf("a non-Entra token endpoint: %v", err)
	}
	headers := logsIngestionDef(func(d *SinkDefinition) {
		d.AuthMode = AuthModeStaticHeader
		for _, k := range []string{OptionOAuth2TokenURL, OptionOAuth2ClientID, OptionOAuth2Scope, OptionOAuth2ClientAuth, OptionOAuth2SecretFile} {
			delete(d.Options, k)
		}
		d.Options[OptionHeadersFile] = "headers.json"
	})
	if err := checkDefinition(&headers); err == nil || !strings.Contains(err.Error(), "takes authMode oauth2_client_credentials") {
		t.Fatalf("a static_header Logs Ingestion sink: %v", err)
	}
	// The tenant compares case-insensitively (an Entra tenant id is a GUID).
	upper := logsIngestionDef(func(d *SinkDefinition) { d.Options[OptionEntraTenantID] = strings.ToUpper(testTenant) })
	if err := checkDefinition(&upper); err != nil {
		t.Fatalf("an upper-case tenant: %v", err)
	}
}

// The two ids on a target that is not the Logs Ingestion API are refused:
// an option is never silently ignored.
func TestLogsIngestionOptionsAreRefusedElsewhere(t *testing.T) {
	for _, key := range []string{OptionDataCollectionRuleID, OptionEntraTenantID} {
		def := SinkDefinition{Name: "siem", Type: SinkTypeWebhook, Target: "https://siem.example.com/in",
			Options: map[string]any{key: "x", OptionKeysFile: "keys.json"}}
		err := checkDefinition(&def)
		if err == nil || !strings.Contains(err.Error(), "options of a Logs Ingestion API target") {
			t.Errorf("%s on another target: %v", key, err)
		}
	}
	otlp := SinkDefinition{Name: "otlp", Type: SinkTypeOTLP, Target: "https://otlp.example.com", Options: map[string]any{OptionDataCollectionRuleID: "x"}}
	if err := checkDefinition(&otlp); err == nil {
		t.Error("an OTLP sink took dataCollectionRuleId")
	}
}

// captureTransport answers 204 and records the request URLs.
type captureTransport struct {
	mu   sync.Mutex
	urls []string
}

func (c *captureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.urls = append(c.urls, r.URL.String())
	c.mu.Unlock()
	return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}, Request: r}, nil
}

// The sink adds api-version itself, exactly once, only to a Logs Ingestion
// target.
func TestLogsIngestionRequestCarriesOneAPIVersion(t *testing.T) {
	for target, want := range map[string]string{
		testDCRURL:                    testDCRURL + "?api-version=" + LogsIngestionAPIVersion,
		"https://siem.example.com/in": "https://siem.example.com/in",
	} {
		capture := &captureTransport{}
		sink := newTestWebhook(t, target, fixedKeys(SigningKey{ID: "k1", Secret: []byte("0123456789abcdef0123456789abcdef")}), func(c *WebhookConfig) {
			c.Client = &http.Client{Transport: capture}
			c.Framing = FramingJSONArray
		})
		if err := sink.Send(context.Background(), testEvents(3, 1)); err != nil {
			t.Fatal(err)
		}
		if len(capture.urls) != 1 || capture.urls[0] != want {
			t.Fatalf("%s posted to %v, want %s", target, capture.urls, want)
		}
		if n := strings.Count(capture.urls[0], "api-version="); target == testDCRURL && n != 1 {
			t.Fatalf("api-version appears %d times", n)
		}
	}
	// A URL that somehow holds a query is sent as it is: never a second
	// api-version.
	if got := withQuery(testDCRURL+"?api-version=2021-11-01-preview", logsIngestionQuery(testDCRURL)); strings.Count(got, "api-version=") != 1 {
		t.Fatalf("a second api-version: %s", got)
	}
}
