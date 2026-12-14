package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"reflect"
	"slices"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	v2auditchain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/auditchain"
	v2runevidence "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/runevidence"
	v2security "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
	v2telemetry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/delegationnotice"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/localturn"
	appmailer "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/mailer"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/egresssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/egresssink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/reportsink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
	signalreport "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/securitysignal"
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
// The keys (ADR-0058 E0.14a, #2560) are read from the mounted files the
// environment names (internal/securitysignal/keys). A missing key never
// stops Main: with the deployment HMAC key absent every signal is refused
// before any write and counted on elitea.security_signal.ingest with the
// reason key_missing, the admin change and its audit event are unaffected,
// and the server raises platform.signal_dropped once per episode
// (runSecuritySignalKeys). KeyPosture names the missing key.
//
// The rule evaluator (ADR-0058 E1.14a) is the ingester's rule counter hook:
// every raw signal is counted for the registered rules before coalescing,
// on the same clock as the coalescing windows. A rule set that does not fit
// the registry is a release bug and stops the start.
//
// The boot configuration (ADR-0058 E0.10b, #2635) is the chart's
// main.securitySignals block (securitysignal.ConfigFromEnv): a value out of
// its bounds, or a ledger address delay shorter than the longest rule
// window, is the error, which names the variable and the chart key, and
// the caller stops the start. Its section keys become the security_signals
// section's defaults (signalconfig.SetBootDefaults); a saved section key
// wins over them.
func installSecuritySignals(lookup func(string) (string, bool), oneShot bool) (*securitySignals, error) {
	logger := slog.New(currentDefaultHandler{})
	cfg, err := securitysignal.ConfigFromEnv(lookup)
	if err != nil {
		return nil, err
	}
	now := time.Now
	// The administrator overrides of the rules (ADR-0058 E5.13a, #2415):
	// a per-replica copy of the rules table, primed before the server
	// serves (primeSecuritySignalOverrides) and reloaded by a save.
	ruleOverrides := rules.NewOverrideCache(rules.OverrideCacheConfig{Now: now, Logger: logger})
	evaluator, err := rules.New(rules.Config{Now: now, Logger: logger, Overrides: ruleOverrides})
	if err != nil {
		panic(fmt.Sprintf("security signal rules: %v", err))
	}
	if err := securitysignal.ValidateAddressLedgerDelay(cfg.AddressLedgerDelay, evaluator.LongestWindow()); err != nil {
		return nil, err
	}
	// The out-of-band security contact (ADR-0058 E0.15b): a value that is
	// not one plain address stops the start, naming the variable.
	contact, err := securitysignal.SecurityContactFromEnv(lookup)
	if err != nil {
		return nil, err
	}
	signalconfig.SetBootDefaults(&cfg)
	if !cfg.Enabled && !oneShot {
		// The store switch is off (ADR-0058 decision 8): ingest refuses
		// every signal that is not a floor type, counted as
		// rejected_store_disabled. The start-up digest (E0.15b, #2641)
		// raises platform.control_disabled (store_disabled) when it goes
		// off; this line says so at every start, since nothing else on
		// screen does.
		logger.Warn("security signal store switch is off: only floor-type signals are recorded; every other signal is refused and counted, and console counts read zero for them",
			"chart_key", securitysignal.ChartKey(securitysignal.EnabledEnv), "reason", securitysignal.ReasonStoreDisabled)
	}
	// A one-shot operator command logs a missing key at debug: on an install
	// without keys the server's warning is the one to act on.
	keySet := keys.Load(keys.Config{Lookup: lookup, Logger: logger, QuietMissing: oneShot})
	// The severity overrides (ADR-0058 decision 8): a per-replica cache read
	// on the transaction of the first signal that finds it stale, primed
	// before the server serves (primeSecuritySignalOverrides).
	overrides := signalconfig.NewSeverityOverrideCache(signalconfig.SeverityOverrideCacheConfig{
		Projects: signalconfig.ListSecuritySignalProjectOverridesVia, Logger: logger,
	})
	ingester := securitysignal.NewIngester(securitysignal.IngesterConfig{
		Keys: keySet, Logger: logger, Counters: evaluator, Now: now, Overrides: overrides,
		// The signing key signs the epoch link of each rotation (E0.7b);
		// while it is missing links are written unsigned and counted.
		Signer: keySet,
		// The ledger row caps of pre-authentication signals (E0.6b).
		RowCaps: cfg.RowCaps,
		// Floor-type rows queue the security contact mail (E0.15b).
		ContactMail: contact != "",
		// The store switch (ADR-0058 decision 8, #3317): off refuses every
		// signal that is not a floor type.
		StoreDisabled: !cfg.Enabled,
	})
	uninstallAudit := securitysignal.InstallAuditSignals(ingester)
	uninstallHook := adminaccess.InstallReviewOverdueHook(reviewOverdueSignals(ingester))
	// A refused delegation the worker reports (ADR-0058 E2.7, #2366), in the
	// transaction that accepts its frame.
	uninstallDelegation := delegationnotice.InstallRefusalHook(securitysignal.DelegationRefusedSignals(ingester))
	// Cap stops and suspension starts and ends (ADR-0058 E3.7a, E3.7c), in
	// the transaction that records them.
	uninstallSafety := safety.InstallSignalHook(securitysignal.SafetySignals(ingester))
	// The refused steps of a desktop local turn commit at the signal
	// contract (ADR-0058 E9.8b), in the commit's transaction.
	uninstallDevice := localturn.InstallDeviceSignalHook(securitysignal.DeviceSignals(ingester))
	return &securitySignals{
		keys: keySet, ingester: ingester, overrides: overrides, config: cfg, rules: evaluator, contact: contact,
		ruleOverrides: ruleOverrides,
		uninstall: func() {
			uninstallDevice()
			uninstallSafety()
			uninstallDelegation()
			uninstallHook()
			uninstallAudit()
			signalconfig.SetBootDefaults(nil)
		},
	}, nil
}

