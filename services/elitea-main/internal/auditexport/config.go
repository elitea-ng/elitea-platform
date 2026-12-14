package auditexport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/sinkmarker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// Environment variables. Secrets are never values here: the webhook keys and
// the OTLP headers are files, mounted from a Secret.
const (
	EnvOTLPEndpoint    = "ELITEA_AUDIT_EXPORT_OTLP_ENDPOINT"
	EnvOTLPProtocol    = "ELITEA_AUDIT_EXPORT_OTLP_PROTOCOL"
	EnvOTLPHeadersFile = "ELITEA_AUDIT_EXPORT_OTLP_HEADERS_FILE"
	EnvWebhookURL      = "ELITEA_AUDIT_EXPORT_WEBHOOK_URL"
	EnvWebhookKeysFile = "ELITEA_AUDIT_EXPORT_WEBHOOK_KEYS_FILE"
	EnvEgressAllowlist = "ELITEA_AUDIT_EXPORT_EGRESS_ALLOWLIST"
	EnvAuditEvents     = "ELITEA_AUDIT_EXPORT_AUDIT_EVENTS"
	EnvAuditEventsFrom = "ELITEA_AUDIT_EXPORT_AUDIT_EVENTS_FROM"
	// EnvRunSteps exports elitea_runtime.run_steps (default true) and
	// EnvRunStepsFrom chooses where a new sink starts (now or beginning).
	EnvRunSteps     = "ELITEA_AUDIT_EXPORT_RUN_STEPS"
	EnvRunStepsFrom = "ELITEA_AUDIT_EXPORT_RUN_STEPS_FROM"
	EnvBatchSize    = "ELITEA_AUDIT_EXPORT_BATCH_SIZE"
	EnvInterval     = "ELITEA_AUDIT_EXPORT_INTERVAL"
	EnvMaxPermanent = "ELITEA_AUDIT_EXPORT_MAX_PERMANENT_ATTEMPTS"
	EnvMetricsAddr  = "ELITEA_AUDIT_EXPORT_METRICS_ADDR"
	// EnvSecuritySignals is the whole-feature gate of the signal stream
	// (main.securitySignals.exportEnabled, ADR-0058 E0.8a): default true
	// since E0.9b (#2634), and with it false no signal leaves on any sink.
	// Each sink's own switch still decides with it on (signals_switch.go):
	// on for a fresh install, off for an upgrade until an operator says.
	EnvSecuritySignals = "ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED"
	// EnvExpiryGrace is how long retention waits for an enabled sink that
	// has not received an expired row before it deletes the row anyway,
	// counts it and raises platform.export_degraded (main.auditExport.expiryGrace,
	// ADR-0058 E4.9). The scheduler reads the same value as
	// AUDIT_RETENTION_EXPORT_GRACE.
	EnvExpiryGrace = "ELITEA_AUDIT_EXPORT_EXPIRY_GRACE"
	// DefaultExpiryGrace covers a weekend outage (issue 2396).
	DefaultExpiryGrace = 72 * time.Hour
	// MinExpiryGrace and MaxExpiryGrace bound the grace: a shorter one is
	// more likely a typo than a policy, and a longer one is the unbounded
	// hold the grace replaces.
	MinExpiryGrace       = time.Hour
	MaxExpiryGrace       = 90 * 24 * time.Hour
	maxHeadersFileSize   = 16 << 10
	defaultOTLPProtocol  = "http"
	defaultAuditFromMode = "now"
)

// ErrInvalidConfig refuses boot. Its text names the variable, never a value
// read from a secret file.
var ErrInvalidConfig = errors.New("audit export configuration is invalid")

