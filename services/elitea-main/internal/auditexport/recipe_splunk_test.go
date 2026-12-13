package auditexport_test

// The Splunk recipe (ADR-0058 E4.10, issue 2397). The page is the contract:
// each `recipe-config` block of
// apps/elitea-docs/src/content/docs/integrations/siem/splunk.mdx is loaded
// as the sink entry it tells a reader to write, checked and built the way
// boot does (RecipeSinkForTest), and sent test events to the HEC mock of
// exporttest: Splunk Enterprise with ack: required through the
// acknowledgement channel (delete on read), Splunk Cloud Platform with
// ack: off on HTTP 200. A page that drifts from the code fails here.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf/ocsftest"
)

// recipeBlock is one `recipe-config` block of a recipe page.
type recipeBlock struct {
	// Title is the block's title="…".
	Title string
	// Entry is the one main.auditExport.sinks[] entry of the block, as JSON
	// (the chart renders the list to JSON unchanged).
	Entry map[string]any
	// SecretName is the block's main.auditExport.secretName.
	SecretName string
	// Headers is the last ```json block of the page before this block: the
	// headers file the page tells a reader to write.
	Headers map[string]string
}

var (
	fenceRe = regexp.MustCompile("(?m)^```([a-z]+)(.*)$")
	titleRe = regexp.MustCompile(`title="([^"]*)"`)
)

// recipeBlocks reads the recipe-config blocks of a page under
// apps/elitea-docs/src/content/docs/integrations/siem.
func recipeBlocks(t *testing.T, page string) []recipeBlock {
	t.Helper()
	path := filepath.Join(ocsftest.RepoRoot(), "apps/elitea-docs/src/content/docs/integrations/siem", page)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	var (
		out     []recipeBlock
		headers map[string]string
	)
	for _, m := range fenceRe.FindAllStringSubmatchIndex(text, -1) {
		lang, meta := text[m[2]:m[3]], text[m[4]:m[5]]
		bodyStart := m[1] + 1
		end := strings.Index(text[bodyStart:], "\n```")
		if end < 0 {
			t.Fatalf("%s: an unclosed code block", page)
		}
		body := text[bodyStart : bodyStart+end]
		switch {
		case lang == "json":
			// A headers file is a JSON object of strings. Another JSON
			// block (a table schema, a rule definition) must still be
			// JSON, and is not a headers file.
			if !json.Valid([]byte(body)) {
				t.Fatalf("%s: a json block does not parse", page)
			}
			headers = nil
			var h map[string]string
			if json.Unmarshal([]byte(body), &h) == nil {
				headers = h
			}
		case lang == "yaml" && strings.HasPrefix(strings.TrimSpace(meta), "recipe-config"):
			out = append(out, parseRecipeBlock(t, page, meta, body, headers))
		}
	}
	if len(out) == 0 {
		t.Fatalf("%s has no recipe-config block", page)
	}
	return out
}

func parseRecipeBlock(t *testing.T, page, meta, body string, headers map[string]string) recipeBlock {
	t.Helper()
	var doc struct {
		Main struct {
			AuditExport struct {
				SecretName string           `yaml:"secretName"`
				Sinks      []map[string]any `yaml:"sinks"`
			} `yaml:"auditExport"`
		} `yaml:"main"`
	}
	dec := yaml.NewDecoder(strings.NewReader(body))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("%s: a recipe-config block is not main.auditExport values: %v", page, err)
	}
	sinks := doc.Main.AuditExport.Sinks
	if len(sinks) != 1 {
		t.Fatalf("%s: a recipe-config block holds %d sinks, want one", page, len(sinks))
	}
	b := recipeBlock{Entry: sinks[0], SecretName: doc.Main.AuditExport.SecretName, Headers: headers}
	if m := titleRe.FindStringSubmatch(meta); m != nil {
		b.Title = m[1]
	}
	return b
}

// block is the recipe block of the page titled title.
func block(t *testing.T, page, title string) recipeBlock {
	t.Helper()
	for _, b := range recipeBlocks(t, page) {
		if b.Title == title {
			return b
		}
	}
	t.Fatalf("%s has no recipe-config block titled %q", page, title)
	return recipeBlock{}
}

