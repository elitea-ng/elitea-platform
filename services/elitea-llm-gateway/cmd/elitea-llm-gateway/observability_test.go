package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	"github.com/elitea-ng/elitea-platform/libs/go/observability"
)

func TestDescribeForLogAndLogxWrapRedactPostgresConnectionDetails(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(logx.Wrap(newPostgresRedactingHandler(slog.NewJSONHandler(&buf, nil)), describeForLog))

	pgErr := &pgconn.PgError{Code: "28P01", Message: "password authentication failed"}
	wrapped := errors.Join(errors.New("postgres://admin:supersecret@db.internal:5432/prod"), pgErr)

	ctx := faults.WithSupportRef(context.Background(), "sr-gwmain01234567")
	logger.ErrorContext(ctx, "database query failed", "err", wrapped)

	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("decode log: %v (%s)", err, buf.String())
	}
	if line["support_ref"] != "sr-gwmain01234567" {
		t.Errorf("support_ref = %v, want sr-gwmain01234567", line["support_ref"])
	}
	for _, forbidden := range []string{"supersecret", "admin", "db.internal", "5432", "/prod"} {
		if strings.Contains(buf.String(), forbidden) {
			t.Fatalf("joined pg error leaked %q in log: %s", forbidden, buf.String())
		}
	}
	errStr, _ := line["err"].(string)
	if !strings.Contains(errStr, "[redacted-db-dsn]") || !strings.Contains(errStr, "password authentication failed") {
		t.Errorf("err = %q, want redacted DSN + safe PgError message", errStr)
	}
	cause, _ := line["cause"].([]any)
	if len(cause) == 0 || !strings.Contains(cause[len(cause)-1].(string), "SQLSTATE 28P01") {
		t.Errorf("cause = %v, want SQLSTATE 28P01", line["cause"])
	}

	// Drive a real *pgconn.ConnectError against an immediately-closed ephemeral
	// localhost socket so both top-level "err" and "cause" are exercised.
	buf.Reset()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := lis.Addr().String()
	_ = lis.Close()
	dialCtx, dialCancel := context.WithTimeout(context.Background(), time.Second)
	defer dialCancel()
	_, connErr := pgconn.Connect(dialCtx, "postgres://admin:supersecret@"+addr+"/prod")
	if connErr == nil {
		t.Fatal("expected pgconn.Connect to fail against closed port")
	}

	logger.ErrorContext(ctx, "database connect failed", "err", connErr)
	var connectLine map[string]any
	if err := json.Unmarshal(buf.Bytes(), &connectLine); err != nil {
		t.Fatalf("decode connect log: %v (%s)", err, buf.String())
	}
	for _, forbidden := range []string{"supersecret", "admin", "user=admin", "database=prod", "/prod", "127.0.0.1"} {
		if strings.Contains(buf.String(), forbidden) {
			t.Fatalf("ConnectError leaked %q in log: %s", forbidden, buf.String())
		}
	}
	connectCause, _ := connectLine["cause"].([]any)
	if len(connectCause) == 0 || connectCause[0] != "could not connect to the database" {
		t.Errorf("connect cause = %v, want first entry 'could not connect to the database'", connectLine["cause"])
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
