package securitysignal

// The boot configuration of the security signal store (ADR-0058 decision 8,
// story E0.10b, issue 2635): the environment variables the chart's
// main.securitySignals block renders into Main's ConfigMap.
//
// Precedence: the chart value is the boot default. The `security_signals`
// platform section (E0.10a, signalconfig) wins over it for a key once that
// key is saved there. The request-path budgets, the aggregation table, the
// row caps, the sweepers and the ledger address delay have no section key:
// the chart value is the value.
//
// An empty or unset variable means the code default. A value that is not
// well formed or is outside its bounds fails the start with an error that
// names the variable and the chart key (ConfigFromEnv): the process never
// starts with a silently clamped value. Nothing here is read again while a
// replica runs, so a bad value can only stop a start, never crash a replica.

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SecurityContactEnv is the out-of-band security contact address
// (main.securitySignals.securityContact); unset or empty: no contact mail.
const SecurityContactEnv = "ELITEA_SECURITY_SIGNALS_SECURITY_CONTACT"

// The environment variables of the boot configuration. Each is set by the
// chart key named in its comment (deploy/helm/elitea values main.securitySignals).
const (
	// EnabledEnv is the store switch (enabled): "true" or "false".
	EnabledEnv = "ELITEA_SECURITY_SIGNALS_ENABLED"
	// EnabledCategoriesEnv lists the recorded categories, comma separated
	// (enabledCategories); empty is every category. It must name platform.
	EnabledCategoriesEnv = "ELITEA_SECURITY_SIGNALS_ENABLED_CATEGORIES"
	// NoticeShowControlNameEnv is the boot default of the section key
	// notice_show_control_name (noticeShowControlName): "true" lets a chat
	// blocked notice name the control's administrator-chosen name.
	NoticeShowControlNameEnv = "ELITEA_SECURITY_SIGNALS_NOTICE_SHOW_CONTROL_NAME"
	// CoalescingWindowEnv is the coalescing window in whole seconds
	// (coalescingWindowSeconds).
	CoalescingWindowEnv = "ELITEA_SECURITY_SIGNALS_COALESCING_WINDOW_SECONDS"
	// ContentLevelCeilingEnv is the content level ceiling
	// (contentLevelCeiling).
	ContentLevelCeilingEnv = "ELITEA_SECURITY_SIGNALS_CONTENT_LEVEL_CEILING"
	// DefaultIdentityModeEnv is the default identity mode of a new platform
	// sink (defaultIdentityMode).
	DefaultIdentityModeEnv = "ELITEA_SECURITY_SIGNALS_DEFAULT_IDENTITY_MODE"
	// AddressTruncationEnv is the export form of an address
	// (addressTruncation.export).
	AddressTruncationEnv = "ELITEA_SECURITY_SIGNALS_ADDRESS_TRUNCATION"
	// AddressLedgerDelayEnv is how long the clear client key stays in the
	// ledger before the address sweeper truncates it, a Go duration (the
	// chart renders addressTruncation.ledgerDelayHours as "<n>h").
	AddressLedgerDelayEnv = "ELITEA_SECURITY_SIGNALS_ADDRESS_LEDGER_DELAY"
	// AddressSweepIntervalEnv is the address sweeper's interval, a Go
	// duration (addressTruncation.sweepIntervalSeconds, rendered "<n>s").
	AddressSweepIntervalEnv = "ELITEA_SECURITY_SIGNALS_ADDRESS_SWEEP_INTERVAL"
	// AddressSweepBatchEnv is the rows one address sweep statement takes
	// (addressTruncation.sweepBatch).
	AddressSweepBatchEnv = "ELITEA_SECURITY_SIGNALS_ADDRESS_SWEEP_BATCH"
	// AuthenticatedBudgetEnv and PreAuthBudgetEnv are the request-path
	// buffer budgets (buffer.authenticatedBudget, buffer.preAuthBudget).
	AuthenticatedBudgetEnv = "ELITEA_SECURITY_SIGNALS_AUTHENTICATED_BUDGET"
	PreAuthBudgetEnv       = "ELITEA_SECURITY_SIGNALS_PREAUTH_BUDGET"
	// PreAuthTableSizeEnv and PreAuthPrefixKeysEnv size the
	// pre-authentication aggregation table (preAuthAggregation.tableSize,
	// preAuthAggregation.prefixKeys).
	PreAuthTableSizeEnv  = "ELITEA_SECURITY_SIGNALS_PREAUTH_TABLE_SIZE"
	PreAuthPrefixKeysEnv = "ELITEA_SECURITY_SIGNALS_PREAUTH_PREFIX_KEYS"
	// RowCapPerKeyEnv, RowCapPerPrefixEnv and RowCapKeysEnv are the ledger
	// row caps of pre-authentication signals (rowCaps.perKey,
	// rowCaps.perPrefix, rowCaps.trackedKeys).
	RowCapPerKeyEnv    = "ELITEA_SECURITY_SIGNALS_ROW_CAP_PER_KEY"
	RowCapPerPrefixEnv = "ELITEA_SECURITY_SIGNALS_ROW_CAP_PER_PREFIX"
	RowCapKeysEnv      = "ELITEA_SECURITY_SIGNALS_ROW_CAP_KEYS"
	// WindowSweepIntervalEnv and WindowSweepGraceEnv are the coalescing
	// window sweeper's interval and grace, Go durations
	// (windowSweeper.intervalSeconds, windowSweeper.graceSeconds, rendered
	// "<n>s").
	WindowSweepIntervalEnv = "ELITEA_SECURITY_SIGNALS_WINDOW_SWEEP_INTERVAL"
	WindowSweepGraceEnv    = "ELITEA_SECURITY_SIGNALS_WINDOW_SWEEP_GRACE"
	// ProjectSinksEnabledEnv is the boot default of the section key
	// project_sinks_enabled (projectSinks.enabled): "true" lets a project
	// administrator add export sinks of the project (E4.13a).
	ProjectSinksEnabledEnv = "ELITEA_SECURITY_SIGNALS_PROJECT_SINKS_ENABLED"
	// ProjectSinkIdentityCeilingEnv is the boot default of the section key
	// project_sink_identity_ceiling (projectSinks.identityCeiling).
	ProjectSinkIdentityCeilingEnv = "ELITEA_SECURITY_SIGNALS_PROJECT_SINK_IDENTITY_CEILING"
	// ProjectSinkContentCeilingEnv is the boot default of the section key
	// project_sink_content_ceiling (projectSinks.contentCeiling).
	ProjectSinkContentCeilingEnv = "ELITEA_SECURITY_SIGNALS_PROJECT_SINK_CONTENT_CEILING"
)

