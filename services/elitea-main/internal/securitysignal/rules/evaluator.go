package rules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// Override is an administrator's tuning of one rule (ADR-0058 E5.13a,
// #2415). A nil field keeps the code default; a field outside the bounds is
// ignored (with a log line) and the default kept. Enabled false switches the
// rule off: it counts and writes nothing, and it is still registered and
// listed. Nothing removes a rule.
type Override struct {
	Threshold     *int
	Window        *time.Duration
	MinConfidence *securitysignal.Confidence
	Enabled       *bool
	// Multiple is the baseline multiple of a rule with a Baseline
	// (derived.authn_spray); ignored for any other rule.
	Multiple *float64
}

// Overrides gives a rule's override. It is read for every signal a rule
// could count, so an implementation answers from memory (#2415 caches the
// rules table and drops the cache on save).
type Overrides interface {
	RuleOverride(ruleID string) (Override, bool)
}

// Settings are the tunable values of a rule.
type Settings struct {
	Threshold     int
	Window        time.Duration
	MinConfidence securitysignal.Confidence
	Enabled       bool
	// Multiple is the baseline multiple of a rule with a Baseline; 0
	// otherwise. Threshold is then the floor.
	Multiple float64
}

// Listing is one rule as the rules listing shows it: its code defaults and
// the values in effect.
type Listing struct {
	ID        string
	Title     string
	Types     []string
	Default   Settings
	Effective Settings
	// NotifyOnly is the rule's flag (Rule.NotifyOnly): no override changes
	// it.
	NotifyOnly bool
	// GroupBy is the rule's group key (Rule.GroupBy).
	GroupBy GroupBy
	// Severity is the registry's default severity of the rule's derived
	// type (disposition observed, the one a derived signal has); never a
	// per-rule copy.
	Severity securitysignal.Severity
}

// Config builds an Evaluator.
type Config struct {
	// Rules defaults to Default().
	Rules *Set
	// Registry defaults to securitysignal.Builtin(); it must hold every
	// rule's derived type and the types it counts.
	Registry *securitysignal.Registry
	// Overrides may be nil: code defaults only.
	Overrides Overrides
	// Now is the clock of the counts and the windows; nil means time.Now.
	// The ingester's clock (IngesterConfig.Now) is the same seam.
	Now    func() time.Time
	Logger *slog.Logger
	// ClientKeysTrusted is the start value of SetClientKeysTrusted: whether
	// the deployment resolves client addresses through trusted proxy CIDRs.
	// False switches the client-keyed halves off.
	ClientKeysTrusted bool
}

// Evaluator counts raw signals for the registered rules and writes their
// derived signals. It is the securitysignal.RuleCounters hook of ingest.
type Evaluator struct {
	rules     []Rule
	overrides Overrides
	now       func() time.Time
	logger    *slog.Logger
	ignored   sync.Map // ignored override fields already logged
	trusted   atomic.Bool
	baselines baselineCache
	// uncounted are the registry's types in no rule count
	// (securitysignal.Type.Uncounted).
	uncounted map[string]bool
	// severity is each rule's derived-type default severity, read from the
	// registry at New.
	severity map[string]securitysignal.Severity
}

var (
	_ securitysignal.RuleCounters      = (*Evaluator)(nil)
	_ securitysignal.RuleCounterLocker = (*Evaluator)(nil)
)

// New builds an evaluator over the rules registered at this moment. It
// refuses a rule whose derived type, or a type it counts, the registry does
// not hold.
func New(cfg Config) (*Evaluator, error) {
	if cfg.Rules == nil {
		cfg.Rules = Default()
	}
	if cfg.Registry == nil {
		cfg.Registry = securitysignal.Builtin()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	uncounted := map[string]bool{}
	for _, t := range cfg.Registry.Types() {
		if t.Uncounted {
			uncounted[t.Name] = true
		}
	}
	rules := cfg.Rules.Rules()
	severity := make(map[string]securitysignal.Severity, len(rules))
	for _, r := range rules {
		if !cfg.Registry.Known(r.ID) {
			return nil, fmt.Errorf("%w: %s: its derived type is not registered", ErrInvalidRule, r.ID)
		}
		sev, err := cfg.Registry.DefaultSeverity(r.ID, securitysignal.DispositionObserved, securitysignal.AnyValue)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: its derived type has no observed severity: %w", ErrInvalidRule, r.ID, err)
		}
		severity[r.ID] = sev
		for _, t := range r.Types {
			if !cfg.Registry.Known(t) {
				return nil, fmt.Errorf("%w: %s: counted type %s is not registered", ErrInvalidRule, r.ID, t)
			}
			if uncounted[t] {
				return nil, fmt.Errorf("%w: %s: type %s is in no rule count", ErrInvalidRule, r.ID, t)
			}
		}
	}
	ev := &Evaluator{
		rules: rules, overrides: cfg.Overrides, now: cfg.Now, logger: cfg.Logger, uncounted: uncounted, severity: severity,
	}
	ev.trusted.Store(cfg.ClientKeysTrusted)
	return ev, nil
}