// Config is the validated operator configuration.
type Config struct {
	OTLPEndpoint    string
	OTLPProtocol    observability.LogsProtocol
	OTLPHeadersFile string

	WebhookURL      string
	WebhookKeysFile string
	EgressAllowlist []string

	// AuditEvents exports centry.audit_events as well as the security audit.
	AuditEvents bool
	// AuditEventsFromBeginning replays the existing audit_events table on the
	// first run.
	AuditEventsFromBeginning bool
	// RunSteps exports the run step records (#1499).
	RunSteps bool
	// RunStepsFromBeginning replays the existing step records on a sink's
	// first run.
	RunStepsFromBeginning bool
	// SecuritySignals exports the security signal ledger (the gate
	// EnvSecuritySignals, default true).
	SecuritySignals bool
	// SignalsEnabled is ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED: the signal
	// switch of the environment sinks when set, nil when unset (the sink
	// record decides; signals_switch.go). Only consulted with the gate on.
	SignalsEnabled *bool
	// ExpiryGrace is how long run step retention waits past expiry for an
	// enabled sink that has not received a run (EnvExpiryGrace).
	ExpiryGrace time.Duration

	BatchSize            int
	Interval             time.Duration
	MaxPermanentAttempts int
	MetricsAddr          string

	// SinksFile is ELITEA_AUDIT_EXPORT_SINKS_FILE and OperatorSinks the
	// validated operator sinks it lists (main.auditExport.sinks[], E4.1a).
	SinksFile     string
	OperatorSinks OperatorSinks

	// AllowedTargetsFile is ELITEA_AUDIT_EXPORT_ALLOWED_TARGETS_FILE and
	// AllowedTargets the validated entries (main.auditExport.allowedTargets,
	// E4.2): what an administrator or project sink may send to. Empty: only
	// operator sinks exist.
	AllowedTargetsFile string
	AllowedTargets     []AllowedTarget
	// BackfillMaxAge bounds a backfill's start (EnvBackfillMaxAge, E4.1b).
	BackfillMaxAge time.Duration
	// AdministratorSinks is the operator switch of the administrator sinks
	// (EnvAdministratorSinksEnabled, default true, E4.3a): false refuses
	// their create and update and leaves their records undelivered.
	AdministratorSinks bool
}

// TargetPolicy is the allowlist with the deployment key it checks
// credential fingerprints under.
func (c Config) TargetPolicy(keys securitysignal.KeySource) TargetPolicy {
	return TargetPolicy{Targets: c.AllowedTargets, Keys: keys}
}

// Enabled reports whether any sink can exist: an environment sink, an
// operator sink of the sinks file, or an administrator sink (E4.3a: the
// switch is on and the allowlist names a target, without which none can
// be created or sent to).
//
// Two consequences are deliberate. A non-empty allowlist alone starts the
// export pipeline (with no administrator record yet it delivers nothing),
// and every ELITEA_AUDIT_EXPORT_* tuning value is then validated: a
// leftover invalid value stops the start, as it does with any sink. An
// allowlist emptied again stops the pipeline when no operator sink exists;
// an administrator sink could send to no target then anyway, and its
// records and positions are kept.
func (c Config) Enabled() bool {
	return c.OTLPEndpoint != "" || c.WebhookURL != "" || len(c.OperatorSinks.Sinks) > 0 || c.AdministratorSinksPossible()
}

// AdministratorSinksPossible reports whether an administrator sink can be
// created and delivered: the switch is on and the allowlist is not empty.
func (c Config) AdministratorSinksPossible() bool {
	return c.AdministratorSinks && len(c.AllowedTargets) > 0
}

// environmentSinks names the configured environment sinks and their types.
func (c Config) environmentSinks() map[string]string {
	out := map[string]string{}
	if c.OTLPEndpoint != "" {
		out[(*OTLPSink)(nil).Name()] = SinkTypeOTLP
	}
	if c.WebhookURL != "" {
		out[(*WebhookSink)(nil).Name()] = SinkTypeWebhook
	}
	return out
}

// RunStepsSinks names the sinks that export the run_steps stream with this
// configuration (the names their cursors carry): none when the export or
// the stream is off. Step record retention waits only for these cursors, so
// a sink removed or a stream switched off never holds a run forever.
func (c Config) RunStepsSinks() []string {
	if !c.Enabled() || !c.RunSteps {
		return []string{}
	}
	var sinks []string
	if c.OTLPEndpoint != "" {
		sinks = append(sinks, (*OTLPSink)(nil).Name())
	}
	if c.WebhookURL != "" {
		sinks = append(sinks, (*WebhookSink)(nil).Name())
	}
	sinks = append(sinks, c.OperatorSinks.Names()...)
	if c.AdministratorSinks {
		// Every enabled administrator record exports run_steps too, so
		// retention waits for it and counts what it outruns (E4.3a).
		sinks = append(sinks, AdministratorSinksMarker)
	}
	return sinks
}