// securitySignals is what installSecuritySignals built: the keys, the one
// ingester, the boot configuration, the rule evaluator, and the function
// that removes the producers (tests).
type securitySignals struct {
	keys      *keys.Set
	ingester  *securitysignal.Ingester
	overrides *signalconfig.SeverityOverrideCache
	config    securitysignal.Config
	rules     *rules.Evaluator
	// ruleOverrides is the evaluator's copy of the rules table (E5.13a).
	ruleOverrides *rules.OverrideCache
	// contact is the security contact address, "" for none (E0.15b).
	contact   string
	uninstall func()
}

// setSecuritySignalClientKeysTrusted tells the rule evaluator whether the
// deployment's client keys can be trusted (trusted proxy CIDRs configured).
// A nil s (signals not installed) is a no-op.
func setSecuritySignalClientKeysTrusted(s *securitySignals, trusted bool) {
	if s == nil || s.rules == nil {
		return
	}
	s.rules.SetClientKeysTrusted(trusted)
}

// securitySignalMetrics are the signal metrics the main metrics listener
// serves (ADR-0058 E0.11a), or nil.
func securitySignalMetrics(s *securitySignals) *securitysignal.SignalMetrics {
	if s == nil {
		return nil
	}
	return s.ingester.Metrics()
}

// exportLossSignaller raises platform.export_degraded for an expiry loss
// row (ADR-0058 E4.9), or is nil when the ingester is not installed.
func exportLossSignaller(s *securitySignals) auditexport.LossSignaller {
	if s == nil {
		return nil
	}
	return s.ingester.IngestExportLoss
}

// exportPauseSignaller raises platform.export_degraded when a refused
// credential pauses an export sink (ADR-0058 E4.16), or is nil when the
// ingester is not installed.
func exportPauseSignaller(s *securitySignals) auditexport.PauseSignaller {
	if s == nil {
		return nil
	}
	return s.ingester.IngestExportPause
}