// SetClientKeysTrusted records whether the deployment's client keys can be
// trusted: the trusted proxy CIDRs are configured, so a request's client is
// its real caller and not the ingress (ADR-0058 decision 5, "Rules keyed by
// client need the trusted proxy CIDRs"). While false, a client-keyed half
// (Group.ClientKeyed) counts and writes nothing, and Posture names the
// rules. The composition root sets it at start-up from the proxy
// configuration.
func (ev *Evaluator) SetClientKeysTrusted(trusted bool) { ev.trusted.Store(trusted) }

// ClientKeysTrusted is the value SetClientKeysTrusted set.
func (ev *Evaluator) ClientKeysTrusted() bool { return ev.trusted.Load() }

// PostureClientKeyedRulesOff is the reason of the posture entry of an
// evaluator whose client-keyed rule halves are off.
const PostureClientKeyedRulesOff = "client_keyed_rules_off"

// PostureEntry is one posture entry of the rule evaluator, for the
// console's posture card (E5.3, #2405), like keys.Set.KeyPosture.
type PostureEntry struct {
	Reason string
	// Rules are the ids of the rules the entry is about.
	Rules []string
	// Message is the sentence the posture card shows.
	Message string
}

// Posture answers the evaluator's posture entries: client_keyed_rules_off
// while the client keys are not trusted and an enabled rule has a
// client-keyed half; none otherwise.
func (ev *Evaluator) Posture() []PostureEntry {
	if ev.trusted.Load() {
		return nil
	}
	var off []string
	for _, r := range ev.rules {
		if r.ClientKeyed && ev.effective(r).Enabled {
			off = append(off, r.ID)
		}
	}
	if len(off) == 0 {
		return nil
	}
	return []PostureEntry{{
		Reason: PostureClientKeyedRulesOff, Rules: off,
		Message: "client-keyed rules are off: no trusted proxy CIDRs",
	}}
}

// Rules lists every rule with its defaults and the values in effect.
func (ev *Evaluator) Rules() []Listing {
	out := make([]Listing, 0, len(ev.rules))
	for _, r := range ev.rules {
		out = append(out, Listing{
			ID: r.ID, Title: r.Title, Types: slices.Clone(r.Types),
			Default: defaults(r), Effective: ev.effective(r), NotifyOnly: r.NotifyOnly,
			GroupBy: r.GroupBy, Severity: ev.severity[r.ID],
		})
	}
	return out
}

// LongestWindow is the longest window of the registered rules, default or
// in effect, whichever is longer, and 0 with no rule. The address sweeper
// (ADR-0058 E7.4) waits at least this long before it truncates a clear
// client key, so a rule that counts per client key still sees it.
func (ev *Evaluator) LongestWindow() time.Duration {
	var longest time.Duration
	for _, r := range ev.rules {
		longest = max(longest, r.Window, ev.effective(r).Window)
	}
	return longest
}

func defaults(r Rule) Settings {
	s := Settings{Threshold: r.Threshold, Window: r.Window, MinConfidence: r.MinConfidence, Enabled: true}
	if r.Baseline != nil {
		s.Multiple = r.Baseline.Multiple
	}
	return s
}

// effective applies the override, field by field, ignoring a field outside
// the bounds.
func (ev *Evaluator) effective(r Rule) Settings {
	if ev.overrides == nil {
		return defaults(r)
	}
	o, ok := ev.overrides.RuleOverride(r.ID)
	if !ok {
		return defaults(r)
	}
	return EffectiveSettings(r, o, func(field, value string) { ev.logIgnored(r.ID, field, value) })
}

// Rule answers the registered rule that writes the derived type id.
func (ev *Evaluator) Rule(id string) (Rule, bool) {
	for _, r := range ev.rules {
		if r.ID == id {
			r.Types = slices.Clone(r.Types)
			return r, true
		}
	}
	return Rule{}, false
}

