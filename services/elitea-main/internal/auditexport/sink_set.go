package auditexport

// The dynamic sink set (ADR-0058 section 6 "Sink registry", issue 2388,
// E4.1a).
//
// A sink is a record in elitea_runtime.audit_export_sinks. The relays and
// the security audit exporter no longer get a fixed slice built at boot:
// at the start of every pass they ask a SinkProvider for the current set.
// The provider of a running export is a SinkSet:
//
//   - SinkSource lists the enabled records of the origins this release
//     serves (operator, and administrator unless the operator switch
//     main.auditExport.administratorSinks.enabled is off, E4.3a), with one
//     query;
//   - SinkFactory builds a Sink from one record (a type switch over the
//     registry of sink_types.go) and caches the wrapped instance by
//     (id, version): an unchanged record keeps its instance (and the
//     pipeline's in-memory memo), a changed version builds a new one, and a
//     record that is gone or disabled has its instance closed;
//   - the operator records follow the sinks file and the environment
//     (syncOperatorSinks): at boot, and again before the set is read, at
//     most once per syncInterval.
//
// A record that cannot be built (a secret file gone, a value this release
// refuses) is served by an unavailableSink: every Send fails transiently, so
// its positions stay where they are, the export's failure counter and the
// lag alert show it, and nothing is lost when it is fixed. It is never
// silently left out. The build is tried again every rebuildFailedAfter, so
// a fixed secret file needs no change of the record.
//
// Only the active replica of a stream builds sinks: the relays read the set
// inside their pass, after taking the stream lock.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
)

// SinkProvider gives the sinks a pass serves.
type SinkProvider interface {
	Sinks(ctx context.Context) ([]Sink, error)
}

// StoredSink is a sink record as the source reads it.
type StoredSink struct {
	ID            string
	Name          string
	Type          string
	Origin        string
	Target        string
	Format        string
	Framing       string
	MaxBatchBytes *int
	AuthMode      string
	Options       map[string]any
	Version       int64
	// ProjectID is a project sink's project (0 for any other origin).
	ProjectID objectids.ProjectID
}

// Definition is the record's definition, for the registry checks.
func (s StoredSink) Definition() SinkDefinition {
	return SinkDefinition{
		Name: s.Name, Type: s.Type, Target: s.Target, Format: s.Format, Framing: s.Framing,
		MaxBatchBytes: s.MaxBatchBytes, AuthMode: s.AuthMode, Options: s.Options,
	}
}

// environment reports whether the record is one of the two implicit
// environment sinks, whose target is in ELITEA_AUDIT_EXPORT_*.
func (s StoredSink) environment() bool {
	return IsEnvironmentSink(s.Origin, s.Name) && s.Target == ""
}

// SinkSource lists the enabled sink records.
type SinkSource interface {
	EnabledSinks(ctx context.Context) ([]StoredSink, error)
}

// ServedSinkOrigins are the origins whose records a source with no stated
// origins delivers to. Build states them: administrator sinks (E4.3a) are
// served unless the operator switch is off, and project sinks (E4.13a)
// while the platform setting project_sinks_enabled is on (ServedOrigins).
var ServedSinkOrigins = []string{SinkOriginOperator}

// ServedOrigins are the origins an export serves: operator, administrator
// when administrator sinks are enabled, and project, whose records are
// served only while the platform setting allows them (enabledSinksSQL reads
// it on every pass).
func ServedOrigins(administratorSinks bool) []string {
	if administratorSinks {
		return []string{SinkOriginOperator, SinkOriginAdministrator, SinkOriginProject}
	}
	return []string{SinkOriginOperator, SinkOriginProject}
}

// enabledSinksSQL lists the enabled records of the served origins ($1).
// "internal" is the dead-letter label "decode", never a path out. A
// project sink ($2 whether project sinks are allowed) is listed only while
// the platform setting is on, and only with a project id of its form.
const enabledSinksSQL = `
SELECT id::text, name, type, origin, coalesce(target, ''), format, framing, max_batch_bytes, auth_mode, options, version,
       coalesce(project_id, '00000000-0000-0000-0000-000000000000'::uuid)
  FROM elitea_runtime.audit_export_sinks
 WHERE enabled AND type <> 'internal' AND origin = ANY($1::text[])
   AND (origin <> 'project' OR ($2::boolean AND project_id IS NOT NULL AND project_id <> '00000000-0000-0000-0000-000000000000'::uuid
                                  AND name LIKE 'p' || replace(project_id::text, '-', '') || '\_%'))
 ORDER BY name`

// PostgresSinkSource reads the records with one query.
type PostgresSinkSource struct {
	DB      RowsQuerier
	Origins []string
}

