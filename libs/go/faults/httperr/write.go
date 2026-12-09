// Package httperr is the one HTTP error writer of the convention (FU-299):
// it logs the fault line, then answers {"error", "code", "support_ref",
// "trace_id"}. The cause, a panic value and a stack never reach the client
// (C2).
package httperr

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// SupportRefHeader carries the server-generated support reference.
const SupportRefHeader = "X-Elitea-Support-Ref"

// Body is the JSON error body.
type Body struct {
	// OK is set only for a route whose existing contract answers "ok": false
	// (KeepOKFalse); it is never sensitive.
	OK         *bool  `json:"ok,omitempty"`
	Error      string `json:"error"`
	Code       string `json:"code"`
	SupportRef string `json:"support_ref,omitempty"`
	// TraceID is the trace id (32 lower-case hex digits) of the request's
	// server span (ADR-0058 E8.20), so a reported error joins its trace.
	// Absent when the request has no valid span context, which keeps such a
	// body byte-identical to the body before the field existed. The span id
	// and baggage are never written.
	TraceID string `json:"trace_id,omitempty"`
}

// TraceID is the trace id of ctx's span, or "" when ctx holds no valid span
// context. Main's request span is the server's own: for a caller that is not
// signed in it is a new root, so a client's traceparent is reflected only
// when it was accepted as the parent (ADR-0058 E8.1).
func TraceID(ctx context.Context) string {
	spanContext := trace.SpanContextFromContext(ctx)
	if !spanContext.IsValid() {
		return ""
	}
	return spanContext.TraceID().String()
}

// Option adjusts one answer.
type Option func(*Body)

// KeepOKFalse keeps a route's existing "ok": false field.
func KeepOKFalse() Option {
	return func(body *Body) {
		ok := false
		body.OK = &ok
	}
}

// Write logs err once (ERROR for 5xx other than 503, WARN otherwise) and answers status
// with the code's sentence, the code, the support reference and the trace id
// of the request's span. r may be nil, for a caller with no request; the
// answer then has neither.
func Write(w http.ResponseWriter, r *http.Request, logger *slog.Logger, status int, err *faults.Error, options ...Option) {
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	// A 503 is a dependency that heals on its own: WARN. Any other 5xx is an
	// ERROR.
	level := slog.LevelWarn
	if status >= 500 && status != http.StatusServiceUnavailable {
		level = slog.LevelError
	}
	ref := faults.SupportRef(ctx)
	faults.Log(ctx, logger, level, err)
	header := w.Header()
	if ref != "" {
		header.Set(SupportRefHeader, ref)
	}
	header.Set("Content-Type", "application/json")
	header.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	body := Body{Error: err.Code().Sentence(), Code: err.Code().String(), SupportRef: ref}
	// The trace id goes only beside a support reference (client contract
	// 1.102): a body a client cannot quote has nothing to join it to.
	if ref != "" {
		body.TraceID = TraceID(ctx)
	}
	for _, option := range options {
		option(&body)
	}
	_ = json.NewEncoder(w).Encode(body)
}