// securitySignalPseudonymKeys are the per-sink pseudonym keys of the
// operator sinks (ADR-0058 E0.9a), or nil: a pseudonymous sink then sends
// nothing.
func securitySignalPseudonymKeys(s *securitySignals) auditexport.PseudonymKeySource {
	if s == nil || s.keys == nil {
		return nil
	}
	return s.keys
}

// exportChainCheck is what the export's chain continuity check (ADR-0058
// E4.8a) raises platform.chain_broken with and verifies epoch links with.
// Without the ingester a break is still recorded and marked, and logged as
// not raised; without keys every signed link reads as unverifiable, never
// as verified.
func exportChainCheck(s *securitySignals) auditexport.ChainCheck {
	if s == nil {
		return auditexport.ChainCheck{}
	}
	check := auditexport.ChainCheck{Signal: s.ingester.IngestChainBreak, Dropped: s.ingester.IngestCheckpointsDropped}
	if s.keys != nil {
		check.Keys = s.keys
		// The hourly signed chain checkpoints (ADR-0058 E4.8b): signed with
		// the mounted signing key; while it is missing none is sent and the
		// loss is raised as platform.signal_dropped.
		check.Signer = s.keys.Signer()
	}
	return check
}

// auditChainHandler serves the audit export chain state and re-anchor
// (ADR-0058 E4.15a, issue 2571). The link is signed with the mounted
// signing key (the checkpoint key); without the security signal subsystem
// or the key a re-anchor is refused and nothing is written.
func auditChainHandler(pool *pgxpool.Pool, s *securitySignals) *v2auditchain.Handler {
	if pool == nil {
		return nil
	}
	svc := &auditexport.ReanchorService{DB: pool}
	if s != nil && s.keys != nil {
		svc.Signer = s.keys.Signer()
	}
	return v2auditchain.NewHandler(svc)
}

// securitySignalOverridesCache is the cache an admin save drops, or nil.
func securitySignalOverridesCache(s *securitySignals) admin.SectionInvalidator {
	if s == nil || s.overrides == nil {
		return nil
	}
	return s.overrides
}

// primeSecuritySignalOverrides reads the severity overrides once, before
// the server serves. A failure never stops Main: it is logged and counted,
// and the first signal reads them again on its own transaction (and is
// refused with the reason severity_overrides if that read fails too).
func primeSecuritySignalOverrides(ctx context.Context, s *securitySignals, pool *pgxpool.Pool, logger *slog.Logger) {
	if s == nil || pool == nil {
		return
	}
	if s.overrides != nil {
		if err := s.overrides.Prime(ctx, pool); err != nil {
			logger.Warn("security signal severity overrides not read at start-up", "err", err)
		}
	}
	// The rule overrides (E5.13a): until a read succeeds every rule runs
	// with its code defaults; the next signal after the backoff reads again.
	if s.ruleOverrides != nil {
		if err := s.ruleOverrides.Prime(ctx, pool); err != nil {
			logger.Warn("security signal rule overrides not read at start-up", "err", err)
		}
	}
}

// securitySignalRules is the rules API's service over the evaluator and its
// override cache (ADR-0058 E5.13a), or nil when signals are not installed or
// there is no database: the routes then answer 503.
func securitySignalRules(s *securitySignals, pool *pgxpool.Pool, logger *slog.Logger) v2security.RuleService {
	if s == nil || s.rules == nil || pool == nil {
		return nil
	}
	manager, err := rules.NewManager(pool, s.rules, s.ruleOverrides, logger)
	if err != nil {
		return nil
	}
	return manager
}

// installedSecuritySignals is what main installed, for run.
var installedSecuritySignals atomic.Pointer[securitySignals]

// securitySignalKeysInterval is how often the server reads the key files
// again and raises a pending dropped episode: the loaders' reload interval.
const securitySignalKeysInterval = keys.ReloadInterval

