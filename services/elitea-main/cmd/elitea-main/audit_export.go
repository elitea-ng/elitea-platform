package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/admissionqueue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/breaker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf"
)

// exportStepContent is the stored step part reader of the excerpt content
// level (ADR-0058 E7.2c). It is set once the object store is built
// (setExportStepContent); until then an excerpt candidate gets the
// unreadable label and no excerpt.
var exportStepContent = &auditexport.LateStepContent{}

// setExportStepContent installs the run evidence content reader of the
// object store. A reader that cannot be built leaves it unset, and the boot
// says so once: every excerpt then goes out as content_unavailable:unreadable.
func setExportStepContent(store storage.ObjectStore, logger *slog.Logger) {
	content, err := storage.NewRunEvidenceContent(store)
	if err != nil {
		logger.Warn("audit export: no stored step content reader; the excerpt content level sends no excerpt", "error", err)
		return
	}
	exportStepContent.Set(content)
}

// auditExportAtBoot builds the SIEM audit export (ADR-0042 decision 3, #1494)
// and starts its audit_events relay, backlog monitor and metrics listener.
// The sinks are records (ADR-0058 E4.1a): the two environment sinks and the
// operator sinks of ELITEA_AUDIT_EXPORT_SINKS_FILE, whose records the boot
// makes match the configuration. With neither
// ELITEA_AUDIT_EXPORT_OTLP_ENDPOINT nor ELITEA_AUDIT_EXPORT_WEBHOOK_URL set
// and no operator sink it returns nil and starts nothing, so
// an install that does not export behaves exactly as before. A bad value
// refuses the boot. The returned service's SecurityExporter is given to the
// security audit relay, which keeps each outbox row pending until the sinks
// accepted it. closeFn shuts the OTLP exporter down.
//
// The export's metrics listener (ELITEA_AUDIT_EXPORT_METRICS_ADDR) is the
// main metrics listener: it also serves the OTel instruments of the whole
// process (ADR-0058 E8.7: HTTP server, credential broker, security audit,
// run caps, retention, storage) after every hand-written family, the runtime
// safety metrics
// (safetyMetrics: active suspensions, breaker trips) and the break-glass
// metrics (ADR-0059 R2.10a: active elevations, activations). With no
// exporter configured, the listener still starts when the address is set,
// and serves those alone, so the breaker, kill switch and break-glass alerts
// work on every install. It also serves the security signal metrics
// (ADR-0058 E0.11a: elitea_security_signals_total, the dropped counter, the
// ingest lag and the reconciled counter), so the listener starts whenever
// its address is set.
//
// chain is what the export's chain continuity check (ADR-0058 E4.8a)
// raises platform.chain_broken with and verifies the ledger's epoch links
// with: the signal ingester and the mounted signing keys.
//
// The expiry loss monitor (ADR-0058 E4.9) runs on every install with a
// database and the signal ingester, export or not: the retention sweepers
// record a loss whenever an enabled sink record was behind, and the monitor
// raises platform.export_degraded for it and serves
// elitea_audit_export_expired_unexported_total on this listener.
func auditExportAtBoot(
	ctx context.Context,
	lookup func(string) (string, bool),
	admission profile.Admission,
	pool *pgxpool.Pool,
	safetyMetrics *breaker.Metrics,
	breakGlassMetrics *adminaccess.BreakGlassMetrics,
	signalMetrics *securitysignal.SignalMetrics,
	lossSignal auditexport.LossSignaller,
	pauseSignal auditexport.PauseSignaller,
	pseudonymKeys auditexport.PseudonymKeySource,
	chain auditexport.ChainCheck,
	logger *slog.Logger,
) (service *auditexport.Service, closeFn func(context.Context) error, err error) {
	// The deployment HMAC key keys the allowlist's credential fingerprints
	// (ADR-0058 E4.2): the signal key set holds it.
	digestKeys, _ := pseudonymKeys.(securitysignal.KeySource)
	// The reference content level (ADR-0058 E7.1a) signs with the signing
	// key of the same set; without it no reference is minted.
	referenceSigner, _ := pseudonymKeys.(securitysignal.ReferenceSigner)
	cfg, err := auditexport.ConfigFromEnvWith(lookup, auditexport.ConfigOptions{HasDigestKey: hasDigestKey(digestKeys)})
	if err != nil {
		return nil, nil, err
	}
	extra := mainMetrics{}
	stopLosses := func() {}
	if pool != nil && lossSignal != nil {
		monitor, err := auditexport.NewLossMonitor(pool, lossSignal, auditexport.DefaultLossPollInterval, logger)
		if err != nil {
			return nil, nil, err
		}
		extra = append(extra, monitor)
		monitorCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			monitor.Run(monitorCtx)
		}()
		stopLosses = func() { cancel(); <-done }
	} else if pool != nil {
		logger.Error("audit export expiry losses are not signalled: the signal ingester was not installed")
	}
	defer func() {
		// The monitor stops with the returned close function (one is
		// returned for it alone when nothing else needs closing), or now
		// when the boot failed.
		switch {
		case err != nil:
			stopLosses()
		case closeFn == nil:
			closeFn = func(context.Context) error { stopLosses(); return nil }
		default:
			inner := closeFn
			closeFn = func(ctx context.Context) error {
				stopLosses()
				return inner(ctx)
			}
		}
	}()
	if safetyMetrics != nil {
		extra = append(extra, safetyMetrics)
	}
	if breakGlassMetrics != nil {
		extra = append(extra, breakGlassMetrics)
	}
	if signalMetrics != nil {
		extra = append(extra, signalMetrics)
	} else {
		// installSecuritySignals runs in main() before the server starts,
		// so this is a wiring fault: say so rather than serve no series.
		logger.Error("security signal metrics are not served: the signal ingester was not installed before the metrics listener")
	}
	// The age of the oldest agent command still waiting for its publish
	// (ADR-0074, issue 4840).
	if pool != nil {
		extra = append(extra, admissionqueue.NewMetrics(pool))
	}
	// The OTel instruments (ADR-0058 E8.7) come LAST, after every
	// hand-written family, in the same scrape. No exported OTel name may
	// equal a hand-written family (a second # TYPE makes Prometheus reject
	// the whole scrape): metrics_names_test.go pins both lists.
	if otelMetrics := meterMetrics(); otelMetrics != nil {
		extra = append(extra, otelMetrics)
	}
	if !cfg.Enabled() {
		if cfg.MetricsAddr != "" && len(extra) > 0 {
			return nil, serveSafetyMetrics(ctx, cfg.MetricsAddr, extra, logger), nil
		}
		return nil, nil, nil
	}
	if pool == nil {
		return nil, nil, fmt.Errorf("audit export needs the platform database")
	}
	// The administrator sinks' sealed secrets (ADR-0058 E4.3a) open under
	// a key derived from the vault master key ring. Without the ring every
	// administrator record is unavailable (its events wait) and the sink
	// service refuses every write that carries a secret.
	sealer, err := auditExportSinkSealer(lookup)
	if err != nil {
		return nil, nil, err
	}
	deps := auditexport.Deps{DB: pool, Logger: logger, PseudonymKeys: pseudonymKeys, Chain: chain, DigestKeys: digestKeys,
		SinkSecrets: auditexport.SealedSinkSecrets{DB: pool, Sealer: sealer}, ReferenceSigner: referenceSigner,
		// The excerpt level (E7.2c) reads stored step parts through the
		// object store, which is built after the export starts.
		StepContent: exportStepContent,
		// A refused credential pauses a sink and raises
		// platform.export_degraded once per episode (ADR-0058 E4.16).
		PauseSignal: pauseSignal}
	if len(extra) > 0 {
		deps.ExtraMetrics = extra
	}
	// The ocsf webhook format (ADR-0058 E4.6): its mapper imports the
	// envelope package, so it is installed here, before any sink is built.
	if err := ocsf.RegisterWebhookFormat(); err != nil {
		return nil, nil, err
	}
	service, err = auditexport.Build(ctx, cfg, deps)
	if err != nil {
		return nil, nil, err
	}
	go func() {
		// The security audit stream is relayed on every install (anchors and
		// lifecycle events are appended with the governed profile off), so its
		// backlog is always reported.
		if runErr := service.Run(ctx, true); runErr != nil && ctx.Err() == nil {
			logger.Error("audit export relay stopped", "err", runErr)
		}
	}()
	logger.Info("audit export started",
		"otlp", cfg.OTLPEndpoint != "", "webhook", cfg.WebhookURL != "",
		// The operator sinks of main.auditExport.sinks[] (E4.1a), by name.
		"operator_sinks", cfg.OperatorSinks.Names(),
		// The operator allowlist of administrator and project sink targets
		// (E4.2), by count: empty means only operator sinks exist.
		"allowed_targets", len(cfg.AllowedTargets),
		// The operator switch of the administrator sinks (E4.3a).
		"administrator_sinks", cfg.AdministratorSinks,
		"audit_events", cfg.AuditEvents, "run_steps", cfg.RunSteps, "security_audit", true,
		// The signal stream is behind ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED
		// (default false, ADR-0058 E0.8a).
		"security_signals", cfg.SecuritySignals,
		// The environment sinks' own signal switch (E0.8b): unset leaves
		// each sink to its record; the relay logs a notice per sink that is off.
		"signals_switch", signalsSwitchLabel(cfg.SignalsEnabled),
		"governed", admission.Governed())
	return service, service.Close, nil
}

