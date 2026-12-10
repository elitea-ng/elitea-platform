package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// writeRequest writes the sample request's protobuf to the named file and
// exits, so the golden can be re-captured from a real collector:
//
//	go test -run TestWriteSampleRequest -write-request /tmp/req.pb
//	curl --data-binary @/tmp/req.pb -H 'Content-Type: application/x-protobuf' http://127.0.0.1:<port>/v1/traces
//
// against the collector of deploy/otel-collector-recorder.yaml
// (otel/opentelemetry-collector-contrib:0.114.0, the stack's), and copy the
// line it writes to testdata/collector.jsonl.
var writeRequest = flag.String("write-request", "", "write the sample request's protobuf to this file")

// update rewrites testdata/recorder.jsonl, the line this program writes for
// the sample request. scripts/ci/assert-chat-trace.test.mjs parses it beside
// testdata/collector.jsonl and requires the same spans from both.
var update = flag.Bool("update", false, "rewrite testdata/recorder.jsonl")

func str(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func id(hexText string) []byte {
	b := make([]byte, len(hexText)/2)
	for i := range b {
		var v byte
		for _, c := range hexText[2*i : 2*i+2] {
			v <<= 4
			switch {
			case c >= '0' && c <= '9':
				v |= byte(c - '0')
			default:
				v |= byte(c-'a') + 10
			}
		}
		b[i] = v
	}
	return b
}

// sampleRequest is one export of two services, with every value form the
// journeys read (ids, kinds, status, int, double, bool, bytes, array and
// kvlist attributes, an event and a link). It is a TracesData: on the wire
// that is the ExportTraceServiceRequest the exporters send (field 1,
// resource_spans).
func sampleRequest() *tracepb.TracesData {
	trace := id("0af7651916cd43dd8448eb211c80319c")
	return &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{
		{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{str("service.name", "elitea-main")}},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Scope: &commonpb.InstrumentationScope{Name: "elitea-main/http", Version: "1.0.0"},
				Spans: []*tracepb.Span{{
					TraceId:           trace,
					SpanId:            id("a000000000000001"),
					ParentSpanId:      id("b7ad6b7169203331"),
					Name:              "POST /messages",
					Kind:              tracepb.Span_SPAN_KIND_SERVER,
					StartTimeUnixNano: 1765370000000000000,
					EndTimeUnixNano:   1765370000500000000,
					Attributes: []*commonpb.KeyValue{
						str("http.route", "/api/v2/messages"),
						{Key: "http.status_code", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 200}}},
						{Key: "ratio", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: 0.5}}},
						{Key: "retried", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}},
						{Key: "raw", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: []byte{1, 2, 3}}}},
						{Key: "list", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: []*commonpb.AnyValue{
							{Value: &commonpb.AnyValue_StringValue{StringValue: "a"}},
						}}}}},
						{Key: "map", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: []*commonpb.KeyValue{str("k", "v")}}}}},
					},
					Events: []*tracepb.Span_Event{{TimeUnixNano: 1765370000100000000, Name: "exception", Attributes: []*commonpb.KeyValue{str("exception.type", "x")}}},
					Status: &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK},
				}},
			}},
		},
		{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{str("service.name", "elitea-llm-gateway")}},
			ScopeSpans: []*tracepb.ScopeSpans{{
				Scope: &commonpb.InstrumentationScope{Name: "gateway"},
				Spans: []*tracepb.Span{{
					TraceId:           trace,
					SpanId:            id("d000000000000002"),
					ParentSpanId:      id("a000000000000001"),
					Name:              "llm.provider_call",
					Kind:              tracepb.Span_SPAN_KIND_CLIENT,
					StartTimeUnixNano: 1765370000200000000,
					EndTimeUnixNano:   1765370000400000000,
					Links:             []*tracepb.Span_Link{{TraceId: trace, SpanId: id("c000000000000001")}},
					Status:            &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: "provider refused"},
				}},
			}},
		},
	}}
}

// TestWriteSampleRequest is the golden's capture recipe. It always marshals
// the sample request and checks it decodes back to the same message, so the
// recipe cannot rot; it writes the file only with -write-request. It never
// skips (scripts/go/declared-skips.txt stays unchanged).
func TestWriteSampleRequest(t *testing.T) {
	raw, err := proto.Marshal(sampleRequest())
	if err != nil {
		t.Fatal(err)
	}
	var back tracepb.TracesData
	if err := proto.Unmarshal(raw, &back); err != nil {
		t.Fatalf("the sample request does not decode: %v", err)
	}
	if !proto.Equal(&back, sampleRequest()) {
		t.Fatal("the sample request does not round-trip")
	}
	if *writeRequest == "" {
		return
	}
	if err := os.WriteFile(*writeRequest, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func canonical(t *testing.T, line []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, line)
	}
	return v
}

