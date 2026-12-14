package main

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	v2security "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
)

// startSignalNotificationDispatcher starts the delivery engine of the
// security signal notification routes (ADR-0058 decision 9, E5.6b #2671)
// in this replica: every five seconds it reads the committed ledger rows
// past its high-water mark and writes the bell notifications of the
// matching routes, with the rate cap, and sends the immediate e-mail of a
// route that lists the email channel through the composer (E5.6c #2672). Every replica runs one; a
// transaction advisory lock lets one work at a time, and the delivery
// rows make a repeat send nothing. The dispatcher is returned for the
// operator's run-now route. The returned stop cancels the loop and waits
// for it; the caller defers it after the pool's Close, like the window
// sweeper.
func startSignalNotificationDispatcher(ctx context.Context, pool *pgxpool.Pool, mail notify.Mailer, logger *slog.Logger) (*notify.Dispatcher, func(), error) {
	if pool == nil {
		logger.Warn("security signal notification dispatcher not started: no database")
		return nil, func() {}, nil
	}
	// The recipient scope (notify/scope.go): a recipient without the
	// central view gets a project's signal only while they hold
	// security.signals.project.view there, resolved by the resolver the
	// router's project gate uses.
	dispatcher, err := notify.NewDispatcher(notify.DispatcherConfig{
		DB: pool, Logger: logger, Mailer: mail,
		ProjectViews: notify.ResolverProjectViews{Resolver: legacyrbac.NewPostgresResolver(pool)},
	})
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		dispatcher.Run(ctx)
	}()
	return dispatcher, func() {
		cancel()
		<-done
	}, nil
}

// notificationRunner keeps a nil dispatcher a nil interface, so the run-now
// route answers 503 rather than call a nil pointer.
func notificationRunner(d *notify.Dispatcher) v2security.NotificationRunner {
	if d == nil {
		return nil
	}
	return d
}
