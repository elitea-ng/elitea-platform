package exporttest

// A mock Azure Monitor data collection endpoint (the Logs Ingestion API),
// for the Microsoft Sentinel recipe (ADR-0058 E4.11, issue 2398). It
// insists on what the API takes:
//
//   - POST /dataCollectionRules/<rule id>/streams/<stream> with the query
//     api-version=<version>, exactly once;
//   - "Authorization: Bearer <token>" with a token its TokenEndpoint
//     issued (the Entra token of the client credentials grant);
//   - Content-Type application/json and a body of at most
//     LogsIngestionMaxBody bytes (413 above);
//   - a bare JSON array of objects whose keys are all columns of the
//     stream declaration (400 otherwise: the API would drop them).
//
// Throttle scripts 429 answers with a Retry-After, the way the API answers
// a rule over its request rate. It answers 204 on success, as the API does.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
)

// LogsIngestionMaxBody is the most bytes the mock takes in one call: the
// API's limit of 1 MB, read as 10^6 bytes, the stricter reading.
const LogsIngestionMaxBody = 1_000_000

// LogsIngestionReceiver is the mock data collection endpoint.
type LogsIngestionReceiver struct {
	s        *server
	endpoint *TokenEndpoint
	path     string
	version  string
	columns  []string

	mu         sync.Mutex
	throttle   int
	retryAfter string
	events     []json.RawMessage
	delivered  map[string]int
	statuses   []int
	sizes      []int
}

// NewLogsIngestionReceiver starts a data collection endpoint for the rule
// and stream that takes the endpoint's tokens, the api-version and the
// stream declaration's columns.
func NewLogsIngestionReceiver(t *testing.T, endpoint *TokenEndpoint, ruleID, stream, apiVersion string, columns []string) *LogsIngestionReceiver {
	t.Helper()
	if len(columns) == 0 {
		t.Fatal("a stream declaration with no columns")
	}
	l := &LogsIngestionReceiver{endpoint: endpoint, path: "/dataCollectionRules/" + ruleID + "/streams/" + stream,
		version: apiVersion, columns: slices.Clone(columns), delivered: map[string]int{}}
	l.s = start(t, http.HandlerFunc(l.ServeHTTP))
	return l
}

// URL is the endpoint's base URL.
func (l *LogsIngestionReceiver) URL() string { return l.s.URL() }

// Throttle makes the next n requests answer 429 with the Retry-After value.
func (l *LogsIngestionReceiver) Throttle(n int, retryAfter string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.throttle, l.retryAfter = n, retryAfter
}

// Events are the accepted array items, in order, as received.
func (l *LogsIngestionReceiver) Events() []json.RawMessage {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// Delivered is how many accepted calls held the event id.
func (l *LogsIngestionReceiver) Delivered(eventID string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.delivered[eventID]
}

// Statuses are the answers, one per request, in order.
func (l *LogsIngestionReceiver) Statuses() []int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.statuses)
}

// Requests counts every request.
func (l *LogsIngestionReceiver) Requests() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.statuses)
}

// AcceptedSizes are the body sizes of the accepted calls, in order.
func (l *LogsIngestionReceiver) AcceptedSizes() []int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sizes)
}

func (l *LogsIngestionReceiver) answer(w http.ResponseWriter, code int) {
	l.statuses = append(l.statuses, code)
	w.WriteHeader(code)
}

// ServeHTTP checks the call in the order the API does: the route, the
// token, the throttle, then the body.
func (l *LogsIngestionReceiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, LogsIngestionMaxBody+1))
	issued := l.endpoint.Tokens()
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil || r.Method != http.MethodPost || r.URL.Path != l.path {
		l.answer(w, http.StatusNotFound)
		return
	}
	if versions := r.URL.Query()["api-version"]; len(versions) != 1 || versions[0] != l.version || len(r.URL.Query()) != 1 {
		l.answer(w, http.StatusBadRequest)
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !slices.Contains(issued, token) {
		l.answer(w, http.StatusUnauthorized)
		return
	}
	if l.throttle > 0 {
		l.throttle--
		w.Header().Set("Retry-After", l.retryAfter)
		l.answer(w, http.StatusTooManyRequests)
		return
	}
	if len(body) > LogsIngestionMaxBody {
		// Read the rest before answering: a server that answers while the
		// client is still writing closes the connection, and the client
		// may see a reset instead of the 413.
		_, _ = io.Copy(io.Discard, r.Body)
		l.answer(w, http.StatusRequestEntityTooLarge)
		return
	}
	items, ok := l.items(r, body)
	if !ok {
		l.answer(w, http.StatusBadRequest)
		return
	}
	for _, item := range items {
		var e struct {
			EventID string `json:"event_id"`
		}
		_ = json.Unmarshal(item, &e)
		l.delivered[e.EventID]++
	}
	l.events = append(l.events, items...)
	l.sizes = append(l.sizes, len(body))
	l.answer(w, http.StatusNoContent)
}

// items parses a bare array of objects whose keys are all stream columns.
func (l *LogsIngestionReceiver) items(r *http.Request, body []byte) ([]json.RawMessage, bool) {
	if r.Header.Get("Content-Type") != "application/json" || !bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")) {
		return nil, false
	}
	var arr []json.RawMessage
	if json.Unmarshal(body, &arr) != nil || len(arr) == 0 {
		return nil, false
	}
	for _, item := range arr {
		var m map[string]json.RawMessage
		if json.Unmarshal(item, &m) != nil {
			return nil, false
		}
		for key := range m {
			if !slices.Contains(l.columns, key) {
				return nil, false
			}
		}
	}
	return arr, true
}
