package auditexport_test

// The Elastic, Datadog and Google SecOps recipes (ADR-0058 E4.12, issue
// 2399). Each `recipe-config` block of the three pages is loaded as the sink
// entry it tells a reader to write, checked and built the way boot does
// (RecipeSinkForTest), with the headers file the page shows, and sends test
// events to a mock intake that insists on its vendor's shape:
//
//   - Elastic webhook: the WebhookReceiver, requiring the page's header;
//     Elastic OTLP: the OTLPReceiver;
//   - Datadog webhook: the DatadogReceiver, a bare array with DD-API-KEY;
//     Datadog OTLP: the OTLPReceiver;
//   - Google SecOps, both formats: the SecOpsReceiver, newline-separated
//     objects with the two headers; it refuses json_array and envelope, and
//     the ocsf body's classes validate against the vendored OCSF 1.1.0
//     schema.

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf/ocsftest"
)

// withValues replaces the placeholder values of a page's headers block by
// test credentials of the length a real one has, keeping the names.
func withValues(t *testing.T, headers map[string]string) (map[string]string, string) {
	t.Helper()
	if len(headers) == 0 {
		t.Fatal("the page shows no headers file before the recipe block")
	}
	out := map[string]string{}
	for name := range headers {
		out[name] = "test-credential-of-" + strings.ToLower(name)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return out, string(raw)
}

func sendAll(t *testing.T, sink auditexport.Sink, events []auditexport.Event) {
	t.Helper()
	if err := sink.Send(context.Background(), events); err != nil {
		t.Fatalf("Send: %v", err)
	}
}

func TestRecipeElasticWebhookSendsTheEnvelopeWithItsHeader(t *testing.T) {
	b := block(t, "elastic.mdx", "values.yaml (Elastic, webhook)")
	values, file := withValues(t, b.Headers)
	recv := exporttest.NewWebhookReceiver(t)
	recv.AcceptUnsigned()
	for name, value := range values {
		recv.RequireHeader(name, value)
	}
	sink := auditexport.RecipeSinkForTest(t, b.entryJSON(t), map[string]string{b.secretFile(t, "headersFile"): file}, recv.URL())
	if sink.AuthMode != auditexport.AuthModeStaticHeader || sink.Framing != auditexport.FramingEnvelope {
		t.Fatalf("the Elastic webhook recipe is %s/%s, want static_header with the envelope", sink.AuthMode, sink.Framing)
	}
	events := recipeEvents(t, 4)
	sendAll(t, sink, events)
	for _, e := range events {
		if recv.Delivered(e.EventID) != 1 {
			t.Errorf("event %s delivered %d times", e.EventID, recv.Delivered(e.EventID))
		}
	}
	for _, batch := range recv.Batches() {
		if batch.Framing != exporttest.FramingEnvelope || batch.Headers.Get(exporttest.HeaderSignature) != "" {
			t.Errorf("batch framing %s, signature %q: want the envelope and the header only", batch.Framing, batch.Headers.Get(exporttest.HeaderSignature))
		}
	}
	// Without the header the intake refuses it: the mock checks it.
	wrong := exporttest.NewWebhookReceiver(t)
	wrong.AcceptUnsigned()
	for name := range values {
		wrong.RequireHeader(name, "another-value-entirely")
	}
	other := auditexport.RecipeSinkForTest(t, b.entryJSON(t), map[string]string{b.secretFile(t, "headersFile"): file}, wrong.URL())
	if err := other.Send(context.Background(), events[:1]); err == nil {
		t.Fatal("an intake requiring another header value accepted the batch")
	}
}

func TestRecipeOTLPPathsReachTheOTLPReceiver(t *testing.T) {
	for _, tc := range []struct{ page, title string }{
		{"elastic.mdx", "values.yaml (Elastic, OTLP)"},
		{"datadog.mdx", "values.yaml (Datadog, OTLP)"},
	} {
		t.Run(tc.page, func(t *testing.T) {
			b := block(t, tc.page, tc.title)
			secrets := map[string]string{}
			if _, ok := b.Entry["headersFile"]; ok {
				_, file := withValues(t, b.Headers)
				secrets[b.secretFile(t, "headersFile")] = file
			}
			recv := exporttest.NewOTLPReceiver(t)
			sink := auditexport.RecipeSinkForTest(t, b.entryJSON(t), secrets, recv.URL())
			if sink.Type != auditexport.SinkTypeOTLP {
				t.Fatalf("type %s", sink.Type)
			}
			events := recipeEvents(t, 3)
			sendAll(t, sink, events)
			for _, e := range events {
				if recv.Delivered(e.EventID) != 1 {
					t.Errorf("event %s delivered %d times", e.EventID, recv.Delivered(e.EventID))
				}
			}
			for _, got := range recv.AllEvents(t) {
				if got.Attributes["elitea.signal.type"] == "" {
					t.Errorf("record %s has no elitea.signal.type attribute, which the page's monitors read", got.EventID)
				}
			}
		})
	}
}

func TestRecipeDatadogPostsABareArrayWithTheAPIKey(t *testing.T) {
	b := block(t, "datadog.mdx", "values.yaml (Datadog, webhook)")
	values, file := withValues(t, b.Headers)
	key, ok := values[exporttest.HeaderDatadogAPIKey]
	if !ok || len(values) != 1 {
		t.Fatalf("the Datadog headers file holds %v, want only %s", sortedKeys(values), exporttest.HeaderDatadogAPIKey)
	}
	recv := exporttest.NewDatadogReceiver(t, key)
	sink := auditexport.RecipeSinkForTest(t, b.entryJSON(t), map[string]string{b.secretFile(t, "headersFile"): file}, recv.URL())
	if sink.Framing != auditexport.FramingJSONArray || sink.MaxBatchBytes == 0 || sink.MaxBatchBytes > 1<<20 {
		t.Fatalf("framing %s, maxBatchBytes %d: want json_array at most 1 MiB", sink.Framing, sink.MaxBatchBytes)
	}
	events := recipeEvents(t, 6)
	sendAll(t, sink, events)
	got := recv.Events()
	if len(got) != len(events) || recv.Refused() != 0 {
		t.Fatalf("%d events accepted, %d requests refused", len(got), recv.Refused())
	}
	for i, raw := range got {
		var e struct {
			EventID string `json:"event_id"`
			Signal  struct {
				Type string `json:"type"`
			} `json:"signal"`
		}
		if err := json.Unmarshal(raw, &e); err != nil || e.EventID != events[i].EventID || e.Signal.Type == "" {
			t.Errorf("log %d: %s", i, raw)
		}
	}
}

// The mock refuses what the Datadog intake does not take: an envelope
// object and a request without the key.
func TestRecipeDatadogMockRefusesAnEnvelopeAndAMissingKey(t *testing.T) {
	recv := exporttest.NewDatadogReceiver(t, "test-credential-of-dd-api-key")
	post := func(body, key string) int {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, recv.URL()+"/api/v2/logs", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set(exporttest.HeaderDatadogAPIKey, key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := post(`{"schema":"elitea.audit.v1","batch_id":"b","events":[{"event_id":"x"}]}`, "test-credential-of-dd-api-key"); code != http.StatusBadRequest {
		t.Errorf("an envelope answered %d", code)
	}
	if code := post(`[{"event_id":"x"}]`, ""); code != http.StatusForbidden {
		t.Errorf("no key answered %d", code)
	}
}

// secopsSink builds a SecOps recipe block against recv.
func secopsSink(t *testing.T, title string) (auditexport.RecipeSink, *exporttest.SecOpsReceiver, recipeBlock, string) {
	t.Helper()
	b := block(t, "google-secops.mdx", title)
	values, file := withValues(t, b.Headers)
	apiKey, okKey := values[exporttest.HeaderSecOpsAPIKey]
	feed, okFeed := values[exporttest.HeaderSecOpsFeedToken]
	if !okKey || !okFeed || len(values) != 2 {
		t.Fatalf("the SecOps headers file holds %v, want %s and %s", sortedKeys(values), exporttest.HeaderSecOpsAPIKey, exporttest.HeaderSecOpsFeedToken)
	}
	recv := exporttest.NewSecOpsReceiver(t, apiKey, feed)
	sink := auditexport.RecipeSinkForTest(t, b.entryJSON(t), map[string]string{b.secretFile(t, "headersFile"): file}, recv.URL())
	if sink.Framing != auditexport.FramingNDJSON || sink.AuthMode != auditexport.AuthModeStaticHeader {
		t.Fatalf("framing %s, auth %s: want ndjson with static_header", sink.Framing, sink.AuthMode)
	}
	if sink.MaxBatchBytes == 0 || sink.MaxBatchBytes >= exporttest.SecOpsMaxBody {
		t.Fatalf("maxBatchBytes %d: want a stated limit below 4 MB", sink.MaxBatchBytes)
	}
	return sink, recv, b, file
}

func TestRecipeSecOpsEliteaPostsNewlineSeparatedObjects(t *testing.T) {
	sink, recv, _, _ := secopsSink(t, "values.yaml (Google SecOps, elitea)")
	if sink.Format != auditexport.FormatElitea {
		t.Fatalf("format %s", sink.Format)
	}
	events := recipeEvents(t, 5)
	sendAll(t, sink, events)
	got := recv.Events()
	if len(got) != len(events) || recv.Refused() != 0 {
		t.Fatalf("%d events accepted, %d refused", len(got), recv.Refused())
	}
	for i, raw := range got {
		var e auditexport.Event
		if err := json.Unmarshal(raw, &e); err != nil || e.EventID != events[i].EventID || e.Schema != auditexport.SchemaVersion {
			t.Errorf("line %d: %s", i, raw)
		}
	}
}

// The SecOps feed takes only newline-separated objects: the same recipe in
// json_array or envelope framing is refused by the mock.
func TestRecipeSecOpsMockRefusesOtherFramings(t *testing.T) {
	for _, framing := range []string{auditexport.FramingJSONArray, auditexport.FramingEnvelope} {
		t.Run(framing, func(t *testing.T) {
			_, recv, b, file := secopsSink(t, "values.yaml (Google SecOps, elitea)")
			entry := maps.Clone(b.Entry)
			entry["framing"] = framing
			raw, err := json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			sink := auditexport.RecipeSinkForTest(t, raw, map[string]string{b.secretFile(t, "headersFile"): file}, recv.URL())
			err = sink.Send(context.Background(), recipeEvents(t, 2))
			if err == nil || len(recv.Events()) != 0 || recv.Refused() == 0 {
				t.Fatalf("framing %s: err %v, %d events accepted, %d refused", framing, err, len(recv.Events()), recv.Refused())
			}
		})
	}
}

func TestRecipeSecOpsOCSFBodyValidatesItsClasses(t *testing.T) {
	sink, recv, _, _ := secopsSink(t, "values.yaml (Google SecOps, ocsf)")
	if sink.Format != auditexport.FormatOCSF {
		t.Fatalf("format %s", sink.Format)
	}
	// One signal of each class the SecOps OCSF parser reads: Detection
	// Finding, Authentication, Network Activity and API Activity.
	finding := signalOf(t, "platform.sink_changed", 950)
	authn := signalOf(t, "access.admin_local_signin", 951)
	network := signalOf(t, "egress.host_refused", 952)
	network.Signal.Provenance = &auditexport.SignalProvenance{Kind: securitysignal.ProvenanceKindEgress, URLHost: "hooks.example.com:443"}
	network.Signal.SrcEndpoint = &auditexport.SignalEndpoint{SvcName: securitysignal.MainSourceService}
	api := olderSources(t)["security_audit"]
	events := []auditexport.Event{finding, authn, network, api}
	sendAll(t, sink, events)

	schema := ocsftest.Load(t)
	got := recv.Events()
	if len(got) != len(events) {
		t.Fatalf("%d events accepted, want %d", len(got), len(events))
	}
	want := []int{ocsf.ClassDetectionFinding, ocsf.ClassAuthentication, ocsf.ClassNetworkActivity, ocsf.ClassAPIActivity}
	for i, raw := range got {
		doc, err := ocsftest.Decode(raw)
		if err != nil {
			t.Fatalf("line %d: %v", i, err)
		}
		if classOf(doc) != want[i] {
			t.Errorf("line %d is class %d, want %d", i, classOf(doc), want[i])
		}
		if problems := schema.Validate(doc); len(problems) > 0 {
			t.Errorf("line %d (class %d) does not validate: %v", i, classOf(doc), problems)
		}
	}
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
