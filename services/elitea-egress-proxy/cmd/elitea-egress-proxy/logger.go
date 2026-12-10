package main

import (
	"io"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
)

// newLogger is the process logger: the shared handler (FU-299) over the same
// JSON lines and level as before, plus the cause chain, typed-fault fields,
// support_ref, and the trace_id and span_id of a line inside a span (ADR-0058
// E8.12).
func newLogger(w io.Writer, level slog.Leveler) *slog.Logger {
	return slog.New(logx.Wrap(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level}), nil))
}