// EffectiveSettings applies o to r's code defaults, field by field. A field
// outside its bounds (CheckOverride) keeps the default and is reported to
// ignored (which may be nil).
func EffectiveSettings(r Rule, o Override, ignored func(field, value string)) Settings {
	if ignored == nil {
		ignored = func(string, string) {}
	}
	s := defaults(r)
	if o.Threshold != nil {
		if thresholdInBounds(*o.Threshold) {
			s.Threshold = *o.Threshold
		} else {
			ignored("threshold", fmt.Sprint(*o.Threshold))
		}
	}
	if o.Window != nil {
		if windowFits(r, *o.Window) {
			s.Window = *o.Window
		} else {
			ignored("window", o.Window.String())
		}
	}
	if o.MinConfidence != nil {
		if confidenceInBounds(*o.MinConfidence) {
			s.MinConfidence = *o.MinConfidence
		} else {
			ignored("min_confidence", string(*o.MinConfidence))
		}
	}
	if o.Enabled != nil {
		s.Enabled = *o.Enabled
	}
	if o.Multiple != nil && r.Baseline != nil {
		if multipleInBounds(*o.Multiple) {
			s.Multiple = *o.Multiple
		} else {
			ignored("multiple", fmt.Sprint(*o.Multiple))
		}
	}
	return s
}

func (ev *Evaluator) logIgnored(ruleID, field, value string) {
	if _, seen := ev.ignored.LoadOrStore(ruleID+"\x00"+field+"\x00"+value, true); seen {
		return
	}
	ev.logger.Warn("security signal rule override outside its bounds ignored; the default is kept",
		"rule", ruleID, "field", field, "value", value)
}

// confidenceRank orders a signal's confidence for the floor. A signal with
// no detector is a fact Main recorded itself: high when its origin is
// server, and nowhere (-1) otherwise.
func confidenceRank(e securitysignal.Entry) int {
	switch e.Signal.Confidence {
	case securitysignal.ConfidenceLow:
		return 0
	case securitysignal.ConfidenceMedium:
		return 1
	case securitysignal.ConfidenceHigh:
		return 2
	case "":
		if e.Signal.Origin == securitysignal.OriginServer {
			return 2
		}
	}
	return -1
}

func floorRank(c securitysignal.Confidence) int {
	return confidenceRank(securitysignal.Entry{Signal: securitysignal.Signal{Confidence: c}})
}

// countable is the rule for every rule that needs no rule: a signal of a
// type in no rule count (securitysignal.Type.Uncounted), and a signal a
// client sent from an unauthenticated route (origin client, no person
// actor), are in no count, and neither is a derived or a summary signal. A
// summary carries its count with the folded event ids; a pre-authentication
// aggregation entry carries a count with no folded ids and is a raw signal
// that counts (it stands for equal signals of one client, one member of any
// group).
func (ev *Evaluator) countable(e securitysignal.Entry) bool {
	if ev.uncounted[e.Signal.Type] {
		return false
	}
	if e.Signal.Category == securitysignal.DerivedCategory || (e.Signal.Count > 0 && len(e.Signal.Folded) > 0) {
		return false
	}
	if e.Signal.Origin == securitysignal.OriginClient && !person(e.Actor.Type) {
		return false
	}
	return true
}

// job is one (rule, group) a signal counts in, with its members (one, or
// several for an aggregation entry of a group that counts signals) and the
// threshold and window in effect for the group.
type job struct {
	rule              Rule
	settings          Settings
	group             Group
	members           []string
	threshold         int
	window            time.Duration
	keyDigest, fireID string
}

// ObserveSignal implements securitysignal.RuleCounters: it counts e for
// every rule it matches and writes a derived signal through w for a rule
// that reaches its threshold, all inside tx.
func (ev *Evaluator) ObserveSignal(ctx context.Context, tx pgx.Tx, e securitysignal.Entry, w securitysignal.DerivedWriter) error {
	if !ev.countable(e) {
		return nil
	}
	return ev.observe(ctx, pgCounters{tx: tx}, &ev.baselines, e, ev.jobs(e), ev.now().UTC(), func(f firing) error {
		return ev.write(ctx, tx, w, f)
	})
}

// observe counts e in each of jobs on store at now and hands each fire to
// fired: the one counting path of a live ingest (ObserveSignal) and a dry
// run (Replay).
func (ev *Evaluator) observe(ctx context.Context, store counterStore, cache *baselineCache, e securitysignal.Entry,
	jobs []job, now time.Time, fired func(firing) error) error {
	if len(jobs) == 0 {
		return nil
	}
	if err := lockJobs(ctx, store, jobs); err != nil {
		return err
	}
	for _, j := range jobs {
		f, err := ev.count(ctx, store, cache, e, j, now)
		if err != nil {
			return err
		}
		if f == nil {
			continue
		}
		if err := fired(*f); err != nil {
			return err
		}
	}
	return nil
}

