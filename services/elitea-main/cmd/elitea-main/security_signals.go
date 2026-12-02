package main

import (
	"context"
	"log/slog"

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
type currentDefaultHandler struct{}

func (currentDefaultHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return slog.Default().Handler().Enabled(ctx, level)
}

func (currentDefaultHandler) Handle(ctx context.Context, record slog.Record) error {
	return slog.Default().Handler().Handle(ctx, record)
}

func (currentDefaultHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return slog.Default().Handler().WithAttrs(attrs)
}

func (currentDefaultHandler) WithGroup(name string) slog.Handler {
	return slog.Default().Handler().WithGroup(name)
}
