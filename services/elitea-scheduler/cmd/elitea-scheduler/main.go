package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	metricnoop "go.opentelemetry.io/otel/metric/noop"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/servermetrics"
	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/auditretention"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/authstateretention"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/budgetwriteback"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/config"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/deadletterretention"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/health"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/maintenance"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/nativeauthretention"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/pricesync"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/processedevents"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/retentionpolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/securityauditretention"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/securitysignalretention"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/syncretention"
)

// The shutdown budget, inside terminationGracePeriodSeconds (30 in the chart
// and 30 in compose): the write-back consumer finishes the group it is applying
// (at most budgetwriteback's 20 s apply timeout plus the ack), then NATS closes,
// then the health port.
const (
	writeBackStopTimeout  = 22 * time.Second
	healthShutdownTimeout = 3 * time.Second
)

func main() {
	logger := newLogger(os.Stdout)
	slog.SetDefault(logger)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	cfg := config.FromEnv()

	// Observability (issue #250): same collector elitea-main's tracing ingest
	// routes and the OTEL_EXPORTER_OTLP_ENDPOINT-configured collector service
	// receive. Disabled deployments (OTEL_SDK_DISABLED=true) get a no-op
	// provider with zero behavior change.
	obsProvider, err := observability.New(ctx, observability.ConfigFromEnv("elitea-scheduler", ""))
	if err != nil {
		slog.Error("failed to initialize observability", "err", err)
		os.Exit(1)
	}
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		if err := obsProvider.Shutdown(shutdownCtx); err != nil {
			slog.Error("failed to shut down observability", "err", err)
		}
	}()

	// Database
	poolConfig, err := databasePoolConfig(cfg.DatabaseURL, os.LookupEnv)
	if err != nil {
		slog.Error("failed to configure db pool", "err", err)
		os.Exit(1)
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		slog.Error("failed to create db pool", "err", err)
		os.Exit(1)
	}
	defer pool.Close()
	// ADR-0058 E8.23: the pool's statistics on the health port's /metrics,
	// under pool="scheduler"; stopped before the pool closes.
	defer registerPoolMetrics(obsProvider, pool)()

	if err := pool.Ping(ctx); err != nil {
		slog.Error("database unreachable", "err", err)
		os.Exit(1)
	}

	// The maintenance switch the retention sweepers share. The legacy
	// centry.schedule → `elitea_rpc` Redis dispatcher that used to live here
	// was deleted: nothing in the Go stack consumed that channel (issue #305),
	// and with it went this daemon's only use of Redis.
	maintenanceSwitch := maintenance.New(pool)

	// The operator registry (#1369): every worker below runs through it, so an
	// administrator can switch one off or change its schedule without a restart.
	routineStore := routines.NewStore(pool)

	// Health server
	writeBackStatus := budgetwriteback.NewStatus()
	// budget_writeback_detached_seconds on /metrics, behind the alert that
	// tells an operator the drain has been detached for more than 5 minutes.
	writeBackStatus.ExportMetrics()
	mux := newHealthMux(health.New(pool), writeBackStatus, obsProvider)

	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		// otelhttp traces the requests; the server series are newHealthMux's
		// own bounded ones (ADR-0058 E8.8). otelhttp's metrics would label
		// each request with the Host header the client sent, so they are
		// recorded nowhere.
		Handler:     otelhttp.NewHandler(mux, "elitea-scheduler", otelhttp.WithMeterProvider(metricnoop.NewMeterProvider())),
		ReadTimeout: 5 * time.Second,
	}

	go func() {
		slog.Info("starting health server", "addr", cfg.HTTPAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("health server error", "err", err)
		}
	}()

	// Price-catalog sync worker (design §8.8): refreshes gateway.gateway_models
	// from ordered PriceSources on a ~24h cadence, off the /llm hot path.
	if cfg.PriceSyncEnabled {
		var sources []pricesync.PriceSource
		if cfg.PriceSyncLiteLLM {
			litellm := pricesync.NewLiteLLMSource(cfg.PriceSyncURL, nil)
			litellm.MaxBytes = cfg.PriceSyncMaxBytes
			sources = append(sources, litellm)
		}
		if cfg.PriceSyncSeed {
			sources = append(sources, pricesync.NewSeedSource())
		}
		if len(sources) == 0 {
			slog.Warn("price-sync enabled but no sources configured; skipping worker")
		} else {
			syncer := pricesync.NewSyncer(pricesync.NewPoolDB(pool), sources, logger)
			worker := pricesync.NewWorker(syncer, cfg.PriceSyncInterval, logger)
			slog.Info("starting price-sync worker", "interval", cfg.PriceSyncInterval, "sources", len(sources))
			go runRoutine(ctx, routineStore, logger, "scheduler.price_sync",
				"Refreshes the model price catalogue from the configured sources.",
				cfg.PriceSyncInterval, time.Minute, worker.Pass)
		}
	}

	// Audit-event retention sweep (issue #619): bounded batched DELETEs that
	// keep centry.audit_events from growing for the life of the deployment.
	//
	// Every outcome of the construction is stated in the log, and that is the
	// point of the shape below. A sweeper that failed to start silently would
	// leave the table unbounded and look exactly like one that is running with
	// nothing to remove.
	//
	// maintenanceSwitch.Active is the SAME gate the sync sweep consults, not
	// a second reading of the switch — see internal/maintenance.
	//
	// The window follows the administrator's retention policy for
	// `admin_audit` (ADR-0042 decision 4, elitea-main shared 0195) once it is
	// saved; until then AUDIT_RETENTION_DAYS applies, exactly as before. With
	// a policy reader the sweeper always starts: AUDIT_RETENTION_DAYS<=0 then
	// deletes nothing until a policy sets a maximum.
	auditSweeper, auditErr := auditretention.NewWithPolicy(pool, maintenanceSwitch.Active, auditretention.Config{
		RetentionDays:     cfg.AuditRetentionDays,
		Interval:          cfg.AuditRetentionInterval,
		BatchSize:         cfg.AuditRetentionBatchSize,
		MaxBatchesPerPass: cfg.AuditRetentionMaxBatches,
		ExportGrace:       cfg.AuditRetentionExportGrace,
	}, retentionpolicy.NewReader(pool, retentionpolicy.ClassAdminAudit), logger)
	switch {
	case errors.Is(auditErr, auditretention.ErrDisabled):
		slog.Warn("audit retention sweep is OFF (AUDIT_RETENTION_DAYS<=0); "+
			"centry.audit_events grows without bound on this deployment",
			"audit_retention_days", cfg.AuditRetentionDays)
	case auditErr != nil:
		// A refused window is a configuration mistake, not a reason to take the
		// whole daemon down: price sync, budget write-back and the other
		// sweepers are unrelated to it and an operator needs them running
		// while they correct the value.
		slog.Error("audit retention sweep did not start; centry.audit_events grows without bound",
			"err", auditErr, "audit_retention_days", cfg.AuditRetentionDays)
	default:
		slog.Info("starting audit retention sweeper",
			"window_days", cfg.AuditRetentionDays, "interval", cfg.AuditRetentionInterval,
			"export_grace", cfg.AuditRetentionExportGrace.String())
		go runRoutine(ctx, routineStore, logger, "scheduler.audit_retention",
			"Deletes audit events older than the retention window.",
			cfg.AuditRetentionInterval, time.Minute, auditSweeper.Pass)
	}

	// Security audit outbox retention (elitea-main shared 0183, #1114):
	// deletes only outbox rows that are exported, older than the window and
	// present in the append-only durable store. Default: no deletion
	// (SECURITY_AUDIT_OUTBOX_RETENTION_DAYS unset or 0, and no saved
	// `security_audit` retention policy, ADR-0042 decision 4).
	if secAuditCfg, secAuditErr := securityauditretention.ConfigFromEnv(os.LookupEnv); secAuditErr != nil {
		slog.Error("security audit outbox retention did not start", "err", secAuditErr)
	} else if secAuditSweeper, secAuditErr := securityauditretention.NewWithPolicy(
		pool, maintenanceSwitch.Active, secAuditCfg,
		retentionpolicy.NewReader(pool, retentionpolicy.ClassSecurityAudit), logger,
	); errors.Is(secAuditErr, securityauditretention.ErrDisabled) {
		slog.Info("security audit outbox retention is off; exported outbox rows are kept")
	} else if secAuditErr != nil {
		slog.Error("security audit outbox retention did not start", "err", secAuditErr)
	} else {
		go runRoutine(ctx, routineStore, logger, "scheduler.security_audit_outbox_retention",
			"Deletes exported security audit outbox rows older than the retention window.",
			secAuditSweeper.Interval(), time.Minute, secAuditSweeper.Pass)
	}

	// Security signal ledger retention (ADR-0058 decision 7, E0.7a2, issue
	// 2631): deletes whole closed epochs of elitea_runtime.security_signals
	// whose newest row is older than the security_signal maximum. The
	// platform row applies whether or not an administrator saved it (seeded
	// 400 days); keep forever deletes nothing. The ledger's DELETE trigger
	// admits only such rows. Gated on maintenance like the audit sweeps.
	// An enabled export sink behind an expired epoch holds it for the
	// export grace (AUDIT_RETENTION_EXPORT_GRACE, the same value as the
	// audit sweep's), then the loss is recorded (ADR-0058 E4.9).
	if signalSweeper, signalErr := securitysignalretention.New(
		pool, maintenanceSwitch.Active,
		retentionpolicy.NewPlatformReader(pool, retentionpolicy.ClassSecuritySignal),
		securitysignalretention.Config{ExportGrace: cfg.AuditRetentionExportGrace}, logger,
	); signalErr != nil {
		slog.Error("security signal retention did not start; the signal ledger keeps every epoch", "err", signalErr)
	} else {
		go runRoutine(ctx, routineStore, logger, "scheduler.security_signal_retention",
			"Deletes closed security signal epochs whose newest signal is older than the retention maximum.",
			signalSweeper.Interval(), time.Minute, signalSweeper.Pass)
	}

	// Export dead-letter retention (ADR-0058 decision 7, issue 2483): a dead
	// letter follows the retention of its source data class
	// (elitea_runtime.audit_export_dead_letter_classes, elitea-main shared
	// 0310), each class's window resolved as its own sweeper resolves it, so
	// the two audit classes fall back to the same deployment values. Gated
	// on maintenance like the audit sweeps. An invalid security audit
	// outbox setting (reported above) keeps its dead letters forever.
	secAuditDays := 0
	if secAuditCfg, secAuditErr := securityauditretention.ConfigFromEnv(os.LookupEnv); secAuditErr == nil {
		secAuditDays = secAuditCfg.RetentionDays
	}
	if deadLetterSweeper, deadLetterErr := deadletterretention.New(pool, maintenanceSwitch.Active, deadletterretention.Config{
		AdminAuditDays:      cfg.AuditRetentionDays,
		AdminAuditFloorDays: auditretention.MinimumRetentionDays,
		SecurityAuditDays:   secAuditDays,
	}, logger); deadLetterErr != nil {
		slog.Error("export dead-letter retention did not start; dead letters are kept", "err", deadLetterErr)
	} else {
		go runRoutine(ctx, routineStore, logger, "scheduler.export_dead_letter_retention",
			"Deletes export dead letters older than the retention of their source data class.",
			deadLetterSweeper.Interval(), time.Minute, deadLetterSweeper.Pass)
	}

	// Incremental-sync tombstone retention (ADR-0025 WP6, elitea-main tenant
	// 0144 and shared 0144): bounded batched deletes of tombstones older than
	// the window elitea-main still serves a `changes_since` cursor for. The
	// window can only be raised above that floor. Gated on maintenance like
	// the audit sweep, since it writes to every tenant schema.
	if syncSweeper, raised, syncErr := syncretention.New(pool, maintenanceSwitch.Active, syncretention.Config{
		RetentionDays: cfg.SyncTombstoneRetentionDays,
	}, logger); syncErr != nil {
		slog.Error("sync tombstone retention sweep did not start; tombstone tables grow without bound", "err", syncErr)
	} else {
		if raised {
			slog.Warn("SYNC_TOMBSTONE_RETENTION_DAYS is below the cursor window elitea-main serves; raised to the floor",
				"configured_days", cfg.SyncTombstoneRetentionDays, "floor_days", syncretention.MinimumRetentionDays)
		}
		go runRoutine(ctx, routineStore, logger, "scheduler.sync_tombstone_retention",
			"Deletes incremental-sync tombstones older than the cursor window.",
			syncretention.DefaultInterval, time.Minute, syncSweeper.Pass)
	}

	// Notification retention (ADR-0058 decision 7, issue 2712, elitea-main
	// shared 0325): deletes seen notifications older than
	// NOTIFICATION_RETENTION_DAYS (0 keeps them), and finishes the erasure of
	// deleted people that a legal hold deferred. Every job skips a row an
	// active hold covers. Gated on maintenance like the tombstone sweep.
	if notificationSweeper, notificationErr := syncretention.NewNotificationSweeper(pool, maintenanceSwitch.Active,
		syncretention.NotificationConfig{RetentionDays: cfg.NotificationRetentionDays}, logger); notificationErr != nil {
		slog.Error("notification retention did not start; no notification job runs (age retention, deferred erasure, sender removal)", "err", notificationErr)
	} else {
		go runRoutine(ctx, routineStore, logger, "scheduler.notification_retention",
			"Deletes seen notifications older than the retention window and the notifications of deleted people.",
			notificationSweeper.Interval(), time.Minute, notificationSweeper.Pass)
	}

	// Native authorization retention (ADR-0025 WP2, elitea-main shared 0141):
	// bounded batched deletes of expired access tokens and authorization
	// requests, consumed refresh tokens past their family's idle TTL, idle
	// families (revoked as `expired`, anchors removed) and families revoked
	// more than 90 days ago. Correctness never depends on it: elitea-main
	// checks every expiry at read time. Not gated on maintenance mode: it
	// only removes credentials that can no longer be used.
	if nativeSweeper, nativeErr := nativeauthretention.New(pool, nativeauthretention.Config{}, logger); nativeErr != nil {
		slog.Error("native auth retention sweep did not start", "err", nativeErr)
	} else {
		go runRoutine(ctx, routineStore, logger, "scheduler.native_auth_retention",
			"Deletes expired native authorization tokens, requests and idle token families.",
			nativeauthretention.DefaultInterval, time.Minute, nativeSweeper.Pass)
	}

	// Browser sign-in state retention (elitea-main shared 0153 and 0117):
	// bounded batched deletes of expired Form sessions, Form login
	// transactions and attempt windows, and of expired OIDC/SAML browser
	// sessions, whose store had a DeleteExpired that nothing called.
	// Correctness never depends on it: elitea-main filters on expiry at read
	// time. Gated on maintenance like the audit and sync sweeps.
	if authStateSweeper, authStateErr := authstateretention.New(
		pool, maintenanceSwitch.Active, authstateretention.Config{}, logger,
	); authStateErr != nil {
		slog.Error("auth state retention sweep did not start; the sign-in state tables grow without bound",
			"err", authStateErr)
	} else {
		go runRoutine(ctx, routineStore, logger, "scheduler.auth_state_retention",
			"Deletes expired browser sign-in sessions, login transactions and attempt windows.",
			authstateretention.DefaultInterval, time.Minute, authStateSweeper.Pass)
	}

	// Budget write-back consumer (design §8.6): drains GATEWAY_BUDGET_DELTAS
	// into gateway.llm_budget_accumulators through the durable pull consumer
	// the nats-bootstrap Job creates. Disabled unless both the flag and a NATS
	// URL are set. A NATS that is down, or a consumer the bootstrap has not
	// created yet, is NOT a reason to give up: the Supervisor keeps
	// attaching with backoff (one WARN per outage) and re-attaches when the
	// consumer is lost, and /readyz/budget-writeback reports the state. A
	// refused configuration is the one permanent failure.
	var natsConn *budgetwriteback.Connector
	// writeBackStopped closes when the supervisor has returned: shutdown waits
	// for it (bounded) before it closes NATS, so a group that is applying is
	// committed and acked, or rolled back and not acked, never cut off by the
	// close (ADR-0078, issue 4874).
	var writeBackStopped chan struct{}
	if cfg.BudgetWriteBackEnabled && cfg.BudgetWriteBackNATSURL != "" {
		dialCfg := budgetwriteback.DialConfig{
			URL:         cfg.BudgetWriteBackNATSURL,
			TLSCAFile:   cfg.BudgetWriteBackNATSTLSCAFile,
			TLSCertFile: cfg.BudgetWriteBackNATSTLSCertFile,
			TLSKeyFile:  cfg.BudgetWriteBackNATSTLSKeyFile,
		}
		if err := budgetwriteback.CheckDialConfig(dialCfg); err != nil {
			slog.Error("budget write-back: the NATS settings are refused; consumer disabled", "err", err)
			writeBackStatus.SetMisconfigured(err)
		} else {
			natsConn = &budgetwriteback.Connector{Config: dialCfg, Logger: logger}
			wbCfg := budgetwriteback.Config{BatchSize: cfg.BudgetWriteBackBatchSize}
			db := budgetwriteback.NewPoolDB(pool)
			supervisor := &budgetwriteback.Supervisor{
				Bind: func(ctx context.Context) (*budgetwriteback.Consumer, error) {
					js, err := natsConn.JetStream()
					if err != nil {
						return nil, err
					}
					return budgetwriteback.Bind(ctx, js, db, wbCfg, logger)
				},
				Status: writeBackStatus,
				Logger: logger,
			}
			slog.Info("starting budget write-back consumer", "batch", wbCfg.BatchSize)
			writeBackStopped = make(chan struct{})
			go func() {
				defer close(writeBackStopped)
				supervisor.Run(ctx)
			}()
		}
	}

	// Dedup ledger retention (ADR-0078, issue 4872): bounded batched deletes
	// of gateway.processed_event_ids rows older than the larger of 14 days
	// and twice the delta stream's MaxAge, once the index on processed_at
	// exists. Gated on maintenance like the other sweeps.
	var streamAge processedevents.StreamMaxAge
	if natsConn != nil {
		streamAge = func(ctx context.Context) (time.Duration, error) {
			js, err := natsConn.JetStream()
			if err != nil {
				return 0, err
			}
			return budgetwriteback.ReadStreamMaxAge(ctx, js)
		}
	}
	if eventsSweeper, eventsErr := processedevents.New(pool, maintenanceSwitch.Active, streamAge,
		processedevents.Config{SettingMaxAge: cfg.ProcessedEventsStreamMaxAge}, logger); eventsErr != nil {
		slog.Error("dedup ledger retention did not start; gateway.processed_event_ids grows without bound", "err", eventsErr)
	} else {
		go runRoutine(ctx, routineStore, logger, "scheduler.processed_events_retention",
			"Deletes dedup ledger rows older than the window a redelivered spend delta can still come in.",
			eventsSweeper.Interval(), time.Minute, eventsSweeper.Pass)
	}

	<-ctx.Done()
	slog.Info("shutting down")

	if writeBackStopped != nil {
		if !budgetwriteback.WaitStopped(writeBackStopped, writeBackStopTimeout) {
			slog.Warn("budget write-back: the consumer did not stop in time; closing NATS. "+
				"A group in flight is rolled back by the database and its deltas stay in the stream",
				"timeout", writeBackStopTimeout.String())
		}
	}
	if natsConn != nil {
		natsConn.Close()
	}

	shutCtx, sc := context.WithTimeout(context.Background(), healthShutdownTimeout)
	defer sc()
	if err := srv.Shutdown(shutCtx); err != nil {
		slog.Error("health server shutdown error", "err", err)
	}
}