// AdministratorSinksMarker is the entry of RunStepsSinks that stands for
// every administrator sink record (sinkmarker.AdministratorSinks).
const AdministratorSinksMarker = sinkmarker.AdministratorSinks

// EnvNames lists every variable, for "is anything configured" checks and docs.
var EnvNames = []string{
	EnvOTLPEndpoint, EnvOTLPProtocol, EnvOTLPHeadersFile, EnvWebhookURL, EnvWebhookKeysFile,
	EnvEgressAllowlist, EnvAuditEvents, EnvAuditEventsFrom, EnvRunSteps, EnvRunStepsFrom, EnvBatchSize, EnvInterval,
	EnvMaxPermanent, EnvMetricsAddr, EnvSecuritySignals, EnvSignalsEnabled, EnvExpiryGrace, EnvSinksFile,
	EnvAllowedTargetsFile, EnvBackfillMaxAge, EnvAdministratorSinksEnabled,
}

// EnvAdministratorSinksEnabled is the operator switch of the administrator
// sinks (main.auditExport.administratorSinks.enabled, ADR-0058 E4.3a):
// default true.
const EnvAdministratorSinksEnabled = "ELITEA_AUDIT_EXPORT_ADMIN_SINKS_ENABLED"

// AdministratorSinksFromEnv reads EnvAdministratorSinksEnabled: true when
// unset.
func AdministratorSinksFromEnv(lookup func(string) (string, bool)) (bool, error) {
	v, _ := lookup(EnvAdministratorSinksEnabled)
	v = strings.TrimSpace(v)
	if v == "" {
		return true, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%w: %s must be true or false", ErrInvalidConfig, EnvAdministratorSinksEnabled)
	}
	return b, nil
}

// ConfigOptions are what ConfigFromEnv cannot read from the environment.
type ConfigOptions struct {
	// HasDigestKey says whether the deployment HMAC key is held: an
	// allowlist entry that pins credential fingerprints needs it.
	HasDigestKey bool
	// SkipAllowedTargets leaves the allowlist file unread: for a reader
	// that needs only the sinks and the grace (step retention), after the
	// boot (auditExportAtBoot) validated it with the key.
	SkipAllowedTargets bool
}

// ConfigFromEnv reads and validates the configuration. With neither endpoint
// set, export is off and nothing dials anything; only the expiry grace is
// still read and validated, because the scheduler's retention sweeps read the
// same value and a malformed one must stop Main as it stops them, not be
// noticed only when export is turned on.
func ConfigFromEnv(lookup func(string) (string, bool)) (Config, error) {
	return ConfigFromEnvWith(lookup, ConfigOptions{})
}

