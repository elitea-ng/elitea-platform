package auditexport_test

// The Microsoft Sentinel recipe, the Logs Ingestion API path (ADR-0058
// E4.11, issue 2398). The `recipe-config` block of
// apps/elitea-docs/src/content/docs/integrations/siem/microsoft-sentinel.mdx
// is loaded as the sink entry it tells a reader to write, checked and built
// the way boot does, and sends test events: it gets a token from the mock
// Entra token endpoint (a signed client assertion, the block's clientAuth)
// and posts to the mock data collection endpoint (exporttest
// LogsIngestionReceiver), which takes only the rule's path with one
// api-version, a token its endpoint issued, at most 1 MB, and a bare array
// whose items hold only the columns of the page's stream declaration.

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf/ocsftest"
	"gopkg.in/yaml.v3"
)

const sentinelPage = "microsoft-sentinel.mdx"

// sentinelColumns are the columns of the page's stream declaration (the
// "streamDeclarations" JSON block).
func sentinelColumns(t *testing.T) []string {
	t.Helper()
	text := pageText(t, sentinelPage)
	start := strings.Index(text, "```json\n{\n  \"properties\"")
	if start < 0 {
		t.Fatal("the page has no data collection rule JSON block")
	}
	body := text[start+len("```json\n"):]
	body = body[:strings.Index(body, "\n```")]
	var rule struct {
		Properties struct {
			StreamDeclarations map[string]struct {
				Columns []struct{ Name, Type string } `json:"columns"`
			} `json:"streamDeclarations"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(body), &rule); err != nil {
		t.Fatalf("the data collection rule block: %v", err)
	}
	decl, ok := rule.Properties.StreamDeclarations["Custom-EliteaAudit"]
	if !ok || len(decl.Columns) == 0 {
		t.Fatal("the rule declares no Custom-EliteaAudit stream")
	}
	out := make([]string, 0, len(decl.Columns))
	for _, c := range decl.Columns {
		out = append(out, c.Name)
	}
	return out
}

// sentinelRig is the token endpoint, the data collection endpoint and the
// recipe's sink against them.
type sentinelRig struct {
	endpoint *exporttest.TokenEndpoint
	dce      *exporttest.LogsIngestionReceiver
	sink     auditexport.RecipeSink
	block    recipeBlock
	waits    *waitLog
}

// waitLog records the webhook's waits instead of sleeping them.
type waitLog struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (w *waitLog) sleep(ctx context.Context, d time.Duration) error {
	w.mu.Lock()
	w.waits = append(w.waits, d)
	w.mu.Unlock()
	return ctx.Err()
}

func (w *waitLog) all() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.waits)
}

var dcrPathRe = regexp.MustCompile(`/dataCollectionRules/([^/]+)/streams/([^/?]+)$`)

func newSentinelRig(t *testing.T) *sentinelRig {
	t.Helper()
	b := block(t, sentinelPage, "values.yaml (Microsoft Sentinel, Logs Ingestion API)")
	opts, _ := b.Entry["options"].(map[string]any)
	clientID, _ := opts["clientId"].(string)
	if opts["clientAuth"] != auditexport.OAuth2ClientAssertionCert {
		t.Fatalf("the recipe's clientAuth is %v, want %s (the test signs with a certificate)", opts["clientAuth"], auditexport.OAuth2ClientAssertionCert)
	}
	url, _ := b.Entry["url"].(string)
	m := dcrPathRe.FindStringSubmatch(url)
	if m == nil {
		t.Fatalf("the recipe url %s is not a data collection rule stream", url)
	}
	endpoint := exporttest.NewTokenEndpoint(t, clientID)
	keyPEM, cert := exporttest.ClientCertificate(t)
	endpoint.RequireAssertion(cert)
	dce := exporttest.NewLogsIngestionReceiver(t, endpoint, m[1], m[2], auditexport.LogsIngestionAPIVersion, sentinelColumns(t))
	waits := &waitLog{}
	sink := auditexport.RecipeOAuthSinkForTest(t, b.entryJSON(t), map[string]string{b.secretFile(t, "clientKeyFile"): keyPEM}, dce.URL(),
		auditexport.RecipeOAuth{TokenURL: endpoint.URL(), TokenClient: endpoint.Client(), Sleep: waits.sleep})
	return &sentinelRig{endpoint: endpoint, dce: dce, sink: sink, block: b, waits: waits}
}

func TestRecipeSentinelPostsABareArrayOfTheDocumentedColumns(t *testing.T) {
	r := newSentinelRig(t)
	if r.sink.Format != auditexport.FormatElitea || r.sink.Framing != auditexport.FramingJSONArray || r.sink.AuthMode != auditexport.AuthModeOAuth2 {
		t.Fatalf("the recipe is %s/%s/%s, want elitea, json_array, oauth2_client_credentials", r.sink.Format, r.sink.Framing, r.sink.AuthMode)
	}
	if r.sink.MaxBatchBytes == 0 || r.sink.MaxBatchBytes >= exporttest.LogsIngestionMaxBody {
		t.Fatalf("maxBatchBytes %d: want a stated limit below 1 MB", r.sink.MaxBatchBytes)
	}
	events := recipeEvents(t, 6)
	// Every optional object the stream declares, so a column the envelope
	// has and the declaration lacks is caught.
	events[0].Target = &auditexport.Target{Type: "project", ID: "7"}
	events[0].Correlation = &auditexport.Correlation{TraceID: "4bf92f3577b34da6a3ce929d0e0e4736"}
	events[0].OCSF = &auditexport.OCSF{ClassUID: 2004, CategoryUID: 2}
	sendAll(t, r.sink, events)
	if r.endpoint.Issued() != 1 || len(r.endpoint.Assertions()) != 1 {
		t.Fatalf("%d tokens issued for %d signed assertions, want one each", r.endpoint.Issued(), len(r.endpoint.Assertions()))
	}
	got := r.dce.Events()
	if len(got) != len(events) {
		t.Fatalf("%d items accepted, want %d (answers %v)", len(got), len(events), r.dce.Statuses())
	}
	columns := sentinelColumns(t)
	for i, raw := range got {
		var item map[string]json.RawMessage
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatal(err)
		}
		for key := range item {
			if !slices.Contains(columns, key) {
				t.Errorf("item %d holds %s, which is not a documented column", i, key)
			}
		}
		var e auditexport.Event
		if err := json.Unmarshal(raw, &e); err != nil || e.EventID != events[i].EventID || e.Time == "" {
			t.Errorf("item %d: %s", i, raw)
		}
	}
	// The page's table lists the same columns as the stream, time aside
	// (the transform makes it TimeGenerated).
	table := pageText(t, sentinelPage)
	for _, c := range columns {
		if c == "time" {
			continue
		}
		if !strings.Contains(table, "| `"+c+"` |") || !strings.Contains(table, `{"name": "`+c+`", "type":`) {
			t.Errorf("column %s of the stream is not in the table's column list and schema", c)
		}
	}
}

// An envelope field the stream does not declare is refused by the mock,
// as Azure Monitor would drop it: the check above is not vacuous.
func TestRecipeSentinelMockRefusesAnUndeclaredColumn(t *testing.T) {
	r := newSentinelRig(t)
	short := exporttest.NewLogsIngestionReceiver(t, r.endpoint, "dcr-x", "Custom-X", auditexport.LogsIngestionAPIVersion, []string{"time", "event_id"})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, short.URL()+"/dataCollectionRules/dcr-x/streams/Custom-X?api-version="+auditexport.LogsIngestionAPIVersion,
		strings.NewReader(`[{"time":"2026-12-12T09:00:00Z","event_id":"e","source":"security_signal"}]`))
	if err != nil {
		t.Fatal(err)
	}
	// A token the endpoint issued: get one through the recipe sink.
	sendAll(t, r.sink, recipeEvents(t, 1))
	req.Header.Set("Authorization", "Bearer "+r.endpoint.Tokens()[0])
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("an undeclared column answered %d", resp.StatusCode)
	}
}

// bigEvents are n events whose details make each about size bytes.
func bigEvents(t *testing.T, n, size int) []auditexport.Event {
	t.Helper()
	events := recipeEvents(t, n)
	for i := range events {
		events[i].Details = map[string]any{"note": strings.Repeat("x", size)}
	}
	return events
}

func TestRecipeSentinelSplitsABatchAboveOneMB(t *testing.T) {
	r := newSentinelRig(t)
	// 40 events of about 60 KB: a batch of about 2.4 MB, more than twice
	// the API's limit, and each field below the 64 KB the receiver keeps.
	events := bigEvents(t, 40, 60_000)
	total := 0
	for _, e := range events {
		raw, _ := json.Marshal(e)
		total += len(raw)
	}
	if total <= exporttest.LogsIngestionMaxBody*2 {
		t.Fatalf("the batch is %d bytes, not above 2 MB", total)
	}
	sendAll(t, r.sink, events)
	sizes := r.dce.AcceptedSizes()
	if len(sizes) < 3 {
		t.Fatalf("%d calls for %d bytes", len(sizes), total)
	}
	for i, n := range sizes {
		if n > r.sink.MaxBatchBytes || n >= exporttest.LogsIngestionMaxBody {
			t.Errorf("call %d is %d bytes, over the limit of %d", i, n, r.sink.MaxBatchBytes)
		}
	}
	for _, e := range events {
		if r.dce.Delivered(e.EventID) != 1 {
			t.Errorf("event %s delivered %d times", e.EventID, r.dce.Delivered(e.EventID))
		}
	}
	for _, code := range r.dce.Statuses() {
		if code != http.StatusNoContent {
			t.Fatalf("answers %v: a call was refused", r.dce.Statuses())
		}
	}
}

// The mock refuses a call above 1 MB with 413, as the API does: with the
// limit raised past it, the first call of the same batch is refused (the
// sink then halves it on the 413), so the stated limit is what keeps every
// call in on the first try.
func TestRecipeSentinelMockRefusesACallAboveOneMB(t *testing.T) {
	r := newSentinelRig(t)
	entry := maps.Clone(r.block.Entry)
	entry["maxBatchBytes"] = 4 << 20
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM, cert := exporttest.ClientCertificate(t)
	r.endpoint.RequireAssertion(cert)
	sink := auditexport.RecipeOAuthSinkForTest(t, raw, map[string]string{r.block.secretFile(t, "clientKeyFile"): keyPEM}, r.dce.URL(),
		auditexport.RecipeOAuth{TokenURL: r.endpoint.URL(), TokenClient: r.endpoint.Client(), Sleep: r.waits.sleep})
	events := bigEvents(t, 30, 60_000)
	if err := sink.Send(context.Background(), events); err != nil {
		t.Fatalf("the halves were not delivered: %v", err)
	}
	if statuses := r.dce.Statuses(); len(statuses) == 0 || statuses[0] != http.StatusRequestEntityTooLarge {
		t.Fatalf("a 1.8 MB call answered %v, want 413 first", statuses)
	}
	for _, e := range events {
		if r.dce.Delivered(e.EventID) != 1 {
			t.Errorf("event %s delivered %d times", e.EventID, r.dce.Delivered(e.EventID))
		}
	}
}

func TestRecipeSentinelHonoursRetryAfterAndLosesNothing(t *testing.T) {
	r := newSentinelRig(t)
	r.dce.Throttle(2, "7")
	events := recipeEvents(t, 8)
	pending := events
	ctx := context.Background()
	for pass := 0; len(pending) > 0; pass++ {
		if pass > 5 {
			t.Fatalf("%d events still pending after %d passes", len(pending), pass)
		}
		err := r.sink.Send(ctx, pending)
		var partial *auditexport.PartialError
		switch {
		case err == nil:
			pending = nil
		case errors.As(err, &partial):
			pending = pending[partial.Settled:]
		default:
			// Nothing settled: the relay offers the same events again.
			var permanent *auditexport.PermanentError
			if errors.As(err, &permanent) {
				t.Fatalf("a 429 dead-lettered events: %v", err)
			}
		}
	}
	statuses := r.dce.Statuses()
	if len(statuses) < 3 || statuses[0] != http.StatusTooManyRequests || statuses[1] != http.StatusTooManyRequests {
		t.Fatalf("answers %v, want two 429 then 204", statuses)
	}
	// Each 429 asked for 7 seconds; the sink waited exactly that before the
	// next call, not its own back-off.
	waits := r.waits.all()
	if len(waits) < 2 {
		t.Fatalf("waits %v: the Retry-After was not honoured", waits)
	}
	for _, w := range waits[:2] {
		if w < 6*time.Second || w > 7*time.Second {
			t.Errorf("waited %s for a Retry-After of 7s (all waits %v)", w, waits)
		}
	}
	for _, e := range events {
		if n := r.dce.Delivered(e.EventID); n != 1 {
			t.Errorf("event %s delivered %d times, want once", e.EventID, n)
		}
	}
}

// A Logs Ingestion sink with another rule id or tenant id than the
// allowlist entry is refused, at save (TargetPolicy.Check, the check the
// store runs) and so before every send; the recipe's own entry passes.
func TestRecipeSentinelAllowlistPinsTheRuleAndTheTenant(t *testing.T) {
	b := block(t, sentinelPage, "values.yaml (Microsoft Sentinel, Logs Ingestion API)")
	opts, _ := b.Entry["options"].(map[string]any)
	url, _ := b.Entry["url"].(string)
	m := dcrPathRe.FindStringSubmatch(url)
	host := strings.Split(strings.TrimPrefix(url, "https://"), "/")[0]
	rule, tenant := opts["dataCollectionRuleId"].(string), opts["entraTenantId"].(string)
	if m == nil || m[1] != rule {
		t.Fatalf("the recipe's rule id %s is not the one of its url %s", rule, url)
	}
	entries := pageAllowedTargets(t)
	var entry *auditexport.AllowedTarget
	for i := range entries {
		if entries[i].Host == host {
			entry = &entries[i]
		}
	}
	if entry == nil || entry.DataCollectionRuleID != rule || entry.EntraTenantID != tenant {
		t.Fatalf("the page's allowlist example %+v does not pin the recipe's host, rule and tenant", entries)
	}
	policy := auditexport.TargetPolicy{Targets: entries}
	sink := func(options map[string]any) auditexport.TargetSink {
		return auditexport.TargetSink{Origin: auditexport.SinkOriginAdministrator, Type: auditexport.SinkTypeWebhook, Target: url,
			AuthMode: auditexport.AuthModeOAuth2, Options: options}
	}
	if err := policy.Check(sink(opts)); err != nil {
		t.Fatalf("the recipe's sink is refused by the page's own allowlist: %v", err)
	}
	for name, change := range map[string][2]string{
		"another rule id":   {"dataCollectionRuleId", "dcr-ffffffffffffffffffffffffffffffff"},
		"another tenant id": {"entraTenantId", "99999999-9999-9999-9999-999999999999"},
	} {
		other := maps.Clone(opts)
		other[change[0]] = change[1]
		if err := policy.Check(sink(other)); !errors.Is(err, auditexport.ErrTargetNotAllowed) {
			t.Errorf("%s: %v, want the target refused", name, err)
		}
	}
	// And a definition whose rule id is not the url's never reaches the
	// policy: the start refuses it.
	other := maps.Clone(b.Entry)
	o := maps.Clone(opts)
	o["dataCollectionRuleId"] = "dcr-ffffffffffffffffffffffffffffffff"
	other["options"] = o
	raw, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	if err := auditexport.CheckRecipeEntryForTest(raw); err == nil || !strings.Contains(err.Error(), "not the data collection rule id of the url") {
		t.Fatalf("a rule id that is not the url's: %v", err)
	}
}

// pageAllowedTargets is the allowedTargets example of the page.
func pageAllowedTargets(t *testing.T) []auditexport.AllowedTarget {
	t.Helper()
	text := pageText(t, sentinelPage)
	start := strings.Index(text, "```yaml\nmain:\n  auditExport:\n    allowedTargets:")
	if start < 0 {
		t.Fatal("the page has no allowedTargets example")
	}
	body := text[start+len("```yaml\n"):]
	body = body[:strings.Index(body, "\n```")]
	return parseAllowedTargetsYAML(t, body)
}

// pageText is a recipe page's text.
func pageText(t *testing.T, page string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(ocsftest.RepoRoot(), "apps/elitea-docs/src/content/docs/integrations/siem", page))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// parseAllowedTargetsYAML reads main.auditExport.allowedTargets of a
// values block and validates it the way the start does (the chart renders
// the list to JSON unchanged).
func parseAllowedTargetsYAML(t *testing.T, body string) []auditexport.AllowedTarget {
	t.Helper()
	var doc struct {
		Main struct {
			AuditExport struct {
				AllowedTargets []map[string]any `yaml:"allowedTargets"`
			} `yaml:"auditExport"`
		} `yaml:"main"`
	}
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"targets": doc.Main.AuditExport.AllowedTargets})
	if err != nil {
		t.Fatal(err)
	}
	targets, err := auditexport.ParseAllowedTargets(raw, false)
	if err != nil {
		t.Fatalf("the page's allowedTargets example is refused at start: %v", err)
	}
	return targets
}
