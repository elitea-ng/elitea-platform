package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

// A logger derived before slog.SetDefault writes through the default that is
// set later, with its attributes and groups.
func TestCurrentDefaultHandlerFollowsALaterDefault(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })

	derived := slog.New(currentDefaultHandler{}).With("component", "securitysignal").WithGroup("signal")
	var out bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})))
	derived.Log(context.Background(), slog.LevelWarn, "dropped", "type", "access.admin_role_changed")

	got := out.String()
	for _, want := range []string{`"component":"securitysignal"`, `"signal":{"type":"access.admin_role_changed"}`, `"msg":"dropped"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("record %s does not hold %s", got, want)
		}
	}
}