// ConfigFromEnvWith is ConfigFromEnv with what the environment does not
// hold.
func ConfigFromEnvWith(lookup func(string) (string, bool), opts ConfigOptions) (Config, error) {
	get := func(name string) string {
		v, _ := lookup(name)
		return strings.TrimSpace(v)
	}
	grace, err := ExpiryGraceFromEnv(lookup)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		OTLPEndpoint: get(EnvOTLPEndpoint),
		WebhookURL:   get(EnvWebhookURL),
		ExpiryGrace:  grace,
		// Read with export off too: the address is Main's metrics listener,
		// which serves the safety, break-glass, signal and OTel series on
		// every install (ADR-0058 E8.7). It was read only with an exporter
		// configured, so the listener never started without one.
		MetricsAddr: get(EnvMetricsAddr),
	}
	fail := func(name, why string) (Config, error) {
		return Config{}, fmt.Errorf("%w: %s %s", ErrInvalidConfig, name, why)
	}
	if cfg.MetricsAddr != "" && !validListenAddr(cfg.MetricsAddr) {
		return fail(EnvMetricsAddr, "must be host:port or :port with a port from 1 to 65535")
	}
	// Read with export off too: an administrator sink (E4.3a) is checked
	// against the allowlist at save, whether or not an operator sink runs,
	// and a refused entry must stop the start as the chart render does.
	if cfg.AllowedTargetsFile = get(EnvAllowedTargetsFile); cfg.AllowedTargetsFile != "" && !opts.SkipAllowedTargets {
		targets, err := readAllowedTargetsFile(cfg.AllowedTargetsFile, opts.HasDigestKey)
		if err != nil {
			return Config{}, err
		}
		cfg.AllowedTargets = targets
	}
	if cfg.BackfillMaxAge, err = BackfillMaxAgeFromEnv(lookup); err != nil {
		return Config{}, err
	}
	// Read with export off too: the administrator sink service refuses a
	// create while it is off, whether or not an operator sink runs.
	if cfg.AdministratorSinks, err = AdministratorSinksFromEnv(lookup); err != nil {
		return Config{}, err
	}
	if cfg.SinksFile = get(EnvSinksFile); cfg.SinksFile != "" {
		operator, err := readSinksFile(cfg.SinksFile)
		if err != nil {
			return Config{}, err
		}
		cfg.OperatorSinks = operator
	}
	if !cfg.Enabled() {
		return cfg, nil
	}

	if cfg.OTLPEndpoint != "" {
		proto := get(EnvOTLPProtocol)
		if proto == "" {
			proto = defaultOTLPProtocol
		}
		switch observability.LogsProtocol(proto) {
		case observability.LogsProtocolHTTP, observability.LogsProtocolGRPC:
			cfg.OTLPProtocol = observability.LogsProtocol(proto)
		default:
			return fail(EnvOTLPProtocol, "must be http or grpc")
		}
		if cfg.OTLPProtocol == observability.LogsProtocolHTTP {
			u, err := url.Parse(cfg.OTLPEndpoint)
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
				return fail(EnvOTLPEndpoint, "must be an http(s) base URL for the http protocol")
			}
		}
		cfg.OTLPHeadersFile = get(EnvOTLPHeadersFile)
	} else if get(EnvOTLPHeadersFile) != "" || get(EnvOTLPProtocol) != "" {
		return fail(EnvOTLPEndpoint, "is required when an OTLP protocol or headers file is set")
	}

	if cfg.WebhookURL != "" {
		u, err := url.Parse(cfg.WebhookURL)
		if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return fail(EnvWebhookURL, "must be an http(s) URL without credentials")
		}
		cfg.WebhookKeysFile = get(EnvWebhookKeysFile)
		if cfg.WebhookKeysFile == "" {
			return fail(EnvWebhookKeysFile, "is required with a webhook URL")
		}
		if !strings.HasPrefix(cfg.WebhookKeysFile, "/") {
			return fail(EnvWebhookKeysFile, "must be an absolute path")
		}
		cfg.EgressAllowlist = splitList(get(EnvEgressAllowlist))
		// Plain http carries audit evidence in clear. It is accepted only
		// where the operator has named the destination in the allowlist, which
		// is also the only way to reach a private address.
		if u.Scheme == "http" && len(cfg.EgressAllowlist) == 0 {
			return fail(EnvWebhookURL, "must be https unless "+EnvEgressAllowlist+" names the receiver")
		}
	} else if get(EnvWebhookKeysFile) != "" {
		return fail(EnvWebhookURL, "is required when a webhook key file is set")
	}

	cfg.AuditEvents = true
	if v := get(EnvAuditEvents); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fail(EnvAuditEvents, "must be true or false")
		}
		cfg.AuditEvents = b
	}
	switch from := get(EnvAuditEventsFrom); from {
	case "", defaultAuditFromMode:
	case "beginning":
		cfg.AuditEventsFromBeginning = true
	default:
		return fail(EnvAuditEventsFrom, "must be now or beginning")
	}
	cfg.RunSteps = true
	if v := get(EnvRunSteps); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fail(EnvRunSteps, "must be true or false")
		}
		cfg.RunSteps = b
	}
	switch from := get(EnvRunStepsFrom); from {
	case "", defaultAuditFromMode:
	case "beginning":
		cfg.RunStepsFromBeginning = true
	default:
		return fail(EnvRunStepsFrom, "must be now or beginning")
	}
	// The signal gate is on unless stated false (E0.9b #2634); with export
	// off (above) it stays false, as nothing is exported.
	cfg.SecuritySignals = true
	if v := get(EnvSecuritySignals); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fail(EnvSecuritySignals, "must be true or false")
		}
		cfg.SecuritySignals = b
	}
	signalsEnabled, err := parseSignalsVariable(get(EnvSignalsEnabled))
	if err != nil {
		return fail(EnvSignalsEnabled, "must be true or false, or unset")
	}
	cfg.SignalsEnabled = signalsEnabled
	cfg.BatchSize = DefaultBatchSize
	if v := get(EnvBatchSize); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxBatchSize {
			return fail(EnvBatchSize, fmt.Sprintf("must be 1 to %d", maxBatchSize))
		}
		cfg.BatchSize = n
	}
	cfg.Interval = DefaultInterval
	if v := get(EnvInterval); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Second || d > time.Hour {
			return fail(EnvInterval, "must be a duration from 1s to 1h")
		}
		cfg.Interval = d
	}
	cfg.MaxPermanentAttempts = DefaultMaxPermanentAttempts
	if v := get(EnvMaxPermanent); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			return fail(EnvMaxPermanent, "must be 1 to 1000")
		}
		cfg.MaxPermanentAttempts = n
	}
	return cfg, nil
}

