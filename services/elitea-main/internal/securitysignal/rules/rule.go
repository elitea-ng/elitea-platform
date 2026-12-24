// Package rules is the security signal rule evaluator of ADR-0058 decision
// 5 (story E1.14a, issue #2355): rules over raw signals, counters in
// Postgres that every Main replica shares, and one derived.* signal per rule,
// group and window.
//
// A rule is a filter over signal types, group keys, what it counts (a
// distinct member function), a threshold, a window and a minimum
// confidence. Rules register with Register (or Set.Register) and are never
// unregistered; tuning (Overrides, ADR-0058 E5.13a #2415) changes the
// threshold, the window, the confidence or switches a rule off, never removes
// it. The Evaluator is the ingest hook securitysignal.RuleCounters.
//
// Rules for every rule (decision 5, "Rules for every rule"):
//   - a rule counts raw signals, before coalescing: a signal coalescing
//     folds still counts; a summary or a derived signal never does;
//   - a rule counts DISTINCT members (runs, projects, targets), never
//     signals: ten signals of one run are one member;
//   - only medium and high confidence count by default. A signal with no
//     detector is a fact Main recorded itself and counts as high when its
//     origin is server; with any other origin it counts nowhere;
//   - an injection is grouped by its source, its content or its author,
//     never by the person who read it: GroupKey has no constructor from an
//     affected actor;
//   - provenance a client claimed is never a group key;
//   - a client-origin signal from an unauthenticated route (no person
//     actor) is in no count.
//
// Windows (owner decision 2026-12-03, reversible): the count is sliding,
// the members seen in (now-W, now] on Main's ingest clock. A rule fires at
// most once per (rule, fire group, aligned window start) through the fires
// table, and a fire consumes its members by identity: a member counts for a
// later fire only when its streak (first_seen) began after the fire, and a
// streak ends after a whole quiet window. So a burst that straddles a window
// edge is still counted whole, and the same members never fire twice.
//
// Clocks: the times are each replica's clock (the same seam as the
// coalescing windows). Replicas must agree to within seconds (NTP); a skew
// moves only the members seen within it around a fire.
//
// Lock order: the rule groups (advisory locks, sorted; a batch locks all its
// groups first through LockGroups), then the partition heads in ascending
// order, the derived signals' among them, then the window rows.
package rules

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// Bounds of a rule's threshold and window, for the code defaults and for an
// override (an override outside them is ignored).
const (
	MinThreshold = 1
	MaxThreshold = 10000
	MinWindow    = time.Minute
	// MaxWindow is the longest rule window: the age past which Prune deletes
	// counters and fires.
	MaxWindow = securitysignal.MaxWindow
)

// ErrInvalidRule refuses a registration.
var ErrInvalidRule = errors.New("security signal rule is invalid")

// Group is one group a signal counts in. Fire, when set, is the group the
// fire is deduplicated and its members consumed by: a rule with two counts
// per actor (distinct projects, and distinct projects per target account)
// fires once per actor and window by giving both the actor as Fire. A zero
// Fire is Key.
type Group struct {
	Key  GroupKey
	Fire GroupKey
	// Half names one half of a rule that counts several things (ADR-0058
	// decision 5: derived.authn_burst's account and throttled halves,
	// derived.authz_probe's three). A half counts on its own, also when it
	// shares Key with another half; the halves of one fire group fire at
	// most once per window together, and the derived signal carries the
	// label "half:<name>". Empty: the rule's only count.
	Half string
	// Member, when set, is the distinct thing this group counts in place of
	// the rule's Member.
	Member string
	// Signals: this group counts signals, not distinct things. Each signal
	// is a member (its event id), and a pre-authentication aggregation
	// entry is as many members as the signals it stands for, up to the
	// threshold (ADR-0058 decision 4: an entry stands for equal signals,
	// and the rule counts every one).
	Signals bool
	// Threshold and Window, when set, are this half's own values, which the
	// rule's tuning (Overrides) does not change; zero takes the rule's
	// values in effect.
	Threshold int
	Window    time.Duration
	// ClientKeyed marks a group keyed by the client key: it counts nothing
	// while the client keys are not trusted (Evaluator.SetClientKeysTrusted:
	// without trusted proxy CIDRs every request has the ingress's address).
	ClientKeyed bool
}

// fireKey is Fire or Key.
func (g Group) fireKey() GroupKey {
	if g.Fire.IsZero() {
		return g.Key
	}
	return g.Fire
}