// RowsQuerier runs a query: a pool, a connection or a transaction.
type RowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// EnabledSinks implements SinkSource.
func (p PostgresSinkSource) EnabledSinks(ctx context.Context) ([]StoredSink, error) {
	origins := p.Origins
	if origins == nil {
		origins = ServedSinkOrigins
	}
	projects := false
	if slices.Contains(origins, SinkOriginProject) {
		settings, err := ReadProjectSinkSettings(ctx, p.DB)
		if err != nil {
			// Unknown: the pass fails as a failed read of the records does,
			// so the set keeps the instances it built (no project sink is
			// closed and rebuilt for one failed read) and the relay logs it.
			return nil, err
		}
		projects = settings.Enabled
	}
	rows, err := p.DB.Query(ctx, enabledSinksSQL, origins, projects)
	if err != nil {
		return nil, fmt.Errorf("read the export sink records: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (StoredSink, error) {
		var (
			s       StoredSink
			options []byte
		)
		if err := row.Scan(&s.ID, &s.Name, &s.Type, &s.Origin, &s.Target, &s.Format, &s.Framing,
			&s.MaxBatchBytes, &s.AuthMode, &options, &s.Version, &s.ProjectID); err != nil {
			return s, err
		}
		s.Options = map[string]any{}
		if len(options) > 0 {
			if err := json.Unmarshal(options, &s.Options); err != nil {
				return s, fmt.Errorf("sink %q: options are not a JSON object", s.Name)
			}
		}
		return s, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the export sink records: %w", err)
	}
	return out, nil
}

// builtSink is a raw sink and what closes it (nil: nothing to close).
type builtSink struct {
	sink  Sink
	close func(context.Context) error
	// credentials are the credential values the sink was built with (an
	// API key, a token), for the allowlist's fingerprint check before
	// every send of an administrator or project sink. The builder that
	// reads a record's secrets sets them (E4.3a); without them a target
	// that pins credential fingerprints refuses the send (fail closed).
	credentials [][]byte
	// pseudonymKeys are the record's own pseudonym keys (an administrator
	// sink's sealed pseudonym_key); nil uses the operator key files.
	pseudonymKeys PseudonymKeySource
}

// SinkFactory builds sinks from records and caches them by (id, version).
type SinkFactory struct {
	// Pipeline is what every sink runs through (Wrap).
	Pipeline PipelineConfig
	// Identity wraps a raw sink in its record's identity mode (E0.9a), with
	// the record's own pseudonym keys (nil: the operator key files); nil
	// leaves it as it is.
	Identity func(sink Sink, own PseudonymKeySource) Sink
	// Environment are the raw sinks of the ELITEA_AUDIT_EXPORT_* variables,
	// built once at boot, by name. A record of an environment sink this
	// replica does not configure is not served by it.
	Environment map[string]Sink
	// Targets is the operator allowlist of sink targets (E4.2), read at
	// every send: an administrator or project record is built behind
	// a TargetCheckedSink (TargetChecked), so a change to the list applies
	// to it. Nil refuses every such record (an empty list: only operator
	// sinks).
	Targets func() TargetPolicy
	// SecretsDir is where the operator sinks' secret files are mounted.
	SecretsDir string
	// Secrets opens an administrator sink's sealed secrets (E4.3a); nil
	// leaves every such record unavailable (its events wait).
	Secrets        SinkSecretOpener
	ServiceVersion string
	Logger         *slog.Logger
	// Now is the clock of the retirement delay (tests).
	Now func() time.Time
	// build replaces buildRaw (tests).
	build func(ctx context.Context, record StoredSink) (builtSink, error)

	mu      sync.Mutex
	cache   map[string]cachedSink
	retired []retiredSink
}

type cachedSink struct {
	version int64
	sink    Sink
	close   func(context.Context) error
	// failedAt is when the build failed (zero: built). A failed record is
	// built again once rebuildFailedAfter has passed, so a secret file that
	// came back is picked up without a change of the record.
	failedAt time.Time
}

// rebuildFailedAfter is how long a record that could not be built waits
// before the next attempt: often enough to recover within a minute, rarely
// enough not to log a failure on every pass.
const rebuildFailedAfter = 30 * time.Second

type retiredSink struct {
	at    time.Time
	close func(context.Context) error
}

// retireDelay is how long a replaced instance stays open: a relay of another
// stream may still be sending through it. Past it, the instance is closed.
const retireDelay = 2*DefaultExportTimeout + 30*time.Second

// For returns the sinks of records, in order, building only what changed,
// and retires the instances of records no longer listed.
func (f *SinkFactory) For(ctx context.Context, records []StoredSink) []Sink {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	if f.cache == nil {
		f.cache = map[string]cachedSink{}
	}
	listed := make(map[string]bool, len(records))
	out := make([]Sink, 0, len(records))
	for _, record := range records {
		listed[record.ID] = true
		if cached, ok := f.cache[record.ID]; ok && cached.version == record.Version &&
			(cached.failedAt.IsZero() || now.Sub(cached.failedAt) < rebuildFailedAfter) {
			if cached.sink != nil {
				out = append(out, cached.sink)
			}
			continue
		}
		if cached, ok := f.cache[record.ID]; ok {
			f.retire(now, cached)
		}
		entry := f.buildEntry(ctx, record, now)
		f.cache[record.ID] = entry
		if entry.sink != nil {
			out = append(out, entry.sink)
		}
	}
	for id, cached := range f.cache {
		if !listed[id] {
			f.retire(now, cached)
			delete(f.cache, id)
		}
	}
	if err := f.closeRetired(ctx, now, false); err != nil {
		f.logger().Warn("auditexport: closing a replaced export sink failed", "err", err)
	}
	return out
}

// buildEntry builds and wraps one record. An environment record this
// replica does not configure gives no sink; a record that cannot be built
// gives an unavailableSink.
func (f *SinkFactory) buildEntry(ctx context.Context, record StoredSink, now time.Time) cachedSink {
	build := f.build
	if build == nil {
		build = f.buildRaw
	}
	raw, err := build(ctx, record)
	if errors.Is(err, errNotConfiguredHere) {
		return cachedSink{version: record.Version}
	}
	var failedAt time.Time
	if err != nil {
		f.logger().Error("auditexport: an export sink cannot be built; it receives nothing, its events stay pending, and the build is tried again",
			"sink", record.Name, "type", record.Type, "version", record.Version, "retry_after", rebuildFailedAfter, "err", err)
		raw = builtSink{sink: unavailableSink{name: record.Name, err: err}}
		failedAt = now
	}
	sink := raw.sink
	if TargetChecked(record.Origin) {
		sink = TargetCheckedSink{Sink: sink, Policy: f.targets, Target: TargetSink{
			Origin: record.Origin, Type: record.Type, Target: record.Target, AuthMode: record.AuthMode, Options: record.Options,
			Credentials: raw.credentials,
		}}
	}
	if f.Identity != nil {
		own := raw.pseudonymKeys
		if own == nil && record.Origin != SinkOriginOperator {
			// A record whose build failed still never reads the operator
			// key files: its own keys are sealed in it.
			own = sealedKeySource{sink: record.Name}
		}
		sink = f.Identity(sink, own)
	}
	pipeline := f.Pipeline
	// The record's back-off cap (options.max_backoff, E4.16).
	pipeline.MaxBackoff = SinkMaxBackoff(record.Options)
	return cachedSink{version: record.Version, sink: Wrap(sink, pipeline), close: raw.close, failedAt: failedAt}
}

func (f *SinkFactory) retire(now time.Time, cached cachedSink) {
	if cached.close != nil {
		f.retired = append(f.retired, retiredSink{at: now, close: cached.close})
	}
}

// closeRetired closes the retired instances past the delay, or all of them.
func (f *SinkFactory) closeRetired(ctx context.Context, now time.Time, all bool) error {
	var errs []error
	kept := f.retired[:0]
	for _, r := range f.retired {
		if !all && now.Sub(r.at) < retireDelay {
			kept = append(kept, r)
			continue
		}
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		errs = append(errs, r.close(closeCtx))
		cancel()
	}
	f.retired = kept
	return errors.Join(errs...)
}

// Close closes every instance the factory built. The environment sinks are
// closed by their owner (Service.Close).
func (f *SinkFactory) Close(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, cached := range f.cache {
		f.retire(f.now(), cached)
		delete(f.cache, id)
	}
	return f.closeRetired(ctx, f.now(), true)
}

// targets is the current allowlist; none without Targets.
func (f *SinkFactory) targets() TargetPolicy {
	if f.Targets == nil {
		return TargetPolicy{}
	}
	return f.Targets()
}

func (f *SinkFactory) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *SinkFactory) logger() *slog.Logger {
	if f.Logger != nil {
		return f.Logger
	}
	return slog.Default()
}