// validListenAddr reports whether addr is a listen address: an optional host
// and a numeric port from 1 to 65535.
func validListenAddr(addr string) bool {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

// ExpiryGraceFromEnv reads EnvExpiryGrace: DefaultExpiryGrace when unset,
// otherwise a duration from MinExpiryGrace to MaxExpiryGrace.
func ExpiryGraceFromEnv(lookup func(string) (string, bool)) (time.Duration, error) {
	v, _ := lookup(EnvExpiryGrace)
	v = strings.TrimSpace(v)
	if v == "" {
		return DefaultExpiryGrace, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < MinExpiryGrace || d > MaxExpiryGrace {
		return 0, fmt.Errorf("%w: %s must be a duration from %s to %s", ErrInvalidConfig, EnvExpiryGrace, MinExpiryGrace, MaxExpiryGrace)
	}
	return d, nil
}

func splitList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Service is the running export: the sinks, their metrics and the relays.
type Service struct {
	cfg Config
	// sinks is the dynamic sink set every relay and the security audit
	// exporter read at the start of each pass (sink_set.go).
	sinks       *SinkSet
	deadLetters DeadLetterStore
	metrics     *Metrics
	db          DB
	logger      *slog.Logger
	closers     []func(context.Context) error
	extra       ExtraMetrics
	chain       ChainCheck
	// referenceSigner signs the signal stream's references (E7.1a).
	referenceSigner securitysignal.ReferenceSigner
	// stepContent reads the stored parts of the excerpts (E7.2c).
	stepContent StepContentReader
	// securityCheckpoints runs the security_audit checkpoint relay (issue
	// 3331): set by Run when the security audit stream is exported.
	securityCheckpoints bool
}

// ExtraMetrics are more figures served on the same /metrics listener after
// the export's own: the runtime safety metrics (breaker.Metrics), so one
// scrape target carries both.
type ExtraMetrics interface {
	WriteTextContext(ctx context.Context, w io.Writer) error
}

// Deps are the collaborators Build needs.
type Deps struct {
	DB             DB
	Logger         *slog.Logger
	ServiceVersion string
	// ExtraMetrics, when set, are written after the export's own figures.
	ExtraMetrics ExtraMetrics
	// PseudonymKeys are the per-sink pseudonym keys of the operator sinks
	// (keys.Set). Nil: a sink set to pseudonymous sends nothing (E0.9a).
	PseudonymKeys PseudonymKeySource
	// Chain is what the chain continuity check (E4.8a) raises
	// platform.chain_broken with and verifies the ledger's epoch links
	// with.
	Chain ChainCheck
	// DigestKeys is the deployment HMAC key (E0.14a) the allowlist's
	// credential fingerprints are keyed with (E4.2).
	DigestKeys securitysignal.KeySource
	// SinkSecrets opens the administrator sinks' sealed secrets (E4.3a);
	// nil leaves every administrator record unavailable (its events wait).
	SinkSecrets SinkSecretOpener
	// ReferenceSigner signs the references of the reference content level
	// (keys.Set, ADR-0058 E7.1a). Nil: the signing key is missing, and a
	// sink above metadata gets content_unavailable:no_key and no token.
	ReferenceSigner securitysignal.ReferenceSigner
	// StepContent reads stored step parts for the excerpt content level
	// (E7.2c); nil gives no excerpt (the unreadable label).
	StepContent StepContentReader
	// PauseSignal raises platform.export_degraded when a refused
	// credential pauses a sink (E4.16). Nil: the pause is recorded and
	// logged, not raised.
	PauseSignal PauseSignaller
}

// Build constructs the sinks. It reads the key and header files once, so a
// missing file refuses boot instead of surfacing as a stalled export.
func Build(ctx context.Context, cfg Config, deps Deps) (*Service, error) {
	if !cfg.Enabled() {
		return nil, errors.New("audit export is not configured")
	}
	if deps.DB == nil {
		return nil, errors.New("audit export needs the platform database")
	}
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	if missing := missingWebhookFormats(); len(missing) > 0 {
		return nil, fmt.Errorf("audit export: webhook format %s has no projection installed (call ocsf.RegisterWebhookFormat before Build)", strings.Join(missing, ", "))
	}
	metrics := NewMetrics()
	pipeline := PipelineConfig{
		Metrics:              metrics,
		DeadLetters:          DeadLetterRecorder{DB: deps.DB},
		MaxPermanentAttempts: cfg.MaxPermanentAttempts,
		Logger:               deps.Logger,
		// A failing sink waits 5 s doubling to its cap between offers, and
		// a refused credential pauses it (E4.16, sink_health.go).
		BaseBackoff: DefaultSinkBaseBackoff,
	}
	if beginner, ok := deps.DB.(TxBeginner); ok {
		pipeline.Health = &SinkHealthRecorder{DB: beginner, Signal: deps.PauseSignal, Logger: deps.Logger}
	}
	metrics.RegisterDecodeFailures()
	svc := &Service{cfg: cfg, metrics: metrics, db: deps.DB, logger: deps.Logger, deadLetters: pipeline.DeadLetters, extra: deps.ExtraMetrics, chain: deps.Chain,
		referenceSigner: deps.ReferenceSigner, stepContent: deps.StepContent}
	// Every sink applies its record's identity mode inside the pipeline, in
	// front of the receiver, for every stream (identity_sink.go).
	modes := NewPostgresModeSource(deps.DB)
	var subjects SubjectResolver
	if beginner, ok := deps.DB.(TxBeginner); ok {
		subjects = NewPostgresSubjects(beginner)
	}
	withIdentity := func(sink Sink, own PseudonymKeySource) Sink {
		keySource := deps.PseudonymKeys
		if own != nil {
			keySource = own
		}
		return NewIdentitySink(sink, sink.Name(), modes, keySource, subjects)
	}
	if err := cfg.OperatorSinks.checkSecretFiles(); err != nil {
		return nil, err
	}
	environment, err := svc.buildEnvironmentSinks(ctx, cfg, deps)
	if err != nil {
		_ = svc.Close(ctx)
		return nil, err
	}
	beginner, ok := deps.DB.(TxBeginner)
	if !ok {
		_ = svc.Close(ctx)
		return nil, errors.New("audit export needs a database that begins transactions")
	}
	sync := &operatorSync{db: beginner, defaults: deps.DB, environment: cfg.environmentSinks(), file: cfg.OperatorSinks}
	svc.sinks = &SinkSet{
		Source: PostgresSinkSource{DB: deps.DB, Origins: ServedOrigins(cfg.AdministratorSinks)},
		Factory: &SinkFactory{
			Pipeline: pipeline, Identity: withIdentity, Environment: environment,
			Targets:    func() TargetPolicy { return cfg.TargetPolicy(deps.DigestKeys) },
			SecretsDir: cfg.OperatorSinks.SecretsDir, ServiceVersion: deps.ServiceVersion, Logger: deps.Logger,
			Secrets: deps.SinkSecrets,
		},
		Sync:         func(ctx context.Context, boot bool) error { return sync.run(ctx, boot, deps.Logger) },
		SyncInterval: cfg.Interval,
		Logger:       deps.Logger,
	}
	if err := svc.sinks.Boot(ctx); err != nil {
		_ = svc.Close(ctx)
		return nil, err
	}
	return svc, nil
}

// buildEnvironmentSinks builds the raw sinks of the ELITEA_AUDIT_EXPORT_*
// variables, once: their records (otlp, webhook) carry no target, and the
// factory serves them these instances.
func (s *Service) buildEnvironmentSinks(ctx context.Context, cfg Config, deps Deps) (map[string]Sink, error) {
	environment := map[string]Sink{}
	if cfg.OTLPEndpoint != "" {
		headers, err := readHeadersFile(cfg.OTLPHeadersFile)
		if err != nil {
			return nil, err
		}
		exporter, err := observability.NewLogsExporter(ctx, observability.LogsConfig{
			ServiceName: "elitea-main", ServiceVersion: deps.ServiceVersion,
			Endpoint: cfg.OTLPEndpoint, Protocol: cfg.OTLPProtocol, Headers: headers,
		})
		if err != nil {
			return nil, fmt.Errorf("audit export: %w", err)
		}
		s.closers = append(s.closers, exporter.Shutdown)
		sink, err := NewOTLPSink(exporter)
		if err != nil {
			return nil, err
		}
		environment[sink.Name()] = sink
	}
	if cfg.WebhookURL != "" {
		keys, err := FileKeySource(cfg.WebhookKeysFile, nil)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrInvalidConfig, EnvWebhookKeysFile, err)
		}
		client, err := guardedClient(cfg.EgressAllowlist)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrInvalidConfig, EnvEgressAllowlist, err)
		}
		sink, err := NewWebhookSink(WebhookConfig{URL: cfg.WebhookURL, Keys: keys, Client: client, BatchSize: 100})
		if err != nil {
			return nil, err
		}
		environment[sink.Name()] = sink
	}
	return environment, nil
}