// newHealthMux is the scheduler's health port.
//   - /healthz: the pod's probe (the database answers).
//   - /readyz/budget-writeback: the write-back consumer's state (attached /
//     waiting / disabled / misconfigured). Not the pod's probe: a NATS outage
//     must not restart a scheduler whose other jobs are fine; it is what an
//     operator reads to tell "draining" from "silently not draining".
//   - /metrics: the write-back operator metrics, the drops of [human
//     decision] 2026-10-16 and the consumer's ack-pending and redelivered
//     counts, then the families of the process's meter pipeline (metrics):
//     this port's own request count, 5xx count and duration (ADR-0058 E8.8,
//     package servermetrics) and any other OTel instrument of the process.
//
// Every request to the port is recorded under the pattern it matched.
func newHealthMux(healthz, writeBackStatus http.Handler, metrics *observability.Provider) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/healthz", healthz)
	mux.Handle("/readyz/budget-writeback", writeBackStatus)
	mux.Handle("/metrics", healthMetricsHandler(metrics))
	return servermetrics.NewHTTP(metrics.MeterProvider(), "/healthz", "/readyz/budget-writeback", "/metrics").Handler(mux)
}

// healthMetricsHandler writes the hand-written write-back families first and
// the meter pipeline's after, in one buffered body: a pipeline that fails
// answers 500, never a 200 that silently lacks families.
func healthMetricsHandler(metrics *observability.Provider) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		budgetwriteback.WriteMetricsText(&body)
		securitysignalretention.WriteMetricsText(&body)
		processedevents.WriteMetricsText(&body)
		if err := metrics.WriteTextContext(r.Context(), &body); err != nil {
			http.Error(w, "metrics unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write(body.Bytes())
	})
}

// runRoutine runs one worker on the schedule the routine registry holds. def is
// the worker's code/env default; an operator's override wins over it.
func runRoutine(
	ctx context.Context,
	store routines.Backend,
	logger *slog.Logger,
	id, description string,
	defaultInterval, minInterval time.Duration,
	pass routines.Pass,
) {
	loop := &routines.Loop{
		Backend: store,
		Def: routines.Definition{
			ID:              id,
			Owner:           routines.OwnerScheduler,
			Description:     description,
			DefaultSchedule: intervalText(defaultInterval),
			MinInterval:     minInterval,
		},
		Logger: logger,
	}
	loop.Run(ctx, pass)
}

// intervalText renders a duration the way an operator writes one: "1h", not
// "1h0m0s".
func intervalText(d time.Duration) string {
	text := d.String()
	if strings.HasSuffix(text, "m0s") {
		text = strings.TrimSuffix(text, "0s")
	}
	if strings.HasSuffix(text, "h0m") {
		text = strings.TrimSuffix(text, "0m")
	}
	return text
}
