// Command elitea-egress-proxy is the egress boundary for cloud-executor
// sandboxes whose project restricts network access to a host allowlist
// (ADR-0034 decision 9). See the service README for the threat model, the
// limits and the operating notes.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/services/elitea-egress-proxy/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-egress-proxy/internal/config"
	"github.com/elitea-ng/elitea-platform/services/elitea-egress-proxy/internal/proxy"
)

func main() {
	os.Exit(run())
}

func run() (code int) {
	cfg, cfgErr := config.FromEnv(os.Getenv)
	// The shared handler (FU-299): the same JSON lines and level as before,
	// plus the cause chain, typed-fault fields and support_ref.
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}), nil))
	slog.SetDefault(logger)
	if cfgErr != nil {
		logger.Error("egress_proxy.config_invalid", "error", cfgErr.Error())
		return 1
	}

	obsProvider, err := observability.New(context.Background(), observability.ConfigFromEnv("elitea-egress-proxy", ""))
	if err != nil {
		logger.Error("egress_proxy.observability_init_failed", "error", err.Error())
		return 1
	}
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		if err := obsProvider.Shutdown(shutdownCtx); err != nil {
			logger.Warn("egress_proxy.observability_shutdown_failed", "error", err.Error())
			if code == 0 {
				code = 1
			}
		}
	}()

	metrics := proxy.NewMetrics()
	// The server series (ADR-0058 E8.8) on the process's meter pipeline,
	// served on the admin port's /metrics after the hand-written families.
	metrics.UseProvider(obsProvider)
	keys, err := proxy.LoadFileKeys(cfg.PublicKeys, logger, metrics)
	if err != nil {
		logger.Error("egress_proxy.keys_invalid", "error", err.Error())
		return 1
	}
	metrics.Gauge("egress_proxy_token_keys", "Run-token public keys in the current key set.",
		func() int64 { return int64(len(keys.Current().KeyIDs())) })

	// Every refusal is also a security signal while the run is live
	// (ADR-0058 E3.6): aggregated per reason per run per window, sent to
	// elitea-main's EgressAuditService.ReportSignals with the summaries.
	signals := proxy.NewSignals(proxy.SignalWindow, time.Now)
	metrics.Gauge("egress_proxy_signal_overflow", "Refusals not aggregated into a signal because the aggregation table was full.", signals.Overflow)
	metrics.Gauge("egress_proxy_signal_unkeyed", "Refusals that raised no signal: neither a valid run nor a parsable client address.", signals.Unkeyed)

	srv, err := proxy.New(proxy.Options{
		Keys:                  keys,
		DenyCIDRs:             cfg.DenyCIDRs,
		MaxConnections:        cfg.MaxConnections,
		MaxHeaderBytes:        cfg.MaxHeaderBytes,
		ReadHeaderTimeout:     cfg.ReadHeaderTimeout,
		DialTimeout:           cfg.DialTimeout,
		RunMaxConnections:     cfg.RunMaxConnections,
		RunMaxBytes:           cfg.RunMaxBytes,
		IdleTimeout:           cfg.IdleTimeout,
		MaxConnectionLifetime: cfg.MaxConnectionLifetime,
		Logger:                logger,
		Metrics:               metrics,
		Signals:               signals,
	})
	if err != nil {
		logger.Error("egress_proxy.config_invalid", "error", err.Error())
		return 1
	}

	// The per-turn audit (ADR-0034 decision 9): every run summary also goes to
	// elitea-main's EgressAuditService over mTLS.
	var reporter *audit.Reporter
	if cfg.Audit.Target != "" {
		reporter, err = audit.Dial(cfg.Audit, logger)
		if err != nil {
			logger.Error("egress_proxy.config_invalid", "error", err.Error())
			return 1
		}
		srv.Runs().SetSink(reporter.Submit)
		signals.SetSink(reporter.SubmitSignals)
		metrics.Gauge("egress_proxy_signals_delivered", "Refusal signals elitea-main stored since start.", reporter.SignalsDelivered)
		metrics.Gauge("egress_proxy_signals_dropped", "Refusal signals that could not be delivered or that elitea-main refused since start.", reporter.SignalsDropped)
		metrics.Gauge("egress_proxy_audit_reports_delivered", "Run summaries delivered to elitea-main since start.", reporter.Delivered)
		metrics.Gauge("egress_proxy_audit_reports_dropped", "Run summaries that could not be delivered to elitea-main since start (they stay in this log).", reporter.Dropped)
		reporter.Start()
		logger.Info("egress_proxy.audit_enabled", "target", cfg.Audit.Target)
	} else {
		logger.Warn("egress_proxy.audit_disabled", "reason", "no ELITEA_EGRESS_PROXY_AUDIT_TARGET: run summaries stay in this log only")
	}

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		logger.Error("egress_proxy.listen_failed", "addr", cfg.ListenAddr, "error", err.Error())
		return 1
	}
	admin := &http.Server{
		Addr:              cfg.AdminAddr,
		Handler:           proxy.AdminHandler(func() bool { return !srv.Draining() && keys.Current() != nil }, metrics),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	loops, stopLoops := context.WithCancel(context.Background())
	defer stopLoops()
	go keys.Run(loops, cfg.KeysReloadInterval)
	go srv.Runs().Run(loops, cfg.SummaryInterval, time.Now)
	go signals.Run(loops)

	serveErr := make(chan error, 2)
	go func() { serveErr <- srv.Serve(ln) }()
	go func() {
		if err := admin.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()
	logger.Info("egress_proxy.started", "listen_addr", cfg.ListenAddr, "admin_addr", cfg.AdminAddr,
		"key_ids", keys.Current().KeyIDs(), "deny_cidrs", len(cfg.DenyCIDRs),
		"run_max_connections", cfg.RunMaxConnections, "run_max_bytes", cfg.RunMaxBytes,
		"idle_timeout", cfg.IdleTimeout.String(), "max_connection_lifetime", cfg.MaxConnectionLifetime.String())

	select {
	case <-ctx.Done():
	case err := <-serveErr:
		if err != nil {
			logger.Error("egress_proxy.serve_failed", "error", err.Error())
			code = 1
		}
	}

	// Drain: fail readiness first, so the Service removes this endpoint, then
	// stop accepting and wait for open connections.
	srv.SetDraining()
	logger.Info("egress_proxy.draining", "drain_delay", cfg.DrainDelay.String(), "shutdown_timeout", cfg.ShutdownTimeout.String())
	time.Sleep(cfg.DrainDelay)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Warn("egress_proxy.shutdown_forced", "error", err.Error())
	}
	stopLoops()
	srv.Runs().Sweep(time.Now(), cfg.SummaryInterval, true)
	signals.Flush(true)
	if reporter != nil {
		auditCtx, auditCancel := context.WithTimeout(context.Background(), 10*time.Second)
		reporter.Close(auditCtx)
		auditCancel()
	}
	adminCtx, adminCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer adminCancel()
	_ = admin.Shutdown(adminCtx)
	logger.Info("egress_proxy.stopped")
	return code
}