// Rule is one correlation rule.
type Rule struct {
	// ID is the derived.* signal type it writes; the registry must hold it.
	ID string
	// Title is the human title the rules listing shows.
	Title string
	// Types are the raw signal types it counts; never a derived.* type.
	Types []string
	// Groups are the groups one signal counts in (none: it counts nowhere).
	Groups func(securitysignal.Entry) []Group
	// Member is the distinct thing counted (MemberRun, MemberProject, ...);
	// false: the signal counts nowhere.
	Member func(securitysignal.Entry) (string, bool)
	// Threshold, Window and MinConfidence are the code defaults.
	Threshold     int
	Window        time.Duration
	MinConfidence securitysignal.Confidence
	// NotifyOnly marks a rule whose derived signal is a lead for a person
	// to look at, never a verdict: it notifies and starts no automatic
	// response (ADR-0058 decision 5: derived.injection_author,
	// derived.local_injection). The response binding of E5.14 (#2416,
	// #2676, #2677) must read it (Set.NotifyOnly, or the label
	// NotifyOnlyLabel on the stored derived signal) and refuse any response
	// but the notification. Tuning (Overrides) never clears it.
	NotifyOnly bool
	// Baseline, when set, raises the threshold above the deployment's own
	// usual count: the rule fires when its count is above Multiple times the
	// baseline, and never below Threshold (the floor). derived.authn_spray.
	Baseline *Baseline
	// ClientKeyed marks a rule with a client-keyed half: the posture names
	// it while the client keys are not trusted (Evaluator.Posture).
	ClientKeyed bool
	// GroupBy names what Groups keys its counts by, in one word, for the
	// rules listing (ADR-0058 decision 5, the "Group key" column; v2.yaml
	// SecuritySignalRule.group_key). Required: checkRule refuses a rule
	// without a known value. It describes Groups and changes no count.
	GroupBy GroupBy
}

// GroupBy is the group key a rule counts by, as the rules listing names it
// (v2.yaml SecuritySignalRule.group_key, a closed enum).
type GroupBy string

// The group keys of the rules (ADR-0058 decision 5, the rule table).
const (
	// GroupByUser: the person the signals are about (the subject, or the
	// attested reader of a desktop turn).
	GroupByUser GroupBy = "user"
	// GroupBySource: the content's source (toolkit and MCP server, document
	// or URL host), or its keyed content digest.
	GroupBySource GroupBy = "source"
	// GroupByAuthor: the author surrogate of the content.
	GroupByAuthor GroupBy = "author"
	// GroupByAccountOrClient: the account a sign-in names, or the client key
	// at both levels.
	GroupByAccountOrClient GroupBy = "account_or_client"
	// GroupByDeployment: no key, the whole deployment.
	GroupByDeployment GroupBy = "deployment"
	// GroupByActor: the actor who made the change.
	GroupByActor GroupBy = "actor"
	// GroupByPrincipal: the principal who was refused.
	GroupByPrincipal GroupBy = "principal"
	// GroupByRun: one run.
	GroupByRun GroupBy = "run"
	// GroupByDetector: one guardrail detector.
	GroupByDetector GroupBy = "detector"
	// GroupByAgent: one agent.
	GroupByAgent GroupBy = "agent"
)

// GroupBys is every group key, in the order of the rule table.
func GroupBys() []GroupBy {
	return []GroupBy{
		GroupByUser, GroupBySource, GroupByAuthor, GroupByAccountOrClient, GroupByDeployment,
		GroupByActor, GroupByPrincipal, GroupByRun, GroupByDetector, GroupByAgent,
	}
}

// Valid reports whether g is one of GroupBys.
func (g GroupBy) Valid() bool { return slices.Contains(GroupBys(), g) }

// Baseline is a rule's own history: the mean count of distinct members per
// aligned window over Period, the windows that saw no member included.
type Baseline struct {
	// Multiple is the code default of the multiple (Override.Multiple tunes
	// it), within [MinMultiple, MaxMultiple].
	Multiple float64
	// Period is how far back the baseline reads; at most MaxWindow, the age
	// past which Prune deletes the history.
	Period time.Duration
}

// Bounds of a baseline multiple.
const (
	MinMultiple = 1.0
	MaxMultiple = 100.0
)

// NotifyOnlyLabel is the label every derived signal of a NotifyOnly rule
// carries.
const NotifyOnlyLabel = "response:notify_only"

var ruleIDPattern = regexp.MustCompile(`^derived\.[a-z][a-z0-9_]*$`)