// errNotConfiguredHere: an environment record whose variables this replica
// does not set.
var errNotConfiguredHere = errors.New("environment sink not configured on this replica")

// buildRaw is the type switch over the registry.
func (f *SinkFactory) buildRaw(ctx context.Context, record StoredSink) (builtSink, error) {
	if record.environment() {
		sink, ok := f.Environment[record.Name]
		if !ok {
			return builtSink{}, errNotConfiguredHere
		}
		return builtSink{sink: sink}, nil // closed by Service.Close
	}
	if record.Origin != SinkOriginOperator {
		return f.buildSealed(ctx, record)
	}
	def := record.Definition()
	if err := checkDefinition(&def); err != nil {
		return builtSink{}, err
	}
	switch def.Type {
	case SinkTypeOTLP:
		return f.buildOTLP(ctx, def)
	case SinkTypeWebhook:
		return f.buildWebhook(def)
	case SinkTypeSyslog:
		return f.buildSyslog(def)
	default:
		return builtSink{}, fmt.Errorf("sink type %q has no builder", def.Type)
	}
}

func (f *SinkFactory) buildOTLP(ctx context.Context, def SinkDefinition) (builtSink, error) {
	headers, err := readHeadersFileAt(secretPath(f.SecretsDir, def, OptionHeadersFile), fmt.Sprintf("sink %q %s", def.Name, OptionHeadersFile))
	if err != nil {
		return builtSink{}, err
	}
	return f.newOTLPSink(ctx, def, headers, false)
}