func readHeadersFile(path string) (map[string]string, error) {
	return readHeadersFileAt(path, EnvOTLPHeadersFile)
}

// readHeadersFileAt reads an OTLP headers file; label names it in errors
// (never a value of the file).
func readHeadersFileAt(path, label string) (map[string]string, error) {
	if path == "" {
		return nil, nil
	}
	if !strings.HasPrefix(path, "/") {
		return nil, fmt.Errorf("%w: %s must be an absolute path", ErrInvalidConfig, label)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidConfig, label, err)
	}
	if info.Size() > maxHeadersFileSize {
		return nil, fmt.Errorf("%w: %s is too large", ErrInvalidConfig, label)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidConfig, label, err)
	}
	var headers map[string]string
	if err := json.Unmarshal(raw, &headers); err != nil {
		return nil, fmt.Errorf("%w: %s must be a JSON object of header names to values", ErrInvalidConfig, label)
	}
	return headers, nil
}

// Metrics returns the registry.
func (s *Service) Metrics() *Metrics { return s.metrics }

// metricsHandler serves the export's figures, then the extra ones.
func (s *Service) metricsHandler() http.Handler {
	if s.extra == nil {
		return s.metrics.Handler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The whole body is written to a buffer first: a writer that fails
		// answers 500, never a 200 that lacks the families after it.
		var body bytes.Buffer
		if err := s.metrics.WriteText(&body); err != nil {
			http.Error(w, "metrics unavailable", http.StatusInternalServerError)
			return
		}
		if err := s.extra.WriteTextContext(r.Context(), &body); err != nil {
			s.logger.Error("auditexport: metrics scrape failed", "err", err)
			http.Error(w, "metrics unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write(body.Bytes())
	})
}

// SecurityExporter is the exporter to give securityaudit.RelayConfig.
func (s *Service) SecurityExporter() securityaudit.Exporter {
	return SecurityExporter{
		Provider: s.sinks, DeadLetters: s.deadLetters, Metrics: s.metrics, Logger: s.logger,
		chain:    &chainChecker{db: s.db, stream: StreamSecurityAudit, src: securityAuditChainSource, check: s.chain, logger: s.logger},
		delivery: &securityDelivery{db: s.db, timeout: DefaultExportTimeout, logger: s.logger, state: &catchUpState{}},
	}
}

// Run starts the audit_events and run_steps relays (and, behind
// ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED, the security signal relay), the backlog monitor and, when
// ELITEA_AUDIT_EXPORT_METRICS_ADDR is set, the metrics listener. It blocks
// until ctx ends. securityEnabled reports the security audit stream too.
func (s *Service) Run(ctx context.Context, securityEnabled bool) error {
	monitor := Monitor{DB: s.db, Metrics: s.metrics, Logger: s.logger, Security: securityEnabled}
	go monitor.Run(ctx)

	if s.cfg.MetricsAddr != "" {
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", s.metricsHandler())
		server := &http.Server{Addr: s.cfg.MetricsAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.logger.Error("auditexport: metrics listener stopped", "addr", s.cfg.MetricsAddr, "err", err)
			}
		}()
		go func() {
			<-ctx.Done()
			shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = server.Shutdown(shutdown)
		}()
	}

	s.securityCheckpoints = securityEnabled
	relays, err := s.relays()
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	for _, relay := range relays {
		wg.Add(1)
		go func() {
			defer wg.Done()
			relay.Run(ctx)
		}()
	}
	<-ctx.Done()
	wg.Wait()
	return nil
}

