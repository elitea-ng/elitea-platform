package exporttest

// Vendor intake mocks for the SIEM recipes (ADR-0058 E4.12, issue 2399).
// Each one insists on exactly the shape its vendor's intake takes, so a
// recipe whose framing or headers drift from what the vendor reads fails:
//
//   - DatadogReceiver: the Datadog logs intake (POST /api/v2/logs), the
//     DD-API-KEY header and a bare JSON array of objects;
//   - SecOpsReceiver: a Google SecOps webhook feed, the X-goog-api-key and
//     X-Webhook-Access-Key headers and newline-separated JSON objects, each
//     one event (no array, no envelope), at most 4 MB per call.
//
// The Elastic webhook path is the WebhookReceiver with RequireHeader and
// AcceptUnsigned; the Elastic and Datadog OTLP paths are the OTLPReceiver.

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"testing"
)

// The vendor header names the mocks require.
const (
	HeaderDatadogAPIKey   = "DD-API-KEY"
	HeaderSecOpsAPIKey    = "X-goog-api-key"
	HeaderSecOpsFeedToken = "X-Webhook-Access-Key"
)

// SecOpsMaxBody is the most bytes a SecOps webhook feed takes in one call.
const SecOpsMaxBody = 4 << 20

// vendorReceiver records the accepted events of a strict intake.
type vendorReceiver struct {
	s *server

	mu       sync.Mutex
	events   []json.RawMessage
	refused  int
	requests int
}

func (v *vendorReceiver) record(events []json.RawMessage) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.requests++
	v.events = append(v.events, events...)
}

func (v *vendorReceiver) refuse(w http.ResponseWriter, code int) {
	v.mu.Lock()
	v.requests++
	v.refused++
	v.mu.Unlock()
	w.WriteHeader(code)
}

// Events are the accepted events, in order, as received.
func (v *vendorReceiver) Events() []json.RawMessage {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]json.RawMessage(nil), v.events...)
}

// Refused counts the requests the intake refused.
func (v *vendorReceiver) Refused() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.refused
}

// Requests counts every request.
func (v *vendorReceiver) Requests() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.requests
}

// URL is the receiver's base URL.
func (v *vendorReceiver) URL() string { return v.s.URL() }

func headerIs(r *http.Request, name, want string) bool {
	got := r.Header.Values(name)
	return len(got) == 1 && subtle.ConstantTimeCompare([]byte(got[0]), []byte(want)) == 1
}

// DatadogReceiver is the Datadog logs intake mock.
type DatadogReceiver struct {
	vendorReceiver
	apiKey string
}

// NewDatadogReceiver starts a Datadog logs intake that takes apiKey.
func NewDatadogReceiver(t *testing.T, apiKey string) *DatadogReceiver {
	t.Helper()
	d := &DatadogReceiver{apiKey: apiKey}
	d.s = start(t, http.HandlerFunc(d.ServeHTTP))
	return d
}

// ServeHTTP answers 202 to a bare JSON array of objects with the API key,
// 403 without the key, 400 to any other body.
func (d *DatadogReceiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil || r.Method != http.MethodPost || r.URL.Path != "/api/v2/logs" {
		d.refuse(w, http.StatusNotFound)
		return
	}
	if !headerIs(r, HeaderDatadogAPIKey, d.apiKey) {
		d.refuse(w, http.StatusForbidden)
		return
	}
	var arr []json.RawMessage
	if r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(body, &arr) != nil || len(arr) == 0 {
		d.refuse(w, http.StatusBadRequest)
		return
	}
	for _, e := range arr {
		if !isObject(e) {
			d.refuse(w, http.StatusBadRequest)
			return
		}
	}
	d.record(arr)
	w.WriteHeader(http.StatusAccepted)
}

// SecOpsReceiver is the Google SecOps webhook feed mock.
type SecOpsReceiver struct {
	vendorReceiver
	apiKey, feedSecret string
}

// NewSecOpsReceiver starts a SecOps webhook feed that takes the API key and
// the feed secret.
func NewSecOpsReceiver(t *testing.T, apiKey, feedSecret string) *SecOpsReceiver {
	t.Helper()
	s := &SecOpsReceiver{apiKey: apiKey, feedSecret: feedSecret}
	s.s = start(t, http.HandlerFunc(s.ServeHTTP))
	return s
}

// ServeHTTP takes newline-separated JSON objects, each line one event (an
// object with event_id, the elitea format, or metadata.uid, OCSF). A bare
// array, an envelope (one object that holds a batch), a body without its
// final line feed or one over SecOpsMaxBody is refused with 400.
func (s *SecOpsReceiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, SecOpsMaxBody+1))
	if err != nil || r.Method != http.MethodPost {
		s.refuse(w, http.StatusNotFound)
		return
	}
	if !headerIs(r, HeaderSecOpsAPIKey, s.apiKey) || !headerIs(r, HeaderSecOpsFeedToken, s.feedSecret) {
		s.refuse(w, http.StatusUnauthorized)
		return
	}
	if len(body) == 0 || len(body) > SecOpsMaxBody || !bytes.HasSuffix(body, []byte("\n")) {
		s.refuse(w, http.StatusBadRequest)
		return
	}
	lines := bytes.Split(bytes.TrimSuffix(body, []byte("\n")), []byte("\n"))
	events := make([]json.RawMessage, 0, len(lines))
	for _, line := range lines {
		if !isEventObject(line) {
			s.refuse(w, http.StatusBadRequest)
			return
		}
		events = append(events, json.RawMessage(bytes.Clone(line)))
	}
	s.record(events)
	w.WriteHeader(http.StatusOK)
}

func isObject(raw []byte) bool {
	var m map[string]json.RawMessage
	return json.Unmarshal(raw, &m) == nil
}

// isEventObject reports whether raw is one JSON object that is one event:
// it has an event_id (elitea) or a metadata.uid (OCSF), and no events array
// (an envelope holds a batch, not an event).
func isEventObject(raw []byte) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	if _, batch := m["events"]; batch {
		return false
	}
	if _, ok := m["event_id"]; ok {
		return true
	}
	var meta struct {
		UID string `json:"uid"`
	}
	return json.Unmarshal(m["metadata"], &meta) == nil && meta.UID != ""
}