// newOTLPSink builds an OTLP sink. guarded dials through the audit export
// egress guard (an administrator sink: the target was checked against the
// allowlist by host, the guard checks every address it resolves to).
func (f *SinkFactory) newOTLPSink(ctx context.Context, def SinkDefinition, headers map[string]string, guarded bool) (builtSink, error) {
	protocol := observability.LogsProtocol(optionString(def.Options, OptionProtocol))
	if protocol == "" {
		protocol = observability.LogsProtocolHTTP
	}
	cfg := observability.LogsConfig{
		ServiceName: "elitea-main", ServiceVersion: f.ServiceVersion,
		Endpoint: def.Target, Protocol: protocol, Headers: headers,
	}
	if guarded {
		allowlist := optionStrings(def.Options, OptionEgressAllowlist)
		client, err := guardedClient(allowlist)
		if err != nil {
			return builtSink{}, fmt.Errorf("sink %q: options.%s: %w", def.Name, OptionEgressAllowlist, err)
		}
		dialer, err := guardedDialer(allowlist)
		if err != nil {
			return builtSink{}, fmt.Errorf("sink %q: options.%s: %w", def.Name, OptionEgressAllowlist, err)
		}
		if protocol == observability.LogsProtocolGRPC {
			cfg.Dialer = func(ctx context.Context, addr string) (net.Conn, error) { return dialer.DialContext(ctx, "tcp", addr) }
		} else {
			cfg.HTTPClient = client
		}
	}
	exporter, err := observability.NewLogsExporter(ctx, cfg)
	if err != nil {
		return builtSink{}, fmt.Errorf("sink %q: %w", def.Name, err)
	}
	sink, err := NewOTLPSink(exporter)
	if err != nil {
		_ = exporter.Shutdown(ctx)
		return builtSink{}, err
	}
	return builtSink{sink: named(sink, def.Name), close: exporter.Shutdown}, nil
}

func (f *SinkFactory) buildWebhook(def SinkDefinition) (builtSink, error) {
	var (
		creds       WebhookCredentials
		credentials [][]byte
	)
	for _, key := range fileReadsOf(def).required {
		path := secretPath(f.SecretsDir, def, key)
		if path == "" {
			return builtSink{}, fmt.Errorf("sink %q: %s is required for authMode %s", def.Name, key, def.AuthMode)
		}
		switch key {
		case OptionKeysFile:
			keys, err := FileKeySource(path, nil)
			if err != nil {
				return builtSink{}, fmt.Errorf("sink %q: %s: %w", def.Name, OptionKeysFile, err)
			}
			creds.Keys = keys
		case OptionHeadersFile:
			headers, err := FileStaticHeaderSource(path, fmt.Sprintf("sink %q %s", def.Name, OptionHeadersFile), nil)
			if err != nil {
				return builtSink{}, err
			}
			creds.Headers = headers
			// The values at build time, for the allowlist's credential
			// fingerprints. A rotated file bumps nothing: the record of an
			// operator sink is not allowlist-checked (TargetChecked).
			current, err := headers(context.Background())
			if err != nil {
				return builtSink{}, err
			}
			credentials = append(credentials, staticHeaderCredentials(current)...)
		case OptionHECTokenFile:
			token, err := FileHECTokenSource(path, fmt.Sprintf("sink %q %s", def.Name, OptionHECTokenFile), nil)
			if err != nil {
				return builtSink{}, err
			}
			creds.HECToken = token
			current, err := token(context.Background())
			if err != nil {
				return builtSink{}, err
			}
			credentials = append(credentials, []byte(current.Reveal()))
		}
	}
	client, err := guardedClient(optionStrings(def.Options, OptionEgressAllowlist))
	if err != nil {
		return builtSink{}, fmt.Errorf("sink %q: options.%s: %w", def.Name, OptionEgressAllowlist, err)
	}
	if def.AuthMode == AuthModeOAuth2 {
		oauth, err := f.operatorOAuth2Config(def, client)
		if err != nil {
			return builtSink{}, err
		}
		creds.OAuth2 = oauth
	}
	authenticators, err := WebhookAuthenticators(def.AuthMode, creds)
	if err != nil {
		return builtSink{}, fmt.Errorf("sink %q: %w", def.Name, err)
	}
	cfg, err := webhookConfigOf(def, creds, authenticators, client)
	if err != nil {
		return builtSink{}, err
	}
	sink, err := NewWebhookSink(cfg)
	if err != nil {
		return builtSink{}, err
	}
	return builtSink{sink: named(sink, def.Name), credentials: credentials}, nil
}

