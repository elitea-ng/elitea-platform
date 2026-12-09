// Package logx is the services' shared slog handler (FU-299). It wraps the
// JSON handler each service already used and, without any call site
// changing:
//
//   - keeps "err" (or "error") as today's string, and adds the cause chain
//     made safe by type as "cause", and for a typed fault its "code",
//     "action" and bounded "stack" (Q4: existing queries on err keep working);
//   - adds the context's server-generated "support_ref" to every line;
//   - adds the OpenTelemetry "trace_id" (32 hex) and "span_id" (16 hex) of
//     the context's span when that span context is valid (ADR-0058 E8.12),
//     so a line joins its trace. A line with no valid span has neither key.
//
// support_ref, trace_id and span_id stay top-level keys on a logger with an
// open group (logger.WithGroup("req")) too, so a query on trace_id finds
// every line.
package logx

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"

	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// Options configure the handler.
type Options struct {
	// Level is the service's existing level setting; nil means Info.
	Level slog.Leveler
	// Describe renders errors of known types safely (for example a
	// PostgreSQL error as SQLSTATE and message, without the DSN).
	Describe faults.Describer
}

// New returns a logger writing JSON lines to w through the handler.
func New(w io.Writer, opts Options) *slog.Logger {
	return slog.New(NewHandler(w, opts))
}

// NewHandler returns the handler.
func NewHandler(w io.Writer, opts Options) slog.Handler {
	next := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: opts.Level})
	return &handler{next: next, root: next, describe: opts.Describe}
}

// Wrap adds the fault rendering and support_ref to an existing handler.
func Wrap(next slog.Handler, describe faults.Describer) slog.Handler {
	return &handler{next: next, root: next, describe: describe}
}

// LevelFromEnv reads the first of names that is set (debug, info, warn,
// error, case-insensitive) and falls back to Info, so a service that had
// no level variable keeps Info and one that had a variable keeps it.
func LevelFromEnv(lookup func(string) (string, bool), names ...string) slog.Level {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	for _, name := range names {
		value, ok := lookup(name)
		if !ok || strings.TrimSpace(value) == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "debug":
			return slog.LevelDebug
		case "warn", "warning":
			return slog.LevelWarn
		case "error":
			return slog.LevelError
		default:
			return slog.LevelInfo
		}
	}
	return slog.LevelInfo
}

type handler struct {
	// next is the wrapped handler with every WithAttrs and WithGroup applied.
	next slog.Handler
	// root is the wrapped handler before the first WithGroup, and grouped
	// the calls after it in order. With a group open, a record's attributes
	// land inside it, so Handle puts the request-scoped keys on root and
	// replays grouped to keep them top-level.
	root     slog.Handler
	grouped  []groupStep
	describe faults.Describer
}

// groupStep is one WithGroup (group set) or WithAttrs (attrs set) call made
// after the first WithGroup.
type groupStep struct {
	group string
	attrs []slog.Attr
}

func (h *handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	next := h.next.WithAttrs(attrs)
	if len(h.grouped) == 0 {
		return &handler{next: next, root: next, describe: h.describe}
	}
	return &handler{next: next, root: h.root, grouped: appendStep(h.grouped, groupStep{attrs: attrs}), describe: h.describe}
}

func (h *handler) WithGroup(name string) slog.Handler {
	// slog: a group with an empty name is no group.
	if name == "" {
		return h
	}
	return &handler{next: h.next.WithGroup(name), root: h.root, grouped: appendStep(h.grouped, groupStep{group: name}), describe: h.describe}
}

// appendStep copies steps before appending, so two loggers derived from one
// never share a backing array.
func appendStep(steps []groupStep, step groupStep) []groupStep {
	return append(steps[:len(steps):len(steps)], step)
}

func (h *handler) Handle(ctx context.Context, record slog.Record) error {
	out := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
	hasSupportRef, hasCode, hasTraceID := false, false, false
	record.Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case "support_ref":
			hasSupportRef = true
		case "code":
			hasCode = true
		case "trace_id":
			hasTraceID = true
		}
		return true
	})
	record.Attrs(func(attr slog.Attr) bool {
		err, isErr := errorValue(attr)
		if !isErr {
			out.AddAttrs(attr)
			return true
		}
		out.AddAttrs(slog.String(attr.Key, err.Error()))
		var fault *faults.Error
		if errors.As(err, &fault) && !hasCode {
			out.AddAttrs(slog.String("code", fault.Code().String()), slog.String("action", fault.Code().Action()))
			if stack := fault.Stack(); stack != "" {
				out.AddAttrs(slog.String("stack", stack))
			}
		}
		if chain := faults.CauseChain(err, h.describe); len(chain) > 1 || (len(chain) == 1 && chain[0] != err.Error()) {
			out.AddAttrs(slog.Any("cause", chain))
		}
		return true
	})
	if len(h.grouped) > 0 {
		return h.handleGrouped(ctx, out)
	}
	if !hasSupportRef {
		if ref := faults.SupportRef(ctx); ref != "" {
			out.AddAttrs(slog.String("support_ref", ref))
		}
	}
	if !hasTraceID {
		addTraceIDs(ctx, &out)
	}
	return h.next.Handle(ctx, out)
}

// handleGrouped writes out through a logger with an open group: the
// request-scoped keys go on root, outside every group, and the groups and
// attributes after it are replayed, so they stay top-level. A key of the same
// name the caller put inside a group stays there; it is not the request's.
func (h *handler) handleGrouped(ctx context.Context, out slog.Record) error {
	scoped := make([]slog.Attr, 0, 3)
	if ref := faults.SupportRef(ctx); ref != "" {
		scoped = append(scoped, slog.String("support_ref", ref))
	}
	if spanContext := trace.SpanContextFromContext(ctx); spanContext.IsValid() {
		scoped = append(scoped,
			slog.String("trace_id", spanContext.TraceID().String()),
			slog.String("span_id", spanContext.SpanID().String()),
		)
	}
	if len(scoped) == 0 {
		return h.next.Handle(ctx, out)
	}
	target := h.root.WithAttrs(scoped)
	for _, step := range h.grouped {
		if step.group != "" {
			target = target.WithGroup(step.group)
		} else {
			target = target.WithAttrs(step.attrs)
		}
	}
	return target.Handle(ctx, out)
}

// addTraceIDs adds trace_id and span_id when ctx holds a valid span
// context, and nothing otherwise. SpanContextFromContext does not allocate,
// so a line with no span costs one context lookup.
func addTraceIDs(ctx context.Context, out *slog.Record) {
	spanContext := trace.SpanContextFromContext(ctx)
	if !spanContext.IsValid() {
		return
	}
	out.AddAttrs(
		slog.String("trace_id", spanContext.TraceID().String()),
		slog.String("span_id", spanContext.SpanID().String()),
	)
}

func errorValue(attr slog.Attr) (error, bool) {
	if attr.Key != "err" && attr.Key != "error" {
		return nil, false
	}
	value := attr.Value.Resolve()
	if value.Kind() != slog.KindAny {
		return nil, false
	}
	err, ok := value.Any().(error)
	return err, ok && err != nil
}