// auditExportSinkSealer is the sealer of the administrator sinks' secrets:
// nil, and no error, when the deployment holds no vault master key.
func auditExportSinkSealer(lookup func(string) (string, bool)) (*auditexport.SinkSecretSealer, error) {
	ring, err := vaultRingFromEnv(lookup)
	if err != nil {
		return nil, fmt.Errorf("audit export: the vault master key: %w", err)
	}
	return auditexport.NewSinkSecretSealer(ring)
}

// hasDigestKey reports whether ks holds a deployment HMAC key.
func hasDigestKey(ks securitysignal.KeySource) bool {
	if ks == nil {
		return false
	}
	keys, err := ks.DigestKeys()
	return err == nil && len(keys) > 0
}

// signalsSwitchLabel is ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED for the start-up
// line: unset, true or false.
func signalsSwitchLabel(v *bool) string {
	if v == nil {
		return "unset"
	}
	return strconv.FormatBool(*v)
}

// mainMetrics are the figures the main metrics listener serves after the
// audit export's own, in order.
type mainMetrics []auditexport.ExtraMetrics

// WriteTextContext writes each set in turn; the first error stops it.
func (m mainMetrics) WriteTextContext(ctx context.Context, w io.Writer) error {
	for _, metrics := range m {
		if err := metrics.WriteTextContext(ctx, w); err != nil {
			return err
		}
	}
	return nil
}