// operatorOAuth2Config is the OAuth2 configuration of an operator sink:
// its client secret or key from the mounted Secret (read again at most
// every 30 seconds), or its federated token file (read at every token
// request).
func (f *SinkFactory) operatorOAuth2Config(def SinkDefinition, client *http.Client) (*OAuth2Config, error) {
	opts, err := oauth2Options(def.Options)
	if err != nil {
		return nil, fmt.Errorf("sink %q: %w", def.Name, err)
	}
	cfg := &OAuth2Config{Options: opts, Client: client}
	switch opts.ClientAuth {
	case OAuth2ClientSecret:
		label := fmt.Sprintf("sink %q %s", def.Name, OptionOAuth2SecretFile)
		cfg.Credentials.Secret, err = FileOAuthClientSecret(secretPath(f.SecretsDir, def, OptionOAuth2SecretFile), label, nil)
	case OAuth2ClientAssertionCert:
		label := fmt.Sprintf("sink %q %s", def.Name, OptionOAuth2KeyFile)
		cfg.Credentials.Key, err = FileClientKey(secretPath(f.SecretsDir, def, OptionOAuth2KeyFile), label, nil)
	}
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

// webhookConfigOf is the WebhookConfig of a checked record definition.
func webhookConfigOf(def SinkDefinition, creds WebhookCredentials, authenticators []Authenticator, client *http.Client) (WebhookConfig, error) {
	cfg := WebhookConfig{
		URL: def.Target, Keys: creds.Keys, Authenticators: authenticators, Client: client, BatchSize: 100,
		Format: def.Format, Framing: def.Framing,
	}
	if def.MaxBatchBytes != nil {
		cfg.MaxBatchBytes = *def.MaxBatchBytes
	}
	if def.Format == FormatSplunkHEC {
		hec, err := hecOptions(def.Options)
		if err != nil {
			return WebhookConfig{}, fmt.Errorf("sink %q: %w", def.Name, err)
		}
		cfg.HEC = &hec
	}
	return cfg, nil
}

// guardedClient is the webhook's HTTP client: every dial through the egress
// guard, no redirect followed (a redirect could carry the signed body to a
// destination the allowlist never saw; it is a transient failure).
func guardedClient(allowlist []string) (*http.Client, error) {
	parsed, err := egress.ParseAllowlist(allowlist)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Transport:     egress.NewForSurface(egress.SurfaceAuditExport, parsed).RoundTripper(),
		Timeout:       DefaultExportTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

// guardedDialer is the dialer of a stream sink type (syslog, E4.5): the
// same guard as guardedClient, as a DialContext for TCP and TLS.
func guardedDialer(allowlist []string) (*egress.Guard, error) {
	parsed, err := egress.ParseAllowlist(allowlist)
	if err != nil {
		return nil, err
	}
	return egress.NewForSurface(egress.SurfaceAuditExport, parsed), nil
}

// recordNamedSink gives a raw sink its record's name: OTLPSink and WebhookSink
// name themselves after their type, which is the name of the environment
// sinks only.
type recordNamedSink struct {
	Sink
	name string
}

func (n recordNamedSink) Name() string { return n.name }

func named(sink Sink, name string) Sink {
	if sink.Name() == name {
		return sink
	}
	return recordNamedSink{Sink: sink, name: name}
}

// unavailableSink stands for a record that cannot be built: every Send is
// a transient failure, so nothing is settled, dead-lettered or skipped.
type unavailableSink struct {
	name string
	err  error
}

func (u unavailableSink) Name() string { return u.name }
func (u unavailableSink) Send(context.Context, []Event) error {
	return fmt.Errorf("sink %s is unavailable: %w", u.name, u.err)
}

// SinkSet is the SinkProvider of a running export.
type SinkSet struct {
	Source  SinkSource
	Factory *SinkFactory
	// Sync makes the operator records match this replica's configuration;
	// nil syncs nothing (tests).
	Sync func(ctx context.Context, boot bool) error
	// SyncInterval bounds how often Sinks re-runs Sync. Default
	// DefaultInterval.
	SyncInterval time.Duration
	Logger       *slog.Logger

	mu       sync.Mutex
	lastSync time.Time
	// bootPending is set when the boot sync found the export's tables not
	// migrated yet: the next pass runs the boot sync again.
	bootPending bool
}

// notMigrated reports whether err is a missing table or schema: a database
// the migrations have not reached yet (SQLSTATE 42P01, 3F000).
func notMigrated(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}

// Boot runs the boot sync: an error refuses the boot. A database without
// the export's tables (a start before the migrations ran) is not refused:
// the boot sync is run again at each pass until it succeeds, and until then
// every pass fails, so nothing is delivered and the backlog shows it. Any
// other error refuses the boot.
func (s *SinkSet) Boot(ctx context.Context) error {
	if s.Sync == nil {
		return nil
	}
	if err := s.Sync(ctx, true); err != nil {
		if !notMigrated(err) {
			return err
		}
		// An error, not a warning: in a deployment that migrates first this
		// means the migrations did not run. Every pass then fails with the
		// same cause in its log, and the export backlog alert fires.
		s.logger().Error("audit export: the sink tables do not exist yet; nothing is delivered until the migrations create them", "err", err)
		s.mu.Lock()
		s.bootPending = true
		s.mu.Unlock()
		return nil
	}
	s.mu.Lock()
	s.lastSync = time.Now()
	s.mu.Unlock()
	return nil
}

func (s *SinkSet) logger() *slog.Logger {
	if s.Logger == nil {
		return slog.Default()
	}
	return s.Logger
}

// syncDue answers whether this pass syncs, and whether that sync is the
// boot sync a start before the migrations left pending.
func (s *SinkSet) syncDue() (due, boot bool) {
	interval := s.SyncInterval
	if interval <= 0 {
		interval = DefaultInterval
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bootPending {
		return true, true
	}
	due = time.Since(s.lastSync) >= interval
	if due {
		s.lastSync = time.Now()
	}
	return due, false
}

// Sinks implements SinkProvider: the operator records are re-asserted (a
// replica of the previous release, during a rolling upgrade, prunes the
// records it does not know), then the enabled records are read and built.
func (s *SinkSet) Sinks(ctx context.Context) ([]Sink, error) {
	if s.Sync != nil {
		if due, boot := s.syncDue(); due {
			if err := s.Sync(ctx, boot); err != nil {
				s.mu.Lock()
				s.lastSync = time.Time{}
				s.mu.Unlock()
				return nil, fmt.Errorf("audit export: sync the operator sink records: %w", err)
			}
			if boot {
				s.mu.Lock()
				s.bootPending = false
				s.lastSync = time.Now()
				s.mu.Unlock()
			}
		}
	}
	records, err := s.Source.EnabledSinks(ctx)
	if err != nil {
		return nil, err
	}
	return s.Factory.For(ctx, records), nil
}

// Close closes every built instance.
func (s *SinkSet) Close(ctx context.Context) error { return s.Factory.Close(ctx) }

// sinkNames lists the names of sinks.
func sinkNames(sinks []Sink) []string {
	names := make([]string, len(sinks))
	for i, s := range sinks {
		names[i] = s.Name()
	}
	return names
}

// ErrSinkNameTaken refuses a boot whose operator sink takes the name of a
// record of another origin.
var ErrSinkNameTaken = errors.New("audit export sink name is taken by another sink")

// operatorSync is the configuration the operator records follow.
type operatorSync struct {
	db TxBeginner
	// defaults reads the deployment default identity mode, outside the
	// transaction: a missing configuration table must not abort it.
	defaults RowQuerier
	// environment are the configured environment sinks (name to type).
	environment map[string]string
	file        OperatorSinks

	mu sync.Mutex
	// booted is the stamp this replica's boot sync wrote to
	// audit_export_operator_boot.
	booted time.Time
}

// stampBootSQL records this boot as the latest operator sync.
const stampBootSQL = `
INSERT INTO elitea_runtime.audit_export_operator_boot (singleton, booted_at)
VALUES (true, clock_timestamp())
ON CONFLICT (singleton) DO UPDATE SET booted_at = EXCLUDED.booted_at
RETURNING booted_at`

// latestBootSQL reads the latest boot stamp.
const latestBootSQL = `SELECT booted_at FROM elitea_runtime.audit_export_operator_boot WHERE singleton`

// takenNamesSQL finds the names of records of another origin ($1 names).
const takenNamesSQL = `
SELECT name, origin FROM elitea_runtime.audit_export_sinks
 WHERE name = ANY($1::text[]) AND origin <> 'operator'
 ORDER BY name`

// upsertEnvironmentSinkSQL keeps an environment sink's record ($1 name, $2
// type, $3 auth mode). A new record takes seeded_fresh from the install
// fact (0305). At boot a record the prune disabled is enabled again, by
// enableSinksSQL (the app role has no UPDATE of enabled, shared 0392).
const upsertEnvironmentSinkSQL = `
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, enabled, seeded_fresh, auth_mode)
VALUES ($1, $2, 'operator', true, coalesce((SELECT fresh FROM elitea_runtime.audit_export_install), false), $3)
ON CONFLICT (name) DO NOTHING`

// upsertOperatorSinkSQL keeps a sinks-file record ($1 name, $2 type, $3
// target, $4 format, $5 framing, $6 max_batch_bytes, $7 auth_mode, $8
// options, $9 identity mode for a new record, $10 the stated identity mode
// or NULL, $11 the stated signal switch or NULL, $12 whether the entry
// states a filter, $13-$17 that filter: sources, minimum severity,
// categories, projects, types; $18 the stated content level or NULL;
// E4.1b). An unstated filter or content level leaves the record's as it
// is, each on its own; a new record then takes the column defaults
// (minimum severity low, metadata). A changed
// definition bumps the version (trigger of 0371); an unchanged one writes
// nothing. A mode or switch the entry does not state is left as the record
// has it. seeded_fresh is false: a sink an operator adds is a new path out,
// so its signal switch is off until stated, on a fresh install too (the
// fresh-install default is the environment sinks' only).
const upsertOperatorSinkSQL = `
INSERT INTO elitea_runtime.audit_export_sinks
    (name, type, origin, enabled, seeded_fresh, target, format, framing, max_batch_bytes, auth_mode, options,
     identity_mode, signals_enabled,
     filter_sources, min_severity, filter_categories, filter_projects, filter_types, content_level)
VALUES ($1, $2, 'operator', true, false,
        $3, $4, $5, $6, $7, $8::jsonb, coalesce($10, $9), $11,
        CASE WHEN $12::boolean THEN $13::text[] END,
        CASE WHEN $12::boolean THEN $14::text ELSE 'low' END,
        CASE WHEN $12::boolean THEN $15::text[] END,
        CASE WHEN $12::boolean THEN $16::uuid[] END,
        CASE WHEN $12::boolean THEN $17::text[] END,
        coalesce($18::text, 'metadata'))
ON CONFLICT (name) DO UPDATE
   SET type = EXCLUDED.type, target = EXCLUDED.target, format = EXCLUDED.format, framing = EXCLUDED.framing,
       max_batch_bytes = EXCLUDED.max_batch_bytes, auth_mode = EXCLUDED.auth_mode, options = EXCLUDED.options,
       identity_mode = coalesce($10, audit_export_sinks.identity_mode),
       signals_enabled = coalesce($11, audit_export_sinks.signals_enabled),
       filter_sources = CASE WHEN $12::boolean THEN EXCLUDED.filter_sources ELSE audit_export_sinks.filter_sources END,
       min_severity = CASE WHEN $12::boolean THEN EXCLUDED.min_severity ELSE audit_export_sinks.min_severity END,
       filter_categories = CASE WHEN $12::boolean THEN EXCLUDED.filter_categories ELSE audit_export_sinks.filter_categories END,
       filter_projects = CASE WHEN $12::boolean THEN EXCLUDED.filter_projects ELSE audit_export_sinks.filter_projects END,
       filter_types = CASE WHEN $12::boolean THEN EXCLUDED.filter_types ELSE audit_export_sinks.filter_types END,
       content_level = coalesce($18::text, audit_export_sinks.content_level),
       updated_at = clock_timestamp()
 WHERE audit_export_sinks.origin = 'operator'
   AND ((audit_export_sinks.type, audit_export_sinks.target, audit_export_sinks.format, audit_export_sinks.framing,
         audit_export_sinks.max_batch_bytes, audit_export_sinks.auth_mode, audit_export_sinks.options)
        IS DISTINCT FROM
        (EXCLUDED.type, EXCLUDED.target, EXCLUDED.format, EXCLUDED.framing,
         EXCLUDED.max_batch_bytes, EXCLUDED.auth_mode, EXCLUDED.options)
        OR ($10::text IS NOT NULL AND audit_export_sinks.identity_mode IS DISTINCT FROM $10::text)
        OR ($11::boolean IS NOT NULL AND audit_export_sinks.signals_enabled IS DISTINCT FROM $11::boolean)
        OR ($12::boolean AND (coalesce(audit_export_sinks.filter_sources, '{}'), audit_export_sinks.min_severity,
                              coalesce(audit_export_sinks.filter_categories, '{}'), coalesce(audit_export_sinks.filter_projects, '{}'),
                              coalesce(audit_export_sinks.filter_types, '{}'))
             IS DISTINCT FROM (coalesce($13::text[], '{}'), $14::text, coalesce($15::text[], '{}'), coalesce($16::uuid[], '{}'),
                               coalesce($17::text[], '{}')))
        OR ($18::text IS NOT NULL AND audit_export_sinks.content_level IS DISTINCT FROM $18::text))`

// names lists every operator sink this configuration defines.
func (o *operatorSync) names() []string {
	names := make([]string, 0, len(o.environment)+len(o.file.Sinks))
	for name := range o.environment {
		names = append(names, name)
	}
	slices.Sort(names)
	return append(names, o.file.Names()...)
}

// run makes the operator records match the configuration in one
// transaction that holds the sink-records lock exclusively (the prune's
// lock, see sinkRecordsLockKey): it refuses a name another origin holds,
// upserts the environment and sinks-file records, and retires the operator
// records no longer defined (retireOperatorSinks: deleted with their positions,
// or kept disabled while dead letters name them).
//
// The boot sync always runs and stamps audit_export_operator_boot. A later
// sync runs only on the replica whose stamp is the latest: in a rollout
// that is the newest configuration, and a replica still on the previous
// configuration (or the previous release, which prunes on every pass) does
// not undo it. A replica that is not the latest serves the records as they
// are.
func (o *operatorSync) run(ctx context.Context, boot bool, logger *slog.Logger) error {
	names := o.names()
	deploymentDefault := IdentityPseudonymous
	if len(o.file.Sinks) > 0 && o.defaults != nil {
		mode, err := DeploymentDefaultIdentityMode(ctx, o.defaults)
		if err != nil {
			return err
		}
		deploymentDefault = mode
	}
	tx, err := o.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, sinkRecordsLockKey); err != nil {
		return err
	}
	o.mu.Lock()
	booted := o.booted
	o.mu.Unlock()
	var stamp time.Time
	if boot {
		if err := tx.QueryRow(ctx, stampBootSQL).Scan(&stamp); err != nil {
			return fmt.Errorf("stamp the operator sink sync: %w", err)
		}
	} else {
		err := tx.QueryRow(ctx, latestBootSQL).Scan(&stamp)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !stamp.Equal(booted)) {
			return nil // another replica booted later: its configuration is the newer one
		}
		if err != nil {
			return fmt.Errorf("read the operator sink sync stamp: %w", err)
		}
	}
	rows, err := tx.Query(ctx, takenNamesSQL, names)
	if err != nil {
		return err
	}
	type taken struct{ name, origin string }
	clashes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (taken, error) {
		var t taken
		return t, row.Scan(&t.name, &t.origin)
	})
	if err != nil {
		return err
	}
	if len(clashes) > 0 {
		parts := make([]string, len(clashes))
		for i, c := range clashes {
			parts[i] = fmt.Sprintf("%q (an %s sink)", c.name, c.origin)
		}
		return fmt.Errorf("%w: %s lists %s; rename the entry", ErrSinkNameTaken, EnvSinksFile, strings.Join(parts, ", "))
	}
	for name, typ := range o.environment {
		auth := AuthModeHMAC
		if typ == SinkTypeOTLP {
			auth = AuthModeHeaders
		}
		if _, err := tx.Exec(ctx, upsertEnvironmentSinkSQL, name, typ, auth); err != nil {
			return fmt.Errorf("environment sink %q: %w", name, err)
		}
		if boot {
			if _, err := tx.Exec(ctx, enableSinksSQL, []string{name}); err != nil {
				return fmt.Errorf("environment sink %q: enable: %w", name, err)
			}
		}
	}
	for _, def := range o.file.Sinks {
		if err := upsertOperatorSink(ctx, tx, def, deploymentDefault, boot); err != nil {
			return fmt.Errorf("%s sink %q: %w", EnvSinksFile, def.Name, err)
		}
	}
	deleted, disabled, released, err := retireOperatorSinks(ctx, tx, names)
	if err != nil {
		return fmt.Errorf("retire the operator sinks no longer configured: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if boot {
		o.mu.Lock()
		o.booted = stamp
		o.mu.Unlock()
	}
	if deleted+disabled+released > 0 {
		logger.Info("auditexport: retired the records of operator sinks no longer configured",
			"deleted", deleted, "disabled_with_dead_letters", disabled, "positions_released", released)
	}
	return nil
}

func upsertOperatorSink(ctx context.Context, tx pgx.Tx, def SinkDefinition, deploymentDefault string, boot bool) error {
	options, err := json.Marshal(def.Options)
	if err != nil {
		return err
	}
	newMode, err := DefaultIdentityMode(SinkOriginOperator, def.Name, deploymentDefault, "")
	if err != nil {
		return err
	}
	var stated *string
	if def.IdentityMode != "" {
		stated = &def.IdentityMode
	}
	if err := checkPseudonymName(ctx, tx, def, newMode); err != nil {
		return err
	}
	filter := DefaultStoredFilter()
	if def.Filter != nil {
		filter = *def.Filter
	}
	var level *string
	if def.ContentLevel != "" {
		level = &def.ContentLevel
	}
	if _, err = tx.Exec(ctx, upsertOperatorSinkSQL, def.Name, def.Type, def.Target, def.Format, def.Framing,
		def.MaxBatchBytes, def.AuthMode, string(options), newMode, stated, def.SignalsEnabled,
		def.Filter != nil, filter.Sources, filter.MinSeverity, filter.Categories, filter.Projects, filter.Types, level); err != nil {
		return err
	}
	if !boot {
		return nil
	}
	// At boot a record the prune disabled is enabled again, through the
	// owner function (the app role has no UPDATE of enabled, shared 0392).
	_, err = tx.Exec(ctx, enableSinksSQL, []string{def.Name})
	return err
}

// currentModeSQL reads an existing record's identity mode ($1 name).
const currentModeSQL = `SELECT identity_mode FROM elitea_runtime.audit_export_sinks WHERE name = $1 AND origin = 'operator'`

// checkPseudonymName refuses a sinks-file entry that would be pseudonymous
// (stated, the deployment default for a new record, or the mode an existing
// record has) under a name its pseudonym key file cannot carry: such a sink
// could never send.
func checkPseudonymName(ctx context.Context, tx pgx.Tx, def SinkDefinition, newMode string) error {
	if pseudonymKeyNameRe.MatchString(def.Name) {
		return nil
	}
	mode := def.IdentityMode
	if mode == "" {
		err := tx.QueryRow(ctx, currentModeSQL, def.Name).Scan(&mode)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			mode = newMode
		case err != nil:
			return err
		}
	}
	if mode != IdentityPseudonymous {
		return nil
	}
	return fmt.Errorf("%w: the sink would be pseudonymous (the deployment default identity mode or its record), and a pseudonymous sink's name must be lower-case letters and digits only, so that its pseudonym key file can be named after it: rename the entry or set identityMode: identified", ErrInvalidConfig)
}