// The enumerations of the content level ceiling, the default identity mode
// and the address export form. signalconfig names the same values for the
// platform section.
const (
	ContentLevelMetadata  = "metadata"
	ContentLevelReference = "reference"
	ContentLevelExcerpt   = "excerpt"

	IdentityModeIdentified   = "identified"
	IdentityModePseudonymous = "pseudonymous"

	// AddressTruncated exports /24 of an IPv4 and /48 of an IPv6 address.
	AddressTruncated = "truncated"
	// AddressFull exports the client key as the ledger holds it.
	AddressFull = "full"
)

// ContentLevels, IdentityModes and AddressForms are the closed sets.
func ContentLevels() []string {
	return []string{ContentLevelMetadata, ContentLevelReference, ContentLevelExcerpt}
}

// IdentityModes is the closed set of the default identity mode.
func IdentityModes() []string { return []string{IdentityModeIdentified, IdentityModePseudonymous} }

// AddressForms is the closed set of the address export form.
func AddressForms() []string { return []string{AddressTruncated, AddressFull} }

// RequiredCategory is the category that cannot be switched off: it holds
// the floor types.
const RequiredCategory = "platform"

// SwitchableCategories are the categories enabled_categories can switch
// off: the taxonomy's categories when the key came into force (E0.15a,
// taxonomy 1.10.0), whether or not a type of each is registered yet.
//
// The section stores an allow-list, so a category absent from a saved list
// is off only when the save could have listed it. A category a later
// taxonomy adds was never offered to the administrator who saved: it stays
// on (RecordingSettings of signalconfig), and an older save never drops it
// silently. A release that adds a category and wants it switchable must
// make the section store which categories a save saw; until then it is
// recorded.
var SwitchableCategories = []string{"access", "content", "derived", "device", "egress", "platform", "resource", "sandbox", "tool"}

