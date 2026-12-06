package rules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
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
}

// Evaluator counts raw signals for the registered rules and writes their
// derived signals. It is the securitysignal.RuleCounters hook of ingest.
type Evaluator struct {
	rules     []Rule
	overrides Overrides
	now       func() time.Time
	logger    *slog.Logger
	ignored   sync.Map // ignored override fields already logged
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
	rules := cfg.Rules.Rules()
	for _, r := range rules {
		if !cfg.Registry.Known(r.ID) {
			return nil, fmt.Errorf("%w: %s: its derived type is not registered", ErrInvalidRule, r.ID)
		}
		for _, t := range r.Types {
			if !cfg.Registry.Known(t) {
				return nil, fmt.Errorf("%w: %s: counted type %s is not registered", ErrInvalidRule, r.ID, t)
			}
		}
	}
	return &Evaluator{rules: rules, overrides: cfg.Overrides, now: cfg.Now, logger: cfg.Logger}, nil
}

// Rules lists every rule with its defaults and the values in effect.
func (ev *Evaluator) Rules() []Listing {
	out := make([]Listing, 0, len(ev.rules))
	for _, r := range ev.rules {
		out = append(out, Listing{
			ID: r.ID, Title: r.Title, Types: slices.Clone(r.Types),
			Default: defaults(r), Effective: ev.effective(r), NotifyOnly: r.NotifyOnly,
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
	return Settings{Threshold: r.Threshold, Window: r.Window, MinConfidence: r.MinConfidence, Enabled: true}
}

// effective applies the override, field by field, ignoring a field outside
// the bounds.
func (ev *Evaluator) effective(r Rule) Settings {
	s := defaults(r)
	if ev.overrides == nil {
		return s
	}
	o, ok := ev.overrides.RuleOverride(r.ID)
	if !ok {
		return s
	}
	if o.Threshold != nil {
		if thresholdInBounds(*o.Threshold) {
			s.Threshold = *o.Threshold
		} else {
			ev.logIgnored(r.ID, "threshold", fmt.Sprint(*o.Threshold))
		}
	}
	if o.Window != nil {
		if windowInBounds(*o.Window) {
			s.Window = *o.Window
		} else {
			ev.logIgnored(r.ID, "window", o.Window.String())
		}
	}
	if o.MinConfidence != nil {
		if confidenceInBounds(*o.MinConfidence) {
			s.MinConfidence = *o.MinConfidence
		} else {
			ev.logIgnored(r.ID, "min_confidence", string(*o.MinConfidence))
		}
	}
	if o.Enabled != nil {
		s.Enabled = *o.Enabled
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

// countable is the rule for every rule that needs no rule: a signal a
// client sent from an unauthenticated route (origin client, no person
// actor) is in no count, and neither is a derived or a summary signal. A
// summary carries its count with the folded event ids; a pre-authentication
// aggregation entry carries a count with no folded ids and is a raw signal
// that counts (it stands for equal signals of one client, one member of any
// group).
func countable(e securitysignal.Entry) bool {
	if e.Signal.Category == securitysignal.DerivedCategory || (e.Signal.Count > 0 && len(e.Signal.Folded) > 0) {
		return false
	}
	if e.Signal.Origin == securitysignal.OriginClient && !person(e.Actor.Type) {
		return false
	}
	return true
}

// job is one (rule, group, member) a signal counts in.
type job struct {
	rule              Rule
	settings          Settings
	group             Group
	member            string
	keyDigest, fireID string
}

// ObserveSignal implements securitysignal.RuleCounters: it counts e for
// every rule it matches and writes a derived signal through w for a rule
// that reaches its threshold, all inside tx.
func (ev *Evaluator) ObserveSignal(ctx context.Context, tx pgx.Tx, e securitysignal.Entry, w securitysignal.DerivedWriter) error {
	if !countable(e) {
		return nil
	}
	jobs := ev.jobs(e)
	if len(jobs) == 0 {
		return nil
	}
	now := ev.now().UTC()
	if err := lockJobs(ctx, tx, jobs); err != nil {
		return err
	}
	for _, j := range jobs {
		if err := ev.count(ctx, tx, e, w, j, now); err != nil {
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
		if countable(e) {
			jobs = append(jobs, ev.jobs(e)...)
		}
	}
	return lockJobs(ctx, tx, jobs)
}

// lockJobs takes one lock per (rule, fire group), in a fixed order: the
// replicas count a group one at a time, so the count each sees is exact.
// A lock already held by the transaction is taken again at no cost.
func lockJobs(ctx context.Context, tx pgx.Tx, jobs []job) error {
	keys := make([]string, 0, len(jobs))
	for _, j := range jobs {
		keys = append(keys, j.rule.ID+"\x00"+j.fireID)
	}
	slices.Sort(keys)
	for _, k := range slices.Compact(keys) {
		rule, fire, _ := strings.Cut(k, "\x00")
		if err := lockGroup(ctx, tx, rule, fire); err != nil {
			return err
		}
	}
	return nil
}

// jobs is every (rule, group, member) e counts in.
func (ev *Evaluator) jobs(e securitysignal.Entry) []job {
	var out []job
	rank := confidenceRank(e)
	for _, r := range ev.rules {
		if !slices.Contains(r.Types, e.Signal.Type) {
			continue
		}
		s := ev.effective(r)
		if !s.Enabled || rank < 0 || rank < floorRank(s.MinConfidence) {
			continue
		}
		member, ok := r.Member(e)
		if !ok || member == "" {
			continue
		}
		if len(member) > 128 {
			sum := sha256.Sum256([]byte(member))
			member = hex.EncodeToString(sum[:])
		}
		for _, g := range r.Groups(e) {
			if g.Key.IsZero() {
				continue
			}
			out = append(out, job{rule: r, settings: s, group: g, member: member,
				keyDigest: g.Key.digest(), fireID: g.fireKey().digest()})
		}
	}
	return out
}