// runSecuritySignalKeys reads the key files again on a timer (each change of
// a key's state is logged and counted once; the key accessors never read a
// file) and raises the platform.signal_dropped of signals lost for a missing
// deployment key, once per episode. When ctx ends it raises a pending
// episode one last time and returns; the caller waits for it before closing
// db. Nothing in it stops the server.
func runSecuritySignalKeys(ctx context.Context, s *securitySignals, db securitysignal.TxBeginner, logger *slog.Logger) {
	if s == nil || db == nil {
		return
	}
	raise := func(ctx context.Context) {
		if _, err := s.ingester.RaiseDroppedSignals(ctx, db); err != nil {
			logger.Warn("security signal dropped episode not raised yet", "err", err)
		}
	}
	ticker := time.NewTicker(securitySignalKeysInterval)
	defer ticker.Stop()
	for {
		s.keys.Refresh()
		raise(ctx)
		select {
		case <-ctx.Done():
			final, cancel := context.WithTimeout(context.WithoutCancel(ctx), securitySignalFinalRaiseTimeout)
			raise(final)
			cancel()
			return
		case <-ticker.C:
		}
	}
}

// securitySignalFinalRaiseTimeout bounds the last raise on shutdown.
const securitySignalFinalRaiseTimeout = 5 * time.Second

// startSecuritySignalKeys runs runSecuritySignalKeys in the background and
// returns the function that stops it and waits for it: called before the
// pool closes, so the last raise never meets a closed pool.
func startSecuritySignalKeys(ctx context.Context, s *securitySignals, db securitysignal.TxBeginner, logger *slog.Logger) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSecuritySignalKeys(ctx, s, db, logger)
	}()
	return func() {
		cancel()
		<-done
	}
}

// startSecuritySignalBuffer builds the request-path buffer of the signals
// (ADR-0058 E0.6a, #2330) over db and drains it in the background. It
// returns the buffer, for the request-path producers, and the function that
// stops it: the buffer refuses new offers, drains what it accepted within
// DefaultBufferShutdown and counts what is left (shutdown_deadline). The
// caller defers stop after the pool's Close, so it runs after the HTTP
// servers stopped serving and before the pool closes. A nil s gives a nil
// buffer and a no-op stop.
func startSecuritySignalBuffer(ctx context.Context, s *securitySignals, db securitysignal.TxBeginner, logger *slog.Logger) (*securitysignal.Buffer, func()) {
	if s == nil || s.ingester == nil || nilTxBeginner(db) {
		return nil, func() {}
	}
	buffer, err := securitysignal.NewBuffer(securitysignal.BufferConfig{
		Ingester: s.ingester, DB: db, Logger: logger,
		// The chart's budgets and aggregation table (E0.10b); a struct
		// built without a configuration has the zero values, the defaults.
		AuthenticatedBudget: s.config.AuthenticatedBudget, PreAuthBudget: s.config.PreAuthBudget,
		PreAuthAggregation: s.config.PreAuthAggregation,
	})
	if err != nil {
		// Unreachable with an ingester and a database; never stops Main.
		logger.Error("security signal buffer not started", "err", err)
		return nil, func() {}
	}
	go buffer.Run(context.WithoutCancel(ctx))
	return buffer, func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), securitysignal.DefaultBufferShutdown)
		defer cancel()
		if err := buffer.Shutdown(shutdownCtx); err != nil {
			logger.Warn("security signal buffer shutdown", "err", err)
		}
	}
}

// nilTxBeginner reports a missing database, including a nil pool passed as
// the interface (a typed nil the interface comparison does not catch).
func nilTxBeginner(db securitysignal.TxBeginner) bool {
	if pool, ok := db.(*pgxpool.Pool); ok {
		return pool == nil
	}
	return db == nil
}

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

// accessRefusalSignals is the sink of the request path's access refusals
// (internal/accesssignal): the request-path buffer's authenticated budget.
// A nil buffer gives a nil sink (no typed nil), which sends nothing.
func accessRefusalSignals(buffer *securitysignal.Buffer) accesssignal.Sink {
	if buffer == nil {
		return nil
	}
	return securitysignal.AccessRefusalSignals{Buffer: buffer}
}