// KnownCategories are the switchable categories and every category of reg,
// sorted: the categories a save may list and the default enables.
func KnownCategories(reg *Registry) []string {
	out := slices.Clone(SwitchableCategories)
	for _, c := range Categories(reg) {
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

// Bounds of the boot configuration. Every bound is also in the chart's
// values.schema.json (main.securitySignals); TestChartSchemaHasTheGoBounds
// keeps the two equal.
const (
	MinCoalescingWindowSeconds = 10
	MaxCoalescingWindowSeconds = 3600

	// MinAddressLedgerDelay is the floor of the ledger address delay: the
	// ADR's longest rule window (one day). The delay is also never shorter
	// than the longest registered rule window (AddressSweeperConfig).
	MinAddressLedgerDelay = 24 * time.Hour
	MaxAddressLedgerDelay = 30 * 24 * time.Hour
	// DefaultAddressLedgerDelay is zero: automatic, the longest registered
	// rule window and at least MinAddressLedgerDelay. Only a delay the
	// operator set is checked against the longest rule window, so a later
	// rule with a longer window lengthens the default instead of refusing
	// the start of an install that set nothing.
	DefaultAddressLedgerDelay time.Duration = 0

	MinAddressSweepInterval     = time.Minute
	MaxAddressSweepInterval     = 24 * time.Hour
	DefaultAddressSweepInterval = 5 * time.Minute

	MinAddressSweepBatch     = 1
	MaxAddressSweepBatch     = 10000
	DefaultAddressSweepBatch = 500

	// MaxBufferBudget bounds a request-path budget (entries).
	MaxBufferBudget = 1 << 16

	MaxWindowSweepInterval = time.Minute
	MaxWindowSweepGrace    = 5 * time.Minute
)

// Config is the boot configuration, read and validated.
type Config struct {
	// Enabled is the store switch. False refuses every signal that is not
	// a floor type at ingest (IngesterConfig.StoreDisabled, ReasonStoreDisabled),
	// and the start-up digest (boot_digest.go, E0.15b #2641) raises
	// platform.control_disabled (store_disabled) when it goes off between
	// boots.
	Enabled bool
	// EnabledCategories are the boot default of the section key
	// enabled_categories, sorted, platform included.
	EnabledCategories []string
	// CoalescingWindow, ContentLevelCeiling, DefaultIdentityMode and
	// AddressTruncation are the boot defaults of the section keys of the
	// same names.
	CoalescingWindow    time.Duration
	ContentLevelCeiling string
	DefaultIdentityMode string
	AddressTruncation   string
	// NoticeShowControlName is the boot default of the section key
	// notice_show_control_name.
	NoticeShowControlName bool
	// ProjectSinksEnabled, ProjectSinkIdentityCeiling and
	// ProjectSinkContentCeiling are the boot defaults of the project sink
	// keys (E4.13a): off, pseudonymous and metadata by default.
	ProjectSinksEnabled        bool
	ProjectSinkIdentityCeiling string
	ProjectSinkContentCeiling  string
	// AddressLedgerDelay, AddressSweepInterval and AddressSweepBatch
	// configure the address sweeper.
	AddressLedgerDelay   time.Duration
	AddressSweepInterval time.Duration
	AddressSweepBatch    int
	// Buffer sizes the request-path buffer (budgets and aggregation table).
	AuthenticatedBudget int
	PreAuthBudget       int
	PreAuthAggregation  PreAuthAggregation
	// RowCaps are the ledger row caps of pre-authentication signals.
	RowCaps RowCaps
	// WindowSweepInterval and WindowSweepGrace configure the coalescing
	// window sweeper.
	WindowSweepInterval time.Duration
	WindowSweepGrace    time.Duration
}

// DefaultConfig is the boot configuration with nothing set.
func DefaultConfig() Config {
	return Config{
		Enabled:             true,
		EnabledCategories:   KnownCategories(Builtin()),
		CoalescingWindow:    DefaultWindow,
		ContentLevelCeiling: ContentLevelMetadata,
		DefaultIdentityMode: IdentityModeIdentified,
		AddressTruncation:   AddressTruncated,
		// A project sink is pseudonymous and metadata-only unless the
		// platform administrator raises its ceilings (decision 7).
		ProjectSinkIdentityCeiling: IdentityModePseudonymous,
		ProjectSinkContentCeiling:  ContentLevelMetadata,
		AddressLedgerDelay:         DefaultAddressLedgerDelay,
		AddressSweepInterval:       DefaultAddressSweepInterval,
		AddressSweepBatch:          DefaultAddressSweepBatch,
		AuthenticatedBudget:        DefaultAuthenticatedBudget,
		PreAuthBudget:              DefaultPreAuthBudget,
		PreAuthAggregation:         PreAuthAggregation{Size: DefaultPreAuthTableSize, PrefixKeys: DefaultPreAuthPrefixKeys},
		RowCaps:                    RowCaps{PerKey: DefaultRowCapPerKey, PerPrefix: DefaultRowCapPerPrefix, Keys: DefaultRowCapKeys},
		WindowSweepInterval:        DefaultSweepInterval,
		WindowSweepGrace:           DefaultSweepGrace,
	}
}

// Categories are the categories of reg, sorted.
func Categories(reg *Registry) []string {
	seen := map[string]bool{}
	for _, t := range reg.Types() {
		seen[t.Category()] = true
	}
	out := make([]string, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// ErrInvalidConfig wraps every refusal of ConfigFromEnv.
var ErrInvalidConfig = errors.New("security signal configuration is invalid")

// chartKeys names the chart key of each variable, for the error text.
var chartKeys = map[string]string{
	EnabledEnv:                    "main.securitySignals.enabled",
	EnabledCategoriesEnv:          "main.securitySignals.enabledCategories",
	NoticeShowControlNameEnv:      "main.securitySignals.noticeShowControlName",
	CoalescingWindowEnv:           "main.securitySignals.coalescingWindowSeconds",
	ContentLevelCeilingEnv:        "main.securitySignals.contentLevelCeiling",
	DefaultIdentityModeEnv:        "main.securitySignals.defaultIdentityMode",
	AddressTruncationEnv:          "main.securitySignals.addressTruncation.export",
	AddressLedgerDelayEnv:         "main.securitySignals.addressTruncation.ledgerDelayHours",
	AddressSweepIntervalEnv:       "main.securitySignals.addressTruncation.sweepIntervalSeconds",
	AddressSweepBatchEnv:          "main.securitySignals.addressTruncation.sweepBatch",
	AuthenticatedBudgetEnv:        "main.securitySignals.buffer.authenticatedBudget",
	PreAuthBudgetEnv:              "main.securitySignals.buffer.preAuthBudget",
	PreAuthTableSizeEnv:           "main.securitySignals.preAuthAggregation.tableSize",
	PreAuthPrefixKeysEnv:          "main.securitySignals.preAuthAggregation.prefixKeys",
	RowCapPerKeyEnv:               "main.securitySignals.rowCaps.perKey",
	RowCapPerPrefixEnv:            "main.securitySignals.rowCaps.perPrefix",
	RowCapKeysEnv:                 "main.securitySignals.rowCaps.trackedKeys",
	WindowSweepIntervalEnv:        "main.securitySignals.windowSweeper.intervalSeconds",
	WindowSweepGraceEnv:           "main.securitySignals.windowSweeper.graceSeconds",
	ProjectSinksEnabledEnv:        "main.securitySignals.projectSinks.enabled",
	ProjectSinkIdentityCeilingEnv: "main.securitySignals.projectSinks.identityCeiling",
	ProjectSinkContentCeilingEnv:  "main.securitySignals.projectSinks.contentCeiling",
}

// ConfigEnvNames are the variables ConfigFromEnv reads, sorted.
func ConfigEnvNames() []string {
	out := make([]string, 0, len(chartKeys))
	for name := range chartKeys {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// ChartKey is the chart key that sets the variable name, or "".
func ChartKey(name string) string { return chartKeys[name] }

// ConfigFromEnv reads the boot configuration through lookup. A nil lookup
// reads nothing (the defaults). The first refused value is the error; it
// names the variable and its chart key, never more of the value than the
// operator set.
func ConfigFromEnv(lookup func(string) (string, bool)) (Config, error) {
	cfg := DefaultConfig()
	if lookup == nil {
		return cfg, nil
	}
	r := envReader{lookup: lookup}
	cfg.Enabled = r.boolean(EnabledEnv, cfg.Enabled)
	cfg.EnabledCategories = r.categories(EnabledCategoriesEnv, cfg.EnabledCategories)
	cfg.NoticeShowControlName = r.boolean(NoticeShowControlNameEnv, cfg.NoticeShowControlName)
	cfg.CoalescingWindow = time.Duration(r.integer(CoalescingWindowEnv, int(cfg.CoalescingWindow/time.Second),
		MinCoalescingWindowSeconds, MaxCoalescingWindowSeconds)) * time.Second
	cfg.ContentLevelCeiling = r.enum(ContentLevelCeilingEnv, cfg.ContentLevelCeiling, ContentLevels())
	cfg.DefaultIdentityMode = r.enum(DefaultIdentityModeEnv, cfg.DefaultIdentityMode, IdentityModes())
	cfg.AddressTruncation = r.enum(AddressTruncationEnv, cfg.AddressTruncation, AddressForms())
	cfg.ProjectSinksEnabled = r.boolean(ProjectSinksEnabledEnv, cfg.ProjectSinksEnabled)
	cfg.ProjectSinkIdentityCeiling = r.enum(ProjectSinkIdentityCeilingEnv, cfg.ProjectSinkIdentityCeiling, IdentityModes())
	cfg.ProjectSinkContentCeiling = r.enum(ProjectSinkContentCeilingEnv, cfg.ProjectSinkContentCeiling, ContentLevels())
	cfg.AddressLedgerDelay = r.duration(AddressLedgerDelayEnv, cfg.AddressLedgerDelay, MinAddressLedgerDelay, MaxAddressLedgerDelay)
	cfg.AddressSweepInterval = r.duration(AddressSweepIntervalEnv, cfg.AddressSweepInterval, MinAddressSweepInterval, MaxAddressSweepInterval)
	cfg.AddressSweepBatch = r.integer(AddressSweepBatchEnv, cfg.AddressSweepBatch, MinAddressSweepBatch, MaxAddressSweepBatch)
	cfg.AuthenticatedBudget = r.integer(AuthenticatedBudgetEnv, cfg.AuthenticatedBudget, MinBufferBudget, MaxBufferBudget)
	cfg.PreAuthBudget = r.integer(PreAuthBudgetEnv, cfg.PreAuthBudget, MinBufferBudget, MaxBufferBudget)
	cfg.PreAuthAggregation.Size = r.integer(PreAuthTableSizeEnv, cfg.PreAuthAggregation.Size, MinPreAuthTableSize, MaxPreAuthTableSize)
	cfg.PreAuthAggregation.PrefixKeys = r.integer(PreAuthPrefixKeysEnv, cfg.PreAuthAggregation.PrefixKeys, 1, MaxPreAuthPrefixKeys)
	cfg.RowCaps.PerKey = r.integer(RowCapPerKeyEnv, cfg.RowCaps.PerKey, 1, MaxRowCapPerKey)
	cfg.RowCaps.PerPrefix = r.integer(RowCapPerPrefixEnv, cfg.RowCaps.PerPrefix, 1, MaxRowCapPerPrefix)
	cfg.RowCaps.Keys = r.integer(RowCapKeysEnv, cfg.RowCaps.Keys, MinRowCapKeys, MaxRowCapKeys)
	cfg.WindowSweepInterval = r.duration(WindowSweepIntervalEnv, cfg.WindowSweepInterval, MinSweepInterval, MaxWindowSweepInterval)
	cfg.WindowSweepGrace = r.durationFrom0(WindowSweepGraceEnv, cfg.WindowSweepGrace, MaxWindowSweepGrace)
	if r.err != nil {
		return Config{}, r.err
	}
	return cfg, nil
}

// envReader reads variables and keeps the first refusal.
type envReader struct {
	lookup func(string) (string, bool)
	err    error
}

// raw is the trimmed value, or "" when unset or blank.
func (r *envReader) raw(name string) string {
	v, _ := r.lookup(name)
	return strings.TrimSpace(v)
}

func (r *envReader) fail(name, format string, args ...any) {
	if r.err != nil {
		return
	}
	r.err = fmt.Errorf("%w: %s (chart key %s) %s", ErrInvalidConfig, name, chartKeys[name], fmt.Sprintf(format, args...))
}

func (r *envReader) boolean(name string, def bool) bool {
	switch v := r.raw(name); v {
	case "":
		return def
	case "true":
		return true
	case "false":
		return false
	default:
		r.fail(name, "must be true or false, and it is %q", clip(v))
		return def
	}
}

func (r *envReader) integer(name string, def, lo, hi int) int {
	v := r.raw(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		r.fail(name, "must be a whole number from %d to %d, and it is %q", lo, hi, clip(v))
		return def
	}
	if n < lo || n > hi {
		r.fail(name, "must be from %d to %d, and it is %d", lo, hi, n)
		return def
	}
	return n
}

func (r *envReader) duration(name string, def, lo, hi time.Duration) time.Duration {
	v := r.raw(name)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		r.fail(name, "must be a duration such as %q, and it is %q", lo.String(), clip(v))
		return def
	}
	if d < lo || d > hi {
		r.fail(name, "must be from %s to %s, and it is %s", lo, hi, d)
		return def
	}
	return d
}

// durationFrom0 is duration with a lower bound of zero (a negative value is
// refused, zero is allowed).
func (r *envReader) durationFrom0(name string, def, hi time.Duration) time.Duration {
	return r.duration(name, def, 0, hi)
}

func (r *envReader) enum(name, def string, allowed []string) string {
	v := r.raw(name)
	if v == "" {
		return def
	}
	if !slices.Contains(allowed, v) {
		r.fail(name, "must be one of %s, and it is %q", strings.Join(allowed, ", "), clip(v))
		return def
	}
	return v
}

func (r *envReader) categories(name string, def []string) []string {
	v := r.raw(name)
	if v == "" {
		return def
	}
	known := KnownCategories(Builtin())
	var out []string
	for _, part := range strings.Split(v, ",") {
		c := strings.TrimSpace(part)
		if !slices.Contains(known, c) {
			r.fail(name, "names %q, which is not a category; the categories are %s", clip(c), strings.Join(known, ", "))
			return def
		}
		if slices.Contains(out, c) {
			r.fail(name, "repeats %q", c)
			return def
		}
		out = append(out, c)
	}
	if !slices.Contains(out, RequiredCategory) {
		r.fail(name, "must include %q: it holds the floor types, which cannot be switched off", RequiredCategory)
		return def
	}
	sort.Strings(out)
	return out
}

// clip bounds a value quoted in an error.
func clip(v string) string {
	const limit = 64
	if len(v) > limit {
		return v[:limit] + "..."
	}
	return v
}
