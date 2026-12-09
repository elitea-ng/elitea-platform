package api

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
)

// supportRefBodyField finds a support_ref that is a field of an encoded body:
// a JSON struct tag or a map literal key. A log attribute
// (slog.String("support_ref", ...)) or a switch case on an attribute key is
// a log line, not a body, and is not matched.
var supportRefBodyField = regexp.MustCompile(`json:"support_ref[,"]|(?m)(^|[{,])\s*"support_ref"\s*:`)

// traceIDBodyField is the same shape for trace_id.
var traceIDBodyField = regexp.MustCompile(`json:"trace_id[,"]|(?m)(^|[{,])\s*"trace_id"\s*:`)

// knownSupportRefWriters are the Go files of the HTTP error writers that put
// support_ref in a body: Main's shared writer, Main's generated contract
// types and the gateway's OpenAI-shaped writer. A new one must also carry
// trace_id (ADR-0058 E8.20) and be added here, so the review sees it.
var knownSupportRefWriters = []string{
	"libs/go/faults/httperr/write.go",
	"services/elitea-llm-gateway/internal/llmproxy/httpio.go",
	"services/elitea-main/internal/api/generated/api.gen.go",
}

// supportRefScanRoots are the Go trees that serve HTTP error bodies to a
// client. The Rust services answer no public HTTP error body; their
// support_ref is a log and event field.
var supportRefScanRoots = []string{"services/elitea-main", "services/elitea-llm-gateway", "libs/go/faults"}

// skippedScanDir reports a directory that holds no source of a writer:
// version control, tool state and build output.
func skippedScanDir(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch name {
	case "node_modules", "testdata", "vendor", "bin", "dist", "build":
		return true
	}
	return false
}

// TestEveryErrorBodyWithASupportRefAlsoCarriesTheTraceID is the guard of
// ADR-0058 E8.20: every Main error writer that answers support_ref also
// answers trace_id, so a client error can be joined to its trace whenever
// the client shows the reference.
func TestEveryErrorBodyWithASupportRefAlsoCarriesTheTraceID(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, dir := range supportRefScanRoots {
		walkErr := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if skippedScanDir(entry.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !supportRefBodyField.Match(data) {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			found = append(found, rel)
			if !traceIDBodyField.Match(data) {
				t.Errorf("%s writes support_ref in a body but no trace_id beside it (ADR-0058 E8.20)", rel)
			}
			return nil
		})
		if walkErr != nil {
			t.Fatal(walkErr)
		}
	}
	sort.Strings(found)
	want := append([]string(nil), knownSupportRefWriters...)
	sort.Strings(want)
	if strings.Join(found, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the error writers that answer support_ref changed:\n got: %v\nwant: %v\nadd trace_id to a new writer and list it in knownSupportRefWriters", found, want)
	}
}

// The scan above sees that a writer declares trace_id; this sees that Main's
// shared writer fills it: through httperr.Write, as Main's handlers answer,
// a traced request with a support reference gets the span's trace id beside
// it, and an untraced one gets none.
func TestMainsSharedErrorWriterFillsTheTraceID(t *testing.T) {
	const want = "4bf92f3577b34da6a3ce929d0e0e4736"
	traceID, err := trace.TraceIDFromHex(want)
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex("00f067aa0ba902b7")
	if err != nil {
		t.Fatal(err)
	}
	spanContext := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled})
	for name, tc := range map[string]struct {
		traced bool
		want   string
	}{"traced": {true, want}, "untraced": {false, ""}} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/api/v2/x", nil)
			ctx := faults.WithSupportRef(request.Context(), "sr-00112233445566ff")
			if tc.traced {
				ctx = trace.ContextWithSpanContext(ctx, spanContext)
			}
			recorder := httptest.NewRecorder()
			httperr.Write(recorder, request.WithContext(ctx), slog.New(slog.DiscardHandler), http.StatusInternalServerError, faults.Unexpected(errors.New("boom")))
			var body struct {
				SupportRef string `json:"support_ref"`
				TraceID    string `json:"trace_id"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.SupportRef != "sr-00112233445566ff" || body.TraceID != tc.want {
				t.Fatalf("body = %s, want support_ref beside trace_id %q", recorder.Body.String(), tc.want)
			}
		})
	}
}