// cspSignals is the buffer the public CSP report route offers its
// device.csp_violation signals to (ADR-0058 E9.9a). A nil buffer gives a nil
// interface (no typed nil): the route then stores no signal.
func cspSignals(buffer *securitysignal.Buffer) v2telemetry.SignalBuffer {
	if buffer == nil {
		return nil
	}
	return buffer
}

// evidenceReferenceKeys verify the evidence reference tokens of the resolve
// routes (ADR-0058 E7.1b): the signing keys of the signal key set. Nil (no
// interface typed nil) when the signals are not installed: every reference
// is then refused.
func evidenceReferenceKeys(s *securitySignals) securitysignal.ReferenceKeySource {
	if s == nil || s.keys == nil {
		return nil
	}
	return s.keys
}

// chainLinkKeys are the checkpoint public keys that verify a chain
// re-anchor (ADR-0058 E4.15b), or nil: never a typed nil in the interface.
func chainLinkKeys(s *securitySignals) chainlink.KeySource {
	if s == nil || s.keys == nil {
		return nil
	}
	return s.keys
}

// evidenceReadSignals is the buffer each accepted central evidence read
// offers its access.evidence_read signal to (E7.1b). A nil buffer gives a
// nil interface: the read is audited and raises no signal.
func evidenceReadSignals(buffer *securitysignal.Buffer) v2runevidence.SignalBuffer {
	if buffer == nil {
		return nil
	}
	return buffer
}

// runtimeRefusalSignals is the sink of the runtime control plane's
// authentication refusals (internal/runtimesignal, ADR-0058 E2.4b): the
// request-path buffer's pre-authentication budget. A nil buffer gives a nil
// sink (no typed nil), which sends nothing.
func runtimeRefusalSignals(buffer *securitysignal.Buffer) runtimesignal.Sink {
	if buffer == nil {
		return nil
	}
	return securitysignal.NewRuntimeRefusalSignals(buffer)
}

// workerSignalStore is the store of the worker's security signal frames on
// the output plane (ADR-0058 E3.1, #2369), or nil when the signals are not
// installed (the output server then refuses signal frames). A nil interface,
// never a typed nil.
func workerSignalStore(s *securitySignals, pool *pgxpool.Pool) runtimesignal.WorkerSignalStore {
	if s == nil || s.ingester == nil || pool == nil {
		return nil
	}
	return securitysignal.NewWorkerSignals(pool, s.ingester)
}

// setSecuritySignalRoutes gives ingest the route table of the router Main
// serves, so a signal.api route template is checked against it. A walk
// failure leaves the table unset: every route is then dropped and counted,
// and the signals are still stored.
func setSecuritySignalRoutes(s *securitySignals, router chi.Routes, logger *slog.Logger) {
	if s == nil || s.ingester == nil || router == nil {
		return
	}
	table, err := securitysignal.NewRouteTable(router)
	if err != nil {
		logger.Error("security signal route table not built; signal routes are dropped", "err", err)
		return
	}
	s.ingester.SetRoutes(table)
}

// clientAddressResolver is the limiters' caller-address resolver
// (scim.ClientAddressResolver): an address only when the trusted proxy list
// is set and the request's hops can be interpreted.
type clientAddressResolver interface {
	Resolve(*http.Request) (string, bool)
}

// accessRefusalClientKey is the client key of an access refusal signal: the
// resolved client address for IPv4 and its /64 for IPv6
// (browserauth.AttemptClientKey), the limiters' key. It answers false when
// the resolver cannot interpret the request, so no address is recorded.
func accessRefusalClientKey(resolver clientAddressResolver) accesssignal.ClientKeyFunc {
	if resolver == nil || reflect.ValueOf(resolver).IsNil() {
		return nil
	}
	return func(r *http.Request) (string, bool) {
		raw, ok := resolver.Resolve(r)
		if !ok {
			return "", false
		}
		address, err := netip.ParseAddr(raw)
		if err != nil {
			return "", false
		}
		return browserapp.AttemptClientKey(address), true
	}
}

