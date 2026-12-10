// Command e2e-span-recorder is the CI trace recorder of the NATIVE E2E legs
// (ADR-0058 E8.21b, issue 3412). CI ONLY: never in a compose stack, an image
// or the chart.
//
// On the compose legs the recorder is the stack's OpenTelemetry collector
// with a file exporter (deploy/otel-collector-recorder.yaml): every span it
// receives is written as OTLP JSON, one export request per line. The native
// legs (ci-web-e2e-native.yml) run no collector image, so this program stands
// in on the collector's address (deploy/native/standalone-full.mjs) and
// writes the SAME file format, so apps/elitea-web/e2e/observability/
// chat-trace.spec.ts and scripts/ci/assert-chat-trace.mjs read either.
//
// It speaks OTLP/HTTP with protobuf bodies (every exporter of the stack is
// OTLP/HTTP protobuf), gzip-compressed or not:
//
//	POST /v1/traces    one line per request, appended to -out
//	POST /v1/metrics   accepted and dropped (as the collector's debug exporter only prints them)
//	POST /v1/logs      accepted and dropped
//	GET  /healthz      200 once the listener is up
//
// Each answer is an empty Export*ServiceResponse. A body that is not a valid
// OTLP request is refused 400, so a broken exporter shows in its own log.
//
// The line format is the collector file exporter's (pdata JSON): lowerCamel
// field names, trace and span ids in hex, enums as numbers, 64-bit integers
// as strings, unset fields left out. testdata/collector.jsonl is a line the
// collector (0.114.0, the stack's) wrote for the request the test builds;
// recorder_test.go holds this program to it.
//
// Flags:
//
//	-listen ADDR   the listen address (default 127.0.0.1:4318)
//	-out FILE      the file to append to; empty: record nothing (accept and drop)
//
// A file that cannot be opened, or an address that cannot be bound, stops the
// program at once with a message naming it, so the native supervisor reports
// the service as exited instead of the journey finding no spans much later.
//
// Standard library and the OTLP protobuf types only.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"time"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:4318", "listen address")
	out := flag.String("out", "", "file to append one OTLP JSON line per trace export to; empty records nothing")
	flag.Parse()
	if err := run(*listen, *out); err != nil {
		fmt.Fprintf(os.Stderr, "e2e-span-recorder: %v\n", err)
		os.Exit(1)
	}
}

func run(listen, out string) error {
	// An io.Writer, not an *os.File: a nil *os.File in the interface would
	// read as a sink.
	var sink io.Writer
	if out != "" {
		f, err := os.OpenFile(out, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
		if err != nil {
			return fmt.Errorf("cannot open the spans file: %w", err)
		}
		defer func() { _ = f.Close() }()
		sink = f
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("cannot listen on %s: %w", listen, err)
	}
	if sink != nil {
		log.Printf("recording trace exports on %s to %s", ln.Addr(), out)
	} else {
		log.Printf("accepting exports on %s; recording nothing (no -out)", ln.Addr())
	}
	srv := &http.Server{
		Handler:           newHandler(sink),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
	}
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}