// relays builds the table relays this configuration runs: audit_events,
// run_steps and, only behind the gate, the security signal relay.
func (s *Service) relays() ([]*AuditEventsRelay, error) {
	var relays []*AuditEventsRelay
	if s.cfg.AuditEvents {
		relay, err := NewAuditEventsRelay(s.db, AuditEventsConfig{
			Provider: s.sinks, FromBeginning: s.cfg.AuditEventsFromBeginning,
			Interval: s.cfg.Interval, BatchSize: s.cfg.BatchSize, Logger: s.logger, Chain: s.chain,
		})
		if err != nil {
			return nil, err
		}
		relays = append(relays, relay)
	}
	if s.cfg.RunSteps {
		relay, err := NewRunStepsRelay(s.db, AuditEventsConfig{
			Provider: s.sinks, FromBeginning: s.cfg.RunStepsFromBeginning,
			Interval: s.cfg.Interval, BatchSize: s.cfg.BatchSize, Logger: s.logger, Chain: s.chain,
		})
		if err != nil {
			return nil, err
		}
		relays = append(relays, relay)
	}
	if s.securityCheckpoints {
		// The security_audit stream is delivered by the security audit relay
		// (SecurityExporter); this relay only signs its checkpoints over the
		// positions that delivery keeps (issue 3331).
		relay, err := newTableRelay(s.db, AuditEventsConfig{
			Provider: s.sinks, Interval: s.cfg.Interval, BatchSize: s.cfg.BatchSize, Logger: s.logger, Chain: s.chain,
		}, securityAuditCheckpointSpec)
		if err != nil {
			return nil, err
		}
		relays = append(relays, relay)
	}
	if s.cfg.SecuritySignals {
		// Behind the gate: with it false this relay does not exist, so no
		// signal is read, no signal cursor is created and nothing is sent.
		relay, err := NewSignalsRelay(s.db, AuditEventsConfig{
			Provider: s.sinks, Interval: s.cfg.Interval, BatchSize: s.cfg.BatchSize, Logger: s.logger,
			SignalsVariable: s.cfg.SignalsEnabled, Chain: s.chain,
			Referencer: &SignalReferencer{Signer: s.referenceSigner},
			Excerpter:  &SignalExcerpter{Content: s.stepContent},
		})
		if err != nil {
			return nil, err
		}
		relays = append(relays, relay)
	}
	return relays, nil
}

// Close shuts the exporters down.
func (s *Service) Close(ctx context.Context) error {
	var errs []error
	if s.sinks != nil {
		errs = append(errs, s.sinks.Close(ctx))
	}
	for _, closer := range s.closers {
		errs = append(errs, closer(ctx))
	}
	return errors.Join(errs...)
}