// securitySignalReportSink is the store of the report service (ADR-0058
// E2.4a): the one ingester, in its own transaction per report. Nil (no
// service) without an ingester or a database.
func securitySignalReportSink(s *securitySignals, db securitysignal.TxBeginner) signalreport.Ingester {
	if s == nil || s.ingester == nil || nilTxBeginner(db) {
		return nil
	}
	sink, err := reportsink.New(s.ingester, db)
	if err != nil {
		return nil
	}
	return sink
}

// egressSignalSink is the store of the egress proxy's ReportSignals
// (ADR-0058 E3.6): the one ingester, in its own transaction per batch. Nil
// (ReportSignals unimplemented) without an ingester or a database.
func egressSignalSink(s *securitySignals, db securitysignal.TxBeginner) egresssignal.Store {
	if s == nil || s.ingester == nil || nilTxBeginner(db) {
		return nil
	}
	sink, err := egresssink.New(s.ingester, db)
	if err != nil {
		return nil
	}
	return sink
}

// egressUndeliveredSink records the egress proxy's undelivered signal
// counts and raises platform.signal_dropped (ADR-0058 #3648). Nil (the
// method unimplemented) without an ingester or a database; never a typed
// nil.
func egressUndeliveredSink(s *securitySignals, db securitysignal.TxBeginner) egresssignal.UndeliveredStore {
	if s == nil || s.ingester == nil || nilTxBeginner(db) {
		return nil
	}
	sink, err := egresssink.New(s.ingester, db)
	if err != nil {
		return nil
	}
	return sink
}

// securitySignalEraser is the erasure the admin account delete runs in its
// transaction (ADR-0058 E0.7d1). It needs no key, so it is wired whether or
// not the signal keys are present: a deleted person is always erased. It
// clears the person's entries of the client telemetry window (decision 12,
// E9.1c) in the same transaction; the cleaner writes through that
// transaction, so it needs no pool of its own.
func securitySignalEraser() admin.SignalEraser {
	return securitysignal.NewEraser(securitysignal.ErasureConfig{Telemetry: repos.NewClientTelemetryRecent(nil)})
}

// bootDigestSinkVariables are the ELITEA_AUDIT_EXPORT_* variables that
// change where audit data leaves to or how much of it leaves: the
// destinations, their credentials, the egress allowlist and the stream
// switches. Tuning values (batch size, interval, attempts, the metrics
// address, the expiry grace) change neither and are left out, so changing
// them raises no floor signal.
var bootDigestSinkVariables = []string{
	auditexport.EnvOTLPEndpoint, auditexport.EnvOTLPProtocol, auditexport.EnvOTLPHeadersFile,
	auditexport.EnvWebhookURL, auditexport.EnvWebhookKeysFile, auditexport.EnvEgressAllowlist,
	auditexport.EnvAuditEvents, auditexport.EnvAuditEventsFrom, auditexport.EnvRunSteps, auditexport.EnvRunStepsFrom,
	auditexport.EnvSignalsEnabled,
	// The operator sinks file (E4.1a): its content (destinations, secret
	// file names) enters as a keyed fingerprint, so a changed sinks[] list
	// is a changed destination, and each entry on its own with the secret
	// files it names, so the signal names the changed sink (E4.1b).
	auditexport.EnvSinksFile,
	// The allowlist of administrator and project sink targets (E4.2): a
	// widened list is a widened path out.
	auditexport.EnvAllowedTargetsFile,
	// The administrator sinks switch (E4.3a): turned on, the administrator
	// rows are delivered again, a widened path out.
	auditexport.EnvAdministratorSinksEnabled,
}

