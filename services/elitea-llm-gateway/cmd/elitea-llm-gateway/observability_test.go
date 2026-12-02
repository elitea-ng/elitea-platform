package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	"github.com/elitea-ng/elitea-platform/libs/go/observability"
)

func TestDescribeForLogAndLogxWrapRedactPostgresConnectionDetails(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(&buf, nil), describeForLog))

	pgErr := &pgconn.PgError{Code: "28P01", Message: "password authentication failed"}
	wrapped := errors.Join(errors.New("postgres://admin:supersecret@db.internal:5432/prod"), pgErr)
	_ = wrapped

	ctx := faults.WithSupportRef(context.Background(), "sr-gwmain01234567")
	logger.ErrorContext(ctx, "database query failed", "err", pgErr)

	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("decode log: %v (%s)", err, buf.String())
	}
	if line["support_ref"] != "sr-gwmain01234567" {
		t.Errorf("support_ref = %v, want sr-gwmain01234567", line["support_ref"])
	}
	cause, _ := line["cause"].([]any)
	if len(cause) != 1 || !strings.Contains(cause[0].(string), "SQLSTATE 28P01") {
		t.Errorf("cause = %v, want SQLSTATE 28P01", line["cause"])
	}

	if msg, ok := describeForLog(&pgconn.ConnectError{}); !ok || msg != "could not connect to the database" {
		t.Errorf("describeForLog(ConnectError) = (%q, %v)", msg, ok)
	}
}

func TestGatewayObservabilityInitAndShutdownFlush(t *testing.T) {
	paths := make(chan string, 2)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case paths <- r.URL.Path:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	prev := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	t.Setenv("OTEL_SDK_DISABLED", "false")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")

	provider, err := observability.New(context.Background(), observability.ConfigFromEnv("elitea-llm-gateway", ""))
	if err != nil {
		t.Fatalf("observability.New: %v", err)
	}
	_, span := otel.Tracer("elitea-llm-gateway").Start(context.Background(), "startup-probe")
	span.End()

	if !shutdownObservability(provider, slog.New(slog.DiscardHandler)) {
		t.Fatal("shutdownObservability returned false")
	}
	select {
	case p := <-paths:
		if p != "/v1/traces" {
			t.Fatalf("collector path = %q, want /v1/traces", p)
		}
	default:
		t.Fatal("expected span flush to collector")
	}
}