// entryJSON is the entry as the sinks file holds it.
func (b recipeBlock) entryJSON(t *testing.T) []byte {
	t.Helper()
	raw, err := json.Marshal(b.Entry)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// secretFile is the file name the entry gives for key; a file it names
// needs the block's secretName.
func (b recipeBlock) secretFile(t *testing.T, key string) string {
	t.Helper()
	name, _ := b.Entry[key].(string)
	if name == "" {
		t.Fatalf("the recipe entry names no %s", key)
	}
	if b.SecretName == "" {
		t.Fatalf("the recipe entry names %s, and its block sets no main.auditExport.secretName", key)
	}
	return name
}

// recipeEvents are n events of the signal stream, with delivery_seq, the
// way the relay hands them to a sink.
func recipeEvents(t *testing.T, n int) []auditexport.Event {
	t.Helper()
	types := []string{"platform.sink_changed", "content.prompt_injection", "access.break_glass_activated", "egress.token_invalid"}
	out := make([]auditexport.Event, n)
	for i := range out {
		out[i] = signalOf(t, types[i%len(types)], 900+i)
		seq := int64(i + 1)
		out[i].DeliverySeq = &seq
	}
	return out
}

const recipeHECToken = "5b0e8c1a-7d2f-4e3b-9a61-c0ffee000001"

func TestRecipeSplunkEnterpriseAckRequiredSettlesOnTheAcknowledgement(t *testing.T) {
	b := block(t, "splunk.mdx", "values.yaml (Splunk Enterprise)")
	mock := exporttest.NewHECReceiver(t, recipeHECToken)
	sink := auditexport.RecipeSinkForTest(t, b.entryJSON(t), map[string]string{b.secretFile(t, "hecTokenFile"): recipeHECToken}, mock.URL())
	if sink.Format != auditexport.FormatSplunkHEC || sink.Options["ack"] != auditexport.AckRequired {
		t.Fatalf("the Splunk Enterprise recipe is format %s with ack %v, want splunk_hec with ack required", sink.Format, sink.Options["ack"])
	}
	events := recipeEvents(t, 5)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := sink.Send(ctx, events); err != nil {
		t.Fatalf("Send: %v", err)
	}
	for _, e := range events {
		if mock.Delivered(e.EventID) != 1 {
			t.Errorf("event %s delivered %d times, want once", e.EventID, mock.Delivered(e.EventID))
		}
	}
	for _, got := range mock.Events() {
		if got.Index != "elitea" || got.Sourcetype != auditexport.DefaultHECSourcetype {
			t.Errorf("HEC event index %q, sourcetype %q", got.Index, got.Sourcetype)
		}
	}
	channels := mock.Channels()
	if len(channels) != 1 || mock.AckRequests() < 1 || mock.TrueReads() != mock.EventRequests() {
		t.Fatalf("channels %v, ack requests %d, true reads %d of %d event requests", channels, mock.AckRequests(), mock.TrueReads(), mock.EventRequests())
	}
	// The acknowledgement was read true and deleted: asking again answers
	// false, which is why a relay keeps the batch in flight on its position.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(mock.URL(), "/event")+"/ack?channel="+channels[0], bytes.NewReader([]byte(`{"acks":[0]}`)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Splunk "+recipeHECToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var answer struct {
		Acks map[string]bool `json:"acks"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil || answer.Acks["0"] {
		t.Fatalf("a second read of a true acknowledgement answered %v (%v), want false", answer.Acks, err)
	}
}

func TestRecipeSplunkCloudAckOffSettlesOnHTTP200(t *testing.T) {
	b := block(t, "splunk.mdx", "values.yaml (Splunk Cloud Platform)")
	mock := exporttest.NewHECReceiver(t, recipeHECToken)
	mock.AckDisabled()
	sink := auditexport.RecipeSinkForTest(t, b.entryJSON(t), map[string]string{b.secretFile(t, "hecTokenFile"): recipeHECToken}, mock.URL())
	if sink.Options["ack"] != auditexport.AckOff {
		t.Fatalf("the Splunk Cloud Platform recipe has ack %v, want off", sink.Options["ack"])
	}
	events := recipeEvents(t, 5)
	if err := sink.Send(context.Background(), events); err != nil {
		t.Fatalf("Send: %v", err)
	}
	for _, e := range events {
		if mock.Delivered(e.EventID) != 1 {
			t.Errorf("event %s delivered %d times, want once", e.EventID, mock.Delivered(e.EventID))
		}
	}
	if mock.AckRequests() != 0 || len(mock.Channels()) != 0 {
		t.Fatalf("ack: off sent %d acknowledgement requests on channels %v", mock.AckRequests(), mock.Channels())
	}
}

// A Splunk block that drifts from what the code accepts fails to load: the
// same block without ack is refused at start.
func TestRecipeSplunkBlockWithoutAckIsRefused(t *testing.T) {
	b := block(t, "splunk.mdx", "values.yaml (Splunk Cloud Platform)")
	options, _ := b.Entry["options"].(map[string]any)
	delete(options, "ack")
	raw, err := json.Marshal(b.Entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := auditexport.CheckRecipeEntryForTest(raw); err == nil || !strings.Contains(err.Error(), "options.ack is required") {
		t.Fatalf("an entry without ack: %v", err)
	}
}
