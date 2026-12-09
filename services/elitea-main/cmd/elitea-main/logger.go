package main

import (
	"io"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
)

// newLogger is the process logger: the shared handler (FU-299). err keeps
// today's string; typed faults add code, action and cause; every line in a
// request carries its server-generated support_ref, and a line inside a span
// its trace_id and span_id (ADR-0058 E8.12). The level stays Info, as before.
func newLogger(w io.Writer) *slog.Logger {
	return logx.New(w, logx.Options{Describe: describeForLog})
}