func post(t *testing.T, h http.Handler, path string, body []byte, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/x-protobuf")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// The line the recorder writes is the collector's, value for value.
func TestTraceExportIsWrittenAsTheCollectorWritesIt(t *testing.T) {
	golden, err := os.ReadFile(filepath.Join("testdata", "collector.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	want := canonical(t, bytes.TrimSpace(golden))
	raw, err := proto.Marshal(sampleRequest())
	if err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(raw)
	_ = zw.Close()

	var out bytes.Buffer
	h := newHandler(&out)
	if rec := post(t, h, "/v1/traces", raw, nil); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("plain export: %d %q", rec.Code, rec.Body.String())
	}
	if rec := post(t, h, "/v1/traces", gz.Bytes(), map[string]string{"Content-Encoding": "gzip"}); rec.Code != http.StatusOK {
		t.Fatalf("gzip export: %d %q", rec.Code, rec.Body.String())
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("want one line per export, got %d:\n%s", len(lines), out.String())
	}
	recorded := filepath.Join("testdata", "recorder.jsonl")
	if *update {
		if err := os.WriteFile(recorded, []byte(lines[0]+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	committed, err := os.ReadFile(recorded)
	if err != nil {
		t.Fatal(err)
	}
	if string(bytes.TrimSpace(committed)) != lines[0] {
		t.Errorf("%s is not the line the recorder writes now (go test -update):\n got %s\nfile %s", recorded, lines[0], bytes.TrimSpace(committed))
	}
	for i, l := range lines {
		got := canonical(t, []byte(l))
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		if !bytes.Equal(gb, wb) {
			t.Errorf("line %d differs from the collector's:\n got %s\nwant %s", i+1, gb, wb)
		}
	}
}

// An export with no span writes nothing (the collector's file exporter
// writes nothing for it either); metrics and logs are accepted and dropped.
func TestEmptyTracesMetricsAndLogsWriteNothing(t *testing.T) {
	var out bytes.Buffer
	h := newHandler(&out)
	for _, p := range []string{"/v1/traces", "/v1/metrics", "/v1/logs"} {
		if rec := post(t, h, p, nil, nil); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", p, rec.Code)
		}
	}
	if out.Len() != 0 {
		t.Fatalf("wrote %q", out.String())
	}
}

func TestRefusesWhatIsNotAnOTLPProtobufExport(t *testing.T) {
	var out bytes.Buffer
	h := newHandler(&out)
	cases := []struct {
		name   string
		body   []byte
		header map[string]string
	}{
		{"not protobuf", []byte{0xff, 0xff, 0xff}, nil},
		{"JSON body", []byte(`{}`), map[string]string{"Content-Type": "application/json"}},
		{"unknown encoding", []byte{}, map[string]string{"Content-Encoding": "br"}},
		{"bad gzip", []byte("nope"), map[string]string{"Content-Encoding": "gzip"}},
	}
	for _, c := range cases {
		if rec := post(t, h, "/v1/traces", c.body, c.header); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", c.name, rec.Code)
		}
	}
	if out.Len() != 0 {
		t.Fatalf("wrote %q", out.String())
	}
}

// Metrics and logs are dropped whatever their content type or encoding: an
// exporter configured for JSON or another encoding never sees a failure.
func TestMetricsAndLogsAreAcceptedInAnyFormat(t *testing.T) {
	var out bytes.Buffer
	h := newHandler(&out)
	for _, p := range []string{"/v1/metrics", "/v1/logs"} {
		for _, header := range []map[string]string{
			{"Content-Type": "application/json"},
			{"Content-Encoding": "br"},
			{"Content-Type": "text/plain", "Content-Encoding": "gzip"},
		} {
			if rec := post(t, h, p, []byte(`{"resourceMetrics":[]}`), header); rec.Code != http.StatusOK {
				t.Errorf("%s %v: %d, want 200", p, header, rec.Code)
			}
		}
	}
	if out.Len() != 0 {
		t.Fatalf("wrote %q", out.String())
	}
}

// A trace export over maxBody is 413 with one message, plain or gzip.
func TestOversizedTraceExportIs413PlainOrGzip(t *testing.T) {
	big := bytes.Repeat([]byte{0}, maxBody+1)
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	if _, err := zw.Write(big); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	h := newHandler(&bytes.Buffer{})
	for name, c := range map[string]struct {
		body   []byte
		header map[string]string
	}{
		"plain": {big, nil},
		"gzip":  {zipped.Bytes(), map[string]string{"Content-Encoding": "gzip"}},
	} {
		rec := post(t, h, "/v1/traces", c.body, c.header)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: %d, want 413", name, rec.Code)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != errTooLarge.Error() {
			t.Errorf("%s: message %q, want %q", name, got, errTooLarge.Error())
		}
	}
}

func TestWithoutASinkTracesAreAcceptedAndDropped(t *testing.T) {
	raw, _ := proto.Marshal(sampleRequest())
	if rec := post(t, newHandler(nil), "/v1/traces", raw, nil); rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
}

func TestHealthz(t *testing.T) {
	rec := httptest.NewRecorder()
	newHandler(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
}

// A spans file that cannot be opened stops the program, naming it.
func TestRunFailsOnAnUnopenableFile(t *testing.T) {
	err := run("127.0.0.1:0", filepath.Join(t.TempDir(), "missing", "spans.jsonl"))
	if err == nil || !strings.Contains(err.Error(), "cannot open the spans file") {
		t.Fatalf("err = %v", err)
	}
}
