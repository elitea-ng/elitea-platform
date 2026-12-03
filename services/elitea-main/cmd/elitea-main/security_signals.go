package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// installSecuritySignals installs the producers that derive security
// signals from security audit appends (ADR-0059 R1.6: role, membership and
// global provider route changes from admin.access.changed; R2.4: the
// break-glass signals from admin.elevation, the refused sealed sign-in and
// the approval switch) and the review-overdue hook of the elevation
// reconciler (R2.4: the daily raise of an overdue review, which has no audit
// event). It runs once, at the start of main, for the server and every
// operator command.
//
// The deployment key source arrives with ADR-0058 E0.14a (#2560). Until
// then the ingester has none, so every derived signal is refused before any
// write and counted on elitea.security_signal.ingest with the reason
// digest_key: the admin change and its audit event are unaffected. It
// returns the function that removes the producers (tests).
//
// The rule evaluator (ADR-0058 E1.14a) is the ingester's rule counter hook:
// every raw signal is counted for the registered rules before coalescing,
// on the same clock as the coalescing windows. A rule set that does not fit
// the registry is a release bug and stops the start.
func installSecuritySignals() (uninstall func()) {
	logger := slog.New(currentDefaultHandler{})
	now := time.Now
	evaluator, err := rules.New(rules.Config{Now: now, Logger: logger})
	if err != nil {
		panic(fmt.Sprintf("security signal rules: %v", err))
	}
	ingester := securitysignal.NewIngester(securitysignal.IngesterConfig{
		Logger: logger, Counters: evaluator, Now: now,
	})
	uninstallAudit := securitysignal.InstallAuditSignals(ingester)
	uninstallHook := adminaccess.InstallReviewOverdueHook(reviewOverdueSignals(ingester))
	signalIngester.Store(ingester)
	return func() {
		signalIngester.Store(nil)
		uninstallHook()
		uninstallAudit()
	}
}

// signalIngester is the ingester installSecuritySignals built: the server's
// window sweeper (signal_window_sweeper.go) writes its summaries through it.
var signalIngester atomic.Pointer[securitysignal.Ingester]

// reviewOverdueSignals is the review-overdue hook that ingests the signal of
// one daily raise through ingester.
func reviewOverdueSignals(ingester *securitysignal.Ingester) adminaccess.ReviewOverdueHook {
	return func(ctx context.Context, tx pgx.Tx, raise adminaccess.ReviewOverdueRaise) error {
		return ingester.IngestReviewOverdue(ctx, tx, securitysignal.ReviewOverdue{
			ElevationID: raise.ElevationID, UserID: raise.UserID, Level: raise.Level, Path: raise.Path, At: raise.At,
		})
	}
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