// LockGroups implements securitysignal.RuleCounterLocker: it locks the
// rule groups of every entry of a batch in one order before any count.
func (ev *Evaluator) LockGroups(ctx context.Context, tx pgx.Tx, entries []securitysignal.Entry) error {
	var jobs []job
	for _, e := range entries {
		if ev.countable(e) {
			jobs = append(jobs, ev.jobs(e)...)
		}
	}
	return lockJobs(ctx, pgCounters{tx: tx}, jobs)
}

// lockJobs takes one lock per (rule, fire group), in a fixed order: the
// replicas count a group one at a time, so the count each sees is exact.
// A lock already held by the transaction is taken again at no cost.
func lockJobs(ctx context.Context, store counterStore, jobs []job) error {
	keys := make([]string, 0, len(jobs))
	for _, j := range jobs {
		keys = append(keys, j.rule.ID+"\x00"+j.fireID)
	}
	slices.Sort(keys)
	for _, k := range slices.Compact(keys) {
		rule, fire, _ := strings.Cut(k, "\x00")
		if err := store.lock(ctx, rule, fire); err != nil {
			return err
		}
	}
	return nil
}

// jobs is every (rule, group) e counts in, with each rule's settings in
// effect.
func (ev *Evaluator) jobs(e securitysignal.Entry) []job {
	var out []job
	trusted := ev.trusted.Load()
	for _, r := range ev.rules {
		out = append(out, ruleJobs(r, ev.effective(r), e, trusted)...)
	}
	return out
}

// ruleJobs is every group of rule r, with settings s, that e counts in.
func ruleJobs(r Rule, s Settings, e securitysignal.Entry, trusted bool) []job {
	if !slices.Contains(r.Types, e.Signal.Type) {
		return nil
	}
	rank := confidenceRank(e)
	if !s.Enabled || rank < 0 || rank < floorRank(s.MinConfidence) {
		return nil
	}
	var out []job
	member, memberOK := r.Member(e)
	for _, g := range r.Groups(e) {
		if g.Key.IsZero() || (g.ClientKeyed && !trusted) {
			continue
		}
		j := job{rule: r, settings: s, group: g, threshold: s.Threshold, window: s.Window,
			keyDigest: g.Key.digest(), fireID: g.fireKey().digest()}
		if g.Threshold > 0 {
			j.threshold = g.Threshold
		}
		if g.Window > 0 {
			j.window = g.Window
		}
		switch {
		case g.Signals:
			j.members = signalMembers(e, j.threshold)
		case g.Member != "":
			j.members = []string{memberID(g.Member)}
		case memberOK && member != "":
			j.members = []string{memberID(member)}
		}
		if len(j.members) == 0 {
			continue
		}
		if g.Half != "" {
			j.keyDigest = halfDigest(j.keyDigest, g.Half)
		}
		out = append(out, j)
	}
	return out
}

// memberID is a member as the counters store it: at most 128 characters.
func memberID(member string) string {
	if len(member) > 128 {
		sum := sha256.Sum256([]byte(member))
		return hex.EncodeToString(sum[:])
	}
	return member
}

// signalMembers is the members of a group that counts signals: the event id,
// and for a pre-authentication aggregation entry (a count with no folded
// ids) one member per signal it stands for, up to the threshold (more
// cannot change whether the group fires).
func signalMembers(e securitysignal.Entry, threshold int) []string {
	if e.EventID == "" {
		return nil
	}
	n := int64(1)
	if e.Signal.Count > 1 && len(e.Signal.Folded) == 0 {
		n = min(e.Signal.Count, int64(max(threshold, 1)))
	}
	out := make([]string, 0, n)
	out = append(out, e.EventID)
	for k := int64(2); k <= n; k++ {
		out = append(out, e.EventID+"#"+strconv.FormatInt(k, 10))
	}
	return out
}

// halfDigest is the counter group of one half: the halves of a rule that
// share a key count apart.
func halfDigest(keyDigest, half string) string {
	sum := sha256.Sum256([]byte("elitea.security_signal.rule_half.v1\x00" + keyDigest + "\x00" + half))
	return hex.EncodeToString(sum[:])
}