// bootDigestVariables are the variables the start-up digest covers
// (ADR-0058 E0.15b): every main.securitySignals variable, the key files and
// directory (their content as a secret), the security contact, the export
// gate, and the ELITEA_AUDIT_EXPORT_* variables of bootDigestSinkVariables
// (the headers and webhook key files as secrets). The deployment HMAC key file's content
// is covered by its key id (hmac_key_rotated), so only its path enters.
func bootDigestVariables() []securitysignal.BootVariable {
	var out []securitysignal.BootVariable
	seen := map[string]bool{}
	add := func(name string, kind securitysignal.BootVariableKind) {
		if !seen[name] {
			seen[name] = true
			out = append(out, securitysignal.BootVariable{Name: name, Kind: kind})
		}
	}
	for _, name := range securitysignal.ConfigEnvNames() {
		add(name, securitysignal.BootValue)
	}
	add(keys.HMACKeyFileEnv, securitysignal.BootValue)
	add(keys.SigningKeyFileEnv, securitysignal.BootSecretFile)
	add(keys.GatewayPublicKeysFileEnv, securitysignal.BootSecretFile)
	add(keys.SinkKeysDirEnv, securitysignal.BootSecretDir)
	add(keys.SinkNamesEnv, securitysignal.BootValue)
	add(securitysignal.SecurityContactEnv, securitysignal.BootValue)
	add(auditexport.EnvSecuritySignals, securitysignal.BootValue)
	for _, name := range bootDigestSinkVariables {
		kind := securitysignal.BootValue
		switch name {
		case auditexport.EnvOTLPHeadersFile, auditexport.EnvWebhookKeysFile, auditexport.EnvAllowedTargetsFile:
			kind = securitysignal.BootSecretFile
		case auditexport.EnvSinksFile:
			kind = securitysignal.BootSinksFile
		}
		add(name, kind)
	}
	return out
}

// checkSecuritySignalBootDigest compares the effective signal and export
// configuration with the last boot's and raises what changed (ADR-0058
// E0.15b), once, before the server serves. A failure never stops Main: it
// is logged, the digest is not stored, and the next start compares again.
func checkSecuritySignalBootDigest(ctx context.Context, s *securitySignals, db securitysignal.TxBeginner, lookup func(string) (string, bool), logger *slog.Logger) {
	if s == nil || s.ingester == nil || nilTxBeginner(db) {
		return
	}
	res, err := s.ingester.CheckBootDigest(ctx, db, securitysignal.BootDigestConfig{
		Variables: bootDigestVariables(), Lookup: lookup,
	})
	if err != nil {
		logger.Warn("security signal start-up configuration digest not compared; the next start compares again", "err", err)
		return
	}
	if res.Swapped {
		logger.Info("security signal configuration changed since the last start",
			"control_keys", res.ControlKeys, "sink_keys", res.SinkKeys,
			"hmac_key_rotated", res.HMACKeyRotated, "store_disabled", res.StoreDisabled, "signals", res.Raised)
	}
}

// startSecurityContactMail runs the security contact mail dispatcher
// (ADR-0058 E0.15b) when a contact is set, and returns the function that
// stops it and waits for it (called before the pool closes).
func startSecurityContactMail(ctx context.Context, s *securitySignals, db securitysignal.TxBeginner, composer *appmailer.Composer, logger *slog.Logger) (stop func()) {
	if s == nil || s.contact == "" || composer == nil || nilTxBeginner(db) {
		return func() {}
	}
	contact := s.contact
	dispatcher := &securitysignal.ContactMailDispatcher{
		DB: db, Logger: logger,
		Mailer: securitysignal.ContactMailerFunc(func(ctx context.Context, m securitysignal.ContactMail) error {
			return composer.SendSecuritySignal(ctx, contact, appmailer.SecuritySignal{
				ID: m.SignalID, EventID: m.EventID, Type: m.Type, Severity: string(m.Severity), Time: m.Time, ProjectID: m.ProjectID,
			})
		}),
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		dispatcher.Run(ctx, securitysignal.DefaultContactMailInterval)
	}()
	return func() {
		cancel()
		<-done
	}
}

// installEgressRefusalSignals makes the request-path buffer the process
// observer of Main's egress guards (ADR-0058 E3.5a, issue 2373) and returns
// the function that removes it. A nil buffer installs nothing: the guards
// then refuse exactly as before and report nothing.
func installEgressRefusalSignals(buffer *securitysignal.Buffer) (uninstall func()) {
	if buffer == nil {
		return func() {}
	}
	return egress.InstallRefusalObserver(securitysignal.EgressRefusalSignals{Buffer: buffer}.Observe)
}
