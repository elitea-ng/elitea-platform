package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"sync"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// maxBody bounds one export request (the collector's default is 20 MiB).
const maxBody = 20 << 20

// idFields are the bytes fields the collector writes in hex; every other
// bytes field (an attribute's bytesValue) stays base64, as pdata writes it.
var idFields = map[string]bool{"traceId": true, "spanId": true, "parentSpanId": true}

type handler struct {
	mu   sync.Mutex
	sink io.Writer // nil: record nothing
}

func newHandler(sink io.Writer) http.Handler {
	h := &handler{sink: sink}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /v1/traces", h.traces)
	mux.HandleFunc("POST /v1/metrics", drop)
	mux.HandleFunc("POST /v1/logs", drop)
	return mux
}

// drop discards a metrics or logs export of any content type or encoding and
// answers an empty response, as the stand-in it replaced did: those exports
// are never recorded, so nothing about them is checked.
func drop(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, maxBody))
	ok(w)
}

// refuse answers a body error: 413 for a body over maxBody (plain or
// gzip, the same message), 400 otherwise.
func refuse(w http.ResponseWriter, err error) {
	if errors.Is(err, errTooLarge) {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, err.Error(), http.StatusBadRequest)
}

// errTooLarge is a body over maxBody, plain or gzip.
var errTooLarge = fmt.Errorf("body over %d bytes", maxBody)

func (h *handler) traces(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		refuse(w, err)
		return
	}
	if h.sink != nil {
		line, err := collectorLine(body)
		if err != nil {
			log.Printf("refused a trace export: %v", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if line != nil {
			h.mu.Lock()
			_, err = h.sink.Write(append(line, '\n'))
			h.mu.Unlock()
			if err != nil {
				log.Printf("cannot write the spans file: %v", err)
				http.Error(w, "cannot record the export", http.StatusInternalServerError)
				return
			}
		}
	}
	ok(w)
}

// ok answers an empty Export*ServiceResponse (an empty protobuf message).
func ok(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusOK)
}

// readBody reads a protobuf export body, gunzipping it when it is gzip.
func readBody(r *http.Request) ([]byte, error) {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || mt != "application/x-protobuf" {
			return nil, fmt.Errorf("content type %q is not application/x-protobuf", ct)
		}
	}
	var src io.Reader = http.MaxBytesReader(nil, r.Body, maxBody)
	switch enc := r.Header.Get("Content-Encoding"); enc {
	case "", "identity":
	case "gzip":
		zr, err := gzip.NewReader(src)
		if err != nil {
			return nil, fmt.Errorf("gzip body: %w", err)
		}
		defer func() { _ = zr.Close() }()
		src = io.LimitReader(zr, maxBody+1)
	default:
		return nil, fmt.Errorf("content encoding %q is not supported", enc)
	}
	body, err := io.ReadAll(src)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, errTooLarge
		}
		return nil, fmt.Errorf("read body: %w", err)
	}
	if len(body) > maxBody {
		return nil, errTooLarge
	}
	return body, nil
}

// collectorLine answers the line the collector's file exporter writes for one
// ExportTraceServiceRequest body: its TracesData (the same message on the
// wire, field 1 resource_spans) as pdata JSON. A request with no span
// answers nil: the collector writes nothing for it either.
func collectorLine(body []byte) ([]byte, error) {
	var td tracepb.TracesData
	if err := proto.Unmarshal(body, &td); err != nil {
		return nil, fmt.Errorf("not an OTLP trace export: %w", err)
	}
	spans := 0
	for _, rs := range td.GetResourceSpans() {
		for _, ss := range rs.GetScopeSpans() {
			spans += len(ss.GetSpans())
		}
	}
	if spans == 0 {
		return nil, nil
	}
	raw, err := protojson.MarshalOptions{UseEnumNumbers: true}.Marshal(&td)
	if err != nil {
		return nil, fmt.Errorf("marshal: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("re-read: %w", err)
	}
	if err := hexIDs(doc); err != nil {
		return nil, err
	}
	return json.Marshal(doc)
}

// hexIDs rewrites every trace and span id (base64 in protojson) as hex.
func hexIDs(v any) error {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if s, isString := child.(string); isString && idFields[k] {
				b, err := base64.StdEncoding.DecodeString(s)
				if err != nil {
					return fmt.Errorf("%s is not base64: %w", k, err)
				}
				t[k] = hex.EncodeToString(b)
				continue
			}
			if err := hexIDs(child); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range t {
			if err := hexIDs(child); err != nil {
				return err
			}
		}
	}
	return nil
}