func checkRule(r Rule) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s: %s", ErrInvalidRule, r.ID, fmt.Sprintf(format, args...))
	}
	if len(r.ID) > 128 || !ruleIDPattern.MatchString(r.ID) {
		return fmt.Errorf("%w: %q is not a derived.* type name", ErrInvalidRule, r.ID)
	}
	if strings.TrimSpace(r.Title) == "" {
		return bad("no title")
	}
	if len(r.Types) == 0 {
		return bad("no signal type")
	}
	for n, t := range r.Types {
		if strings.HasPrefix(t, securitysignal.DerivedCategory+".") {
			return bad("counts a derived signal type %q (a derived signal is never counted)", t)
		}
		if slices.Contains(r.Types[:n], t) {
			return bad("type %q listed twice", t)
		}
	}
	if r.Groups == nil || r.Member == nil {
		return bad("no group or member function")
	}
	if !r.GroupBy.Valid() {
		return bad("group key %q is not one of %v", r.GroupBy, GroupBys())
	}
	if !thresholdInBounds(r.Threshold) {
		return bad("threshold %d outside %d..%d", r.Threshold, MinThreshold, MaxThreshold)
	}
	if !windowInBounds(r.Window) {
		return bad("window %s outside %s..%s", r.Window, MinWindow, MaxWindow)
	}
	if !r.MinConfidence.Valid() {
		return bad("minimum confidence %q", r.MinConfidence)
	}
	if b := r.Baseline; b != nil {
		if !multipleInBounds(b.Multiple) {
			return bad("baseline multiple %g outside %g..%g", b.Multiple, MinMultiple, MaxMultiple)
		}
		if b.Period < r.Window || b.Period > MaxWindow || b.Period%r.Window != 0 {
			return bad("baseline period %s is not a whole number of windows up to %s", b.Period, MaxWindow)
		}
	}
	return nil
}

func multipleInBounds(m float64) bool { return m >= MinMultiple && m <= MaxMultiple }

func thresholdInBounds(n int) bool                        { return n >= MinThreshold && n <= MaxThreshold }
func windowInBounds(w time.Duration) bool                 { return w >= MinWindow && w <= MaxWindow }
func confidenceInBounds(c securitysignal.Confidence) bool { return c.Valid() }

// Set holds registered rules. A rule is never removed: Set has no
// unregister, and tuning goes through Overrides.
type Set struct {
	mu    sync.RWMutex
	rules map[string]Rule
}

// NewSet returns an empty set; Default is the platform's.
func NewSet() *Set { return &Set{rules: map[string]Rule{}} }

// Register adds a rule after checking it (a derived.* id that is new, a
// title, the types, the functions, defaults within bounds).
func (s *Set) Register(r Rule) error {
	if err := checkRule(r); err != nil {
		return err
	}
	r.Types = slices.Clone(r.Types)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.rules[r.ID]; ok {
		return fmt.Errorf("%w: %s is already registered", ErrInvalidRule, r.ID)
	}
	s.rules[r.ID] = r
	return nil
}

// Rules returns every registered rule, sorted by id.
func (s *Set) Rules() []Rule {
	s.mu.RLock()
	out := make([]Rule, 0, len(s.rules))
	for _, r := range s.rules {
		r.Types = slices.Clone(r.Types)
		out = append(out, r)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })
	return out
}

// NotifyOnly reports whether the rule that writes the derived type id is
// notify-only. An unknown id is notify-only: a binding never starts a
// response for a rule it cannot see.
func (s *Set) NotifyOnly(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.rules[id]
	return !ok || r.NotifyOnly
}

var defaultSet = NewSet()

// Default is the platform's rule set: every rule story registers on it at
// start-up (package init), before the evaluator is built.
func Default() *Set { return defaultSet }

// Register adds a rule to Default.
func Register(r Rule) error { return defaultSet.Register(r) }

// MemberRun counts distinct runs (the execution id).
func MemberRun(e securitysignal.Entry) (string, bool) {
	if e.Correlation == nil || e.Correlation.CorrelationID == "" {
		return "", false
	}
	return e.Correlation.CorrelationID, true
}

// MemberSignal counts signals: each signal is a member (its event id). A
// group that counts signals sets Group.Signals, which also counts every
// signal a pre-authentication aggregation entry stands for.
func MemberSignal(e securitysignal.Entry) (string, bool) {
	if e.EventID == "" {
		return "", false
	}
	return e.EventID, true
}

// MemberProject counts distinct projects (the owning project; never the
// platform partition).
func MemberProject(e securitysignal.Entry) (string, bool) {
	if e.ProjectID <= 0 {
		return "", false
	}
	return strconv.FormatInt(e.ProjectID.Int64(), 10), true
}

// MemberTarget counts distinct targets (type and id).
func MemberTarget(e securitysignal.Entry) (string, bool) {
	if e.Target == nil || e.Target.Type == "" || e.Target.ID == "" {
		return "", false
	}
	return e.Target.Type + ":" + e.Target.ID, true
}
