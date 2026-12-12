package auditexport

// Webhook body framing and the format seam (ADR-0058 "Body framing of the
// webhook", story E4.1c, issue 2661).
//
// A webhook body is built in two steps. The format projects each event into
// the value the receiver reads (WebhookFormat.Project; the elitea format is
// the identity), and each projected value is encoded once. The framing
// then writes the encoded values into one body:
//
//   - envelope (the default, the body of before E4.1c): one object with
//     schema, batch_id and events;
//   - json_array: a bare JSON array of the events, the batch id in the
//     header X-Elitea-Batch-Id;
//   - ndjson: one event per line, each line ended by a line feed, the batch
//     id in the same header. The JSON encoder escapes a line break inside a
//     string, so an event is always one line.
//
// framing and format are independent: E4.6 (#2393) adds ocsf, a projection
// that uses the framings (ocsf in json_array is valid). A format may instead bring its own body writer,
// which replaces the framing: E4.7 (#2394) adds splunk_hec that way.
//
// The body is written once per part: every try of the part sends, and the
// HMAC authenticator signs, those exact bytes. Nothing re-marshals between
// signing and sending.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
)

// The framings E4.1c adds.
const (
	FramingJSONArray = "json_array"
	FramingNDJSON    = "ndjson"
)

// WebhookFormat is one body format of the webhook.
type WebhookFormat struct {
	// Project maps an event to the value the receiver reads. An error is a
	// permanent refusal of that event (it can never be sent in this format).
	Project func(Event) (any, error)
	// Body, when set, replaces the record's framing: the format writes its
	// own body (splunk_hec, E4.7).
	Body WebhookBodyWriter
}

// WebhookBodyWriter writes encoded events into one request body.
type WebhookBodyWriter interface {
	// ContentType is the request's Content-Type.
	ContentType() string
	// BatchIDInHeader reports whether the body has no field for the batch
	// id, so it travels in HeaderBatchID.
	BatchIDInHeader() bool
	// Size is the length of the body that n encoded events of eventBytes
	// bytes in total make, without writing it: the byte limit is checked
	// before an event joins a part.
	Size(n, eventBytes int) int
	// Write writes the body. len(result) == Size(len(encoded), sum of lens).
	Write(batchID string, encoded [][]byte) []byte
}

// webhookFormats are the formats the webhook can send. A later story adds
// its format here (and to sinkFormats and the type spec), or registers it
// with RegisterWebhookFormat when its projection lives in a package that
// imports this one (ocsf, E4.6).
var (
	webhookFormatsMu sync.RWMutex
	webhookFormats   = map[string]WebhookFormat{
		FormatElitea: {Project: func(e Event) (any, error) { return e, nil }},
	}
)

// RegisterWebhookFormat installs the projection of a format the registry
// names (sinkFormats) but whose mapper lives in a package that imports this
// one: the OCSF mapper of securitysignal/ocsf imports the envelope, so it
// cannot be imported here. elitea-main registers it before it builds the
// sinks; a sink of a format with no projection fails to build, loudly.
func RegisterWebhookFormat(name string, f WebhookFormat) error {
	if !slices.Contains(sinkFormats, name) || name == FormatElitea || name == FormatSplunkHEC {
		return fmt.Errorf("webhook format %q is not a registry format that takes a projection", name)
	}
	if f.Project == nil {
		return fmt.Errorf("webhook format %q has no projection", name)
	}
	webhookFormatsMu.Lock()
	defer webhookFormatsMu.Unlock()
	webhookFormats[name] = f
	return nil
}

// missingWebhookFormats are the registry's webhook formats with no
// projection installed: Build refuses to start with any, so a composition
// root that forgot RegisterWebhookFormat fails loudly, not with sinks that
// silently never deliver. splunk_hec needs no projection here: the sink
// builds it from its own HEC options (hec.go).
func missingWebhookFormats() []string {
	var out []string
	for _, name := range sinkTypes[SinkTypeWebhook].formats {
		if name == FormatSplunkHEC {
			continue
		}
		if _, ok := webhookFormat(name); !ok {
			out = append(out, name)
		}
	}
	return out
}

func webhookFormat(name string) (WebhookFormat, bool) {
	webhookFormatsMu.RLock()
	defer webhookFormatsMu.RUnlock()
	f, ok := webhookFormats[name]
	return f, ok
}

// webhookFramings are the framings, by name.
var webhookFramings = map[string]WebhookBodyWriter{
	FramingEnvelope:  envelopeFraming{},
	FramingJSONArray: jsonArrayFraming{},
	FramingNDJSON:    ndjsonFraming{},
}

// batchIDLength is the length of a batch id (batchKey: 16 bytes in hex).
const batchIDLength = 32

// envelopeFraming writes {"schema":...,"batch_id":...,"events":[...]}: the
// same bytes json.Marshal of webhookBody gives.
type envelopeFraming struct{}

func (envelopeFraming) ContentType() string   { return "application/json" }
func (envelopeFraming) BatchIDInHeader() bool { return false }

func envelopePrefix(batchID string) []byte {
	schema, _ := json.Marshal(SchemaVersion)
	id, _ := json.Marshal(batchID)
	var b bytes.Buffer
	b.WriteString(`{"schema":`)
	b.Write(schema)
	b.WriteString(`,"batch_id":`)
	b.Write(id)
	b.WriteString(`,"events":[`)
	return b.Bytes()
}

const envelopeSuffix = "]}"

// envelopePrefixLength is the prefix length for a batch id of batchIDLength
// hex digits (JSON escapes none of them).
var envelopePrefixLength = len(envelopePrefix(strings.Repeat("0", batchIDLength)))

func (envelopeFraming) Size(n, eventBytes int) int {
	return envelopePrefixLength + eventBytes + max(n-1, 0) + len(envelopeSuffix)
}

func (envelopeFraming) Write(batchID string, encoded [][]byte) []byte {
	var b bytes.Buffer
	b.Write(envelopePrefix(batchID))
	writeJoined(&b, encoded)
	b.WriteString(envelopeSuffix)
	return b.Bytes()
}

// jsonArrayFraming writes [e1,e2,...].
type jsonArrayFraming struct{}

func (jsonArrayFraming) ContentType() string   { return "application/json" }
func (jsonArrayFraming) BatchIDInHeader() bool { return true }
func (jsonArrayFraming) Size(n, eventBytes int) int {
	return 2 + eventBytes + max(n-1, 0)
}

func (jsonArrayFraming) Write(_ string, encoded [][]byte) []byte {
	var b bytes.Buffer
	b.WriteByte('[')
	writeJoined(&b, encoded)
	b.WriteByte(']')
	return b.Bytes()
}

// ndjsonFraming writes one event per line.
type ndjsonFraming struct{}

func (ndjsonFraming) ContentType() string   { return "application/x-ndjson" }
func (ndjsonFraming) BatchIDInHeader() bool { return true }
func (ndjsonFraming) Size(n, eventBytes int) int {
	return eventBytes + n
}

func (ndjsonFraming) Write(_ string, encoded [][]byte) []byte {
	var b bytes.Buffer
	for _, e := range encoded {
		b.Write(e)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func writeJoined(b *bytes.Buffer, encoded [][]byte) {
	for i, e := range encoded {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(e)
	}
}
