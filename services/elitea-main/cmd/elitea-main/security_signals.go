package main

import (
	"context"
	"log/slog"
	"slices"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// installSecuritySignals installs the producers that derive security
// signals from security audit appends (ADR-0059 R1.6: role, membership and
// global provider route changes from admin.access.changed). It runs once,
// at the start of main, for the server and every operator command.
//
// The deployment key source arrives with ADR-0058 E0.14a (#2560). Until
// then the ingester has none, so every derived signal is refused before any
// write and counted on elitea.security_signal.ingest with the reason
// digest_key: the admin change and its audit event are unaffected. It
// returns the function that removes the producer (tests).
func installSecuritySignals() (uninstall func()) {
	return securitysignal.InstallAdminAccessSignals(securitysignal.NewIngester(securitysignal.IngesterConfig{
		Logger: slog.New(currentDefaultHandler{}),
	}))
}

// currentDefaultHandler writes through the process's default logger as it
// is at each record: the server replaces the default after this install.
// Attributes and groups added with With and WithGroup are kept as steps and
// applied to the current default handler at every record, so a logger
// derived before slog.SetDefault still follows it.
type currentDefaultHandler struct {
	steps []func(slog.Handler) slog.Handler
}

func (h currentDefaultHandler) resolve() slog.Handler {
	handler := slog.Default().Handler()
	for _, step := range h.steps {
		handler = step(handler)
	}
	return handler
}

func (h currentDefaultHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return slog.Default().Handler().Enabled(ctx, level)
}

func (h currentDefaultHandler) Handle(ctx context.Context, record slog.Record) error {
	return h.resolve().Handle(ctx, record)
}

func (h currentDefaultHandler) with(step func(slog.Handler) slog.Handler) currentDefaultHandler {
	return currentDefaultHandler{steps: append(slices.Clip(h.steps), step)}
}

func (h currentDefaultHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	attrs = slices.Clone(attrs)
	return h.with(func(handler slog.Handler) slog.Handler { return handler.WithAttrs(attrs) })
}

func (h currentDefaultHandler) WithGroup(name string) slog.Handler {
	return h.with(func(handler slog.Handler) slog.Handler { return handler.WithGroup(name) })
}