// metricsMux answers GET /metrics with metrics.
func metricsMux(metrics mainMetrics) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Buffered whole: a writer that fails answers 500, never a 200 that
		// silently lacks the families after it.
		var body bytes.Buffer
		if err := metrics.WriteTextContext(r.Context(), &body); err != nil {
			http.Error(w, "metrics unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write(body.Bytes())
	}))
	return mux
}

// serveSafetyMetrics serves GET /metrics with the runtime safety and
// break-glass metrics alone, on an install with no audit exporter. closeFn
// stops it.
func serveSafetyMetrics(ctx context.Context, addr string, metrics mainMetrics, logger *slog.Logger) func(context.Context) error {
	server := &http.Server{Addr: addr, Handler: metricsMux(metrics), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("metrics listener stopped", "addr", addr, "err", err)
		}
	}()
	logger.Info("metrics listener started (runtime safety, break-glass, security signals)", "addr", addr)
	return server.Shutdown
}

// securityAuditExporter is the exporter for the security audit relay: nil
// without an audit export, so the relay marks rows exported when stored.
func securityAuditExporter(service *auditexport.Service) securityaudit.Exporter {
	if service == nil {
		return nil
	}
	return service.SecurityExporter()
}

// auditExportSinkServices composes the administrator export sink routes
// (ADR-0058 E4.3b, issue 2662) over the services of E4.3a: the sink
// service with the real admin audit Recorder and the sealed pseudonym key
// store, the backfill service and the test sender. The configuration was
// validated by auditExportAtBoot; it is read again here, after the
// recorder exists. Without a database it answers nil (every route 503).
//
// The test sender builds a sink exactly as the export does (sealed
// secrets, egress guard, allowlist); its event goes only to the external
// receiver.
func auditExportSinkServices(lookup func(string) (string, bool), pool *pgxpool.Pool, recorder audit.Recorder,
	pseudonymKeys auditexport.PseudonymKeySource, served func() []string, logger *slog.Logger,
) (admin.AuditExportSinks, *auditexport.ProjectSinkService, error) {
	if pool == nil || recorder == nil {
		return nil, nil, nil
	}
	digestKeys, _ := pseudonymKeys.(securitysignal.KeySource)
	cfg, err := auditexport.ConfigFromEnvWith(lookup, auditexport.ConfigOptions{HasDigestKey: hasDigestKey(digestKeys)})
	if err != nil {
		return nil, nil, err
	}
	sealer, err := auditExportSinkSealer(lookup)
	if err != nil {
		return nil, nil, err
	}
	identity, err := auditexport.NewIdentityService(auditexport.IdentityService{
		DB: pool, AdminAudit: recorder,
		Permissions: standingPermissions{pool: pool},
		Keys:        auditexport.SealedPseudonymKeyStore{Sealer: sealer, Operator: auditexport.FilePseudonymKeyStore{Keys: pseudonymKeys}},
		// A project sink is never more identified than the platform's
		// project sink identity ceiling (E4.13a).
		ProjectCeiling: auditexport.ProjectIdentityCeiling,
	})
	if err != nil {
		return nil, nil, err
	}
	targets := func() auditexport.TargetPolicy { return cfg.TargetPolicy(digestKeys) }
	enabled := func() bool { return cfg.AdministratorSinks }
	sinks, err := auditexport.NewSinkService(auditexport.SinkService{
		DB: pool, Sealer: sealer, Identity: identity, Targets: targets,
		Enabled:       enabled,
		OperatorNames: cfg.OperatorSinks.Names,
	})
	if err != nil {
		return nil, nil, err
	}
	maxAge := func() (time.Duration, error) { return cfg.BackfillMaxAge, nil }
	tester := &auditexport.SinkTester{DB: pool, AdminAudit: recorder, Enabled: enabled, Factory: &auditexport.SinkFactory{
		Targets: targets, SecretsDir: cfg.OperatorSinks.SecretsDir, Logger: logger,
		Secrets: auditexport.SealedSinkSecrets{DB: pool, Sealer: sealer},
	}}
	// The project sinks (E4.13a) share the sink service, so a project
	// sink's write takes the same audit, change table, target allowlist and
	// identity path as an administrator sink's.
	projectSinks := &auditexport.ProjectSinkService{Sinks: sinks, Tester: tester}
	return admin.AuditExportSinkServices{
		Sinks:     sinks,
		Backfills: &auditexport.BackfillService{DB: pool, AdminAudit: recorder, MaxAge: maxAge},
		// A re-drive marks only the dead letters of the streams this
		// export relays (E4.16): nothing else would send them.
		Redrives: &auditexport.RedriveService{DB: pool, AdminAudit: recorder, Streams: served},
		Tester:   tester,
		MaxAge:   maxAge,
	}, projectSinks, nil
}

// standingPermissions answers security.signals.reidentify for the identity
// guard from the user's standing administration roles (an elevation never
// grants it: ADR-0058 decision 8 rule 7).
type standingPermissions struct{ pool *pgxpool.Pool }

// HasPermission implements auditexport.PermissionChecker.
func (s standingPermissions) HasPermission(ctx context.Context, userID objectids.UserID, permission string) (bool, error) {
	return adminaccess.HoldsStandingPermission(ctx, s.pool, userID, permission)
}
