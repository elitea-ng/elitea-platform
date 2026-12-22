// Package securitysignal is the security signal ledger of ADR-0058: the
// taxonomy registry (decision 2, issue #2626) and the append-only ledger with
// its own hash chain (decision 4, issue #2326).
//
// A security signal is one typed, severity-ranked record of a control that
// detected or refused something that may be abuse. Main is the only writer of
// the ledger. This package holds no transport: producers reach it through
// the ingest of ADR-0058 E0.4, which is a Go call.
//
// People (decision 7, issue #2327): the ledger and its chain name a person
// only by a random surrogate from elitea_runtime.security_signal_subjects
// (subjects.go), and every stable tag of a person or an artifact is a keyed
// digest with the deployment key (digest.go). Append refuses a person field
// that is not a surrogate the table issued (ErrInvalidEntry), and a surrogate
// whose mapping is pending erasure under a legal hold with the distinct
// ErrSubjectErasurePending: what happens to such a signal is ingest's policy,
// and ingest must not drop it silently.
//
// Ingest (decision 4, issue #2328, ingest.go) is the one door into the
// ledger: Ingester.Ingest inside the caller's transaction and
// Ingester.IngestBatch for drain loops. It owns the project ownership rule,
// attribution from the execution id, idempotency on the event id, and the
// erasure-pending policy decided by the owner for #2328: a signal that names
// a person pending erasure is stored with the person withheld (actor
// {unknown, erased-subject}, no provenance author, dedup key with no
// subject), never dropped and never linked to the held mapping.
package securitysignal

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// TaxonomyVersion is the version of the registry, the value of
// signal.taxonomy_version. A change to the published listing (a new type, a
// new severity row, a retired type, a new detector) raises the minor
// version; the listing test refuses a changed listing under an unchanged
// version. A type is never renamed, so the major version does not move.
const TaxonomyVersion = "1.22.0"

// DefaultWindow is the coalescing window of a type that sets none (ADR-0058
// decision 4).
const DefaultWindow = 60 * time.Second

// MaxWindow bounds a type's own window. The longest window the ADRs name is
// one day (access.admin_local_signin, ADR-0059 R2.4); a week leaves room
// without letting a typo hold a window open for months.
const MaxWindow = 7 * 24 * time.Hour

// Severity is a signal severity.
type Severity string

// The severities, lowest first.
const (
	SeverityInfo     Severity = "info"
	SeverityLow      Severity = "low"
	SeverityMedium   Severity = "medium"
	SeverityHigh     Severity = "high"
	SeverityCritical Severity = "critical"
)

var severityRank = map[Severity]int{
	SeverityInfo: 0, SeverityLow: 1, SeverityMedium: 2, SeverityHigh: 3, SeverityCritical: 4,
}

// Valid reports whether s is one of the five severities.
func (s Severity) Valid() bool { _, ok := severityRank[s]; return ok }

// Rank orders severities: info 0 to critical 4, -1 for an unknown value.
func (s Severity) Rank() int {
	if r, ok := severityRank[s]; ok {
		return r
	}
	return -1
}

// Disposition is what the control did.
type Disposition string

// The dispositions of ADR-0058 decision 1. The values are those of the
// shared vocabulary (libs/go/guardrailoutcome, issue 2487), which also maps
// each guardrail verdict outcome to one of them; registry_test.go holds the
// list below equal to guardrailoutcome.Dispositions.
const (
	DispositionBlocked          Disposition = guardrailoutcome.DispositionBlocked
	DispositionMasked           Disposition = guardrailoutcome.DispositionMasked
	DispositionFlagged          Disposition = guardrailoutcome.DispositionFlagged
	DispositionWarned           Disposition = guardrailoutcome.DispositionWarned
	DispositionApprovalRequired Disposition = guardrailoutcome.DispositionApprovalRequired
	DispositionRejected         Disposition = guardrailoutcome.DispositionRejected
	DispositionThrottled        Disposition = guardrailoutcome.DispositionThrottled
	DispositionSuspended        Disposition = guardrailoutcome.DispositionSuspended
	DispositionErrorOpen        Disposition = guardrailoutcome.DispositionErrorOpen
	DispositionErrorClosed      Disposition = guardrailoutcome.DispositionErrorClosed
	DispositionObserved         Disposition = guardrailoutcome.DispositionObserved
)

var dispositions = []Disposition{
	DispositionBlocked, DispositionMasked, DispositionFlagged, DispositionWarned,
	DispositionApprovalRequired, DispositionRejected, DispositionThrottled,
	DispositionSuspended, DispositionErrorOpen, DispositionErrorClosed, DispositionObserved,
}

// Valid reports whether d is a disposition of the envelope.
func (d Disposition) Valid() bool { return slices.Contains(dispositions, d) }

// Confidence is the declared confidence of a detector.
type Confidence string

// The confidences of ADR-0058 decision 1: high for a deterministic refusal
// or a validated pattern, medium for a classifier verdict, low for a bare
// pattern or the injection heuristic.
const (
	ConfidenceLow    Confidence = "low"
	ConfidenceMedium Confidence = "medium"
	ConfidenceHigh   Confidence = "high"
)

// Valid reports whether c is one of the three confidences.
func (c Confidence) Valid() bool {
	return c == ConfidenceLow || c == ConfidenceMedium || c == ConfidenceHigh
}

// WindowKey says which signals share one coalescing window.
type WindowKey string

const (
	// KeyDedup is the default: the dedup key of ADR-0058 decision 1 (type,
	// project, subject, agent, detector, disposition and, for a signal with
	// no subject, the client key).
	KeyDedup WindowKey = "dedup_key"
	// KeySubject is one window per person per type, whatever the project,
	// agent, detector or disposition (access.admin_local_signin: one signal
	// per person per day, ADR-0059 R2.4).
	KeySubject WindowKey = "subject"
)

// AnyValue is the attribute value of a severity row that applies to every
// value of the type's attribute that has no row of its own.
const AnyValue = ""

// SeverityRow is one row of a type's default severity table.
type SeverityRow struct {
	Disposition Disposition
	// Value is the value of the type's attribute, or AnyValue.
	Value    string
	Severity Severity
}

// Attribute is the one named attribute a type's severity may depend on
// (ADR-0058 decision 2, "Severity per event").
type Attribute struct {
	// Name is the attribute: "refusal_code", "change", "rating".
	Name string
	// Values, when set, is the closed set of values: every value has a row
	// for every disposition (exact or AnyValue), and a value outside the set
	// has no severity. Empty means an open set (refusal codes, change kinds),
	// which needs an AnyValue row for every disposition.
	Values []string
}

// Type is one registry entry.
type Type struct {
	// Name is the stable dotted name (signal.type). Never renamed.
	Name string
	// Title is the human title, the OCSF finding_info.title.
	Title string
	// Dispositions are the dispositions the type can have.
	Dispositions []Disposition
	// Attribute is the named attribute of the severity table, if any.
	Attribute *Attribute
	// Severity is the default severity table.
	Severity []SeverityRow
	// Window is the coalescing window; 0 means DefaultWindow.
	Window time.Duration
	// Key is the coalescing key; "" means KeyDedup.
	Key WindowKey
	// DedupLabels are label prefixes (each ending in ":") whose labels are
	// part of the type's dedup key, so a window folds only signals that
	// agree on them: platform.chain_broken names chain: and partition:, so
	// a break of another chain or partition is its own ledger row (E3.12,
	// issue 2386). Only with KeyDedup; empty for every other type, whose
	// dedup key is unchanged.
	DedupLabels []string
	// NoCoalesce: every signal of the type is its own ledger row, written
	// straight through, idempotent on its event id; it never opens or joins a
	// coalescing window (the rule counters still see it). For a type whose
	// signals are each a distinct fact with its own severity, such as the
	// standing-access changes of ADR-0059 R1.6: a window would fold a second
	// change, and a break_glass one under a medium one. A type that sets it
	// sets no Window and no Key.
	NoCoalesce bool
	// Retired marks a type no producer emits any more. It stays registered
	// so stored signals keep their meaning.
	Retired bool
	// Uncounted: the type is in no rule count (ADR-0058 decision 12, the
	// browser policy reports of story E9.9a). Its signals come from a route
	// anyone can post to, so no rule may name the type (rules.New refuses
	// one) and the evaluator never counts a signal of it, whatever its
	// origin. It still coalesces, notifies and exports.
	Uncounted bool
}

// Category is the first segment of the name (signal.category).
func (t Type) Category() string {
	category, _, _ := strings.Cut(t.Name, ".")
	return category
}

// typeNamePattern is the signal.type pattern of the envelope schema
// (libs/jsonschema/audit/v1/event.schema.json).
var typeNamePattern = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z][a-z0-9_]*)+$`)

// attributeNamePattern is the name of a severity attribute.
var attributeNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// maxTypeName is the schema's maxLength of signal.type.
const maxTypeName = 128

// breakGlassFloorTypes are the access.* floor types of ADR-0058 decision 2.
// They are registered by ADR-0059 R2.4; the floor rule names them here so
// that the rule is code and is true before they exist.
var breakGlassFloorTypes = []string{
	"access.break_glass_activated",
	"access.break_glass_refused",
	"access.break_glass_review_overdue",
}

// IsFloorType is the floor-type rule of ADR-0058 decision 2: every
// platform.* type except platform.sink_test, and the three
// access.break_glass_* types and access.agent_admin_critical_applied
// (ADR-0064, taxonomy 1.22.0). A floor type's severity cannot be set below
// its default, every platform sink receives it, and the default notification
// route cannot be narrowed below it. The rule is code, not configuration.
func IsFloorType(name string) bool {
	if strings.HasPrefix(name, "platform.") {
		return name != "platform.sink_test"
	}
	return slices.Contains(breakGlassFloorTypes, name) || name == TypeAgentAdminCriticalApplied
}

// ErrUnknownType reports a type the registry does not hold.
var ErrUnknownType = errors.New("security signal type is not registered")

// ErrUnknownDisposition reports a disposition the type cannot have.
var ErrUnknownDisposition = errors.New("security signal disposition is not one the type can have")

// ErrUnknownValue reports an attribute value outside a type's closed set.
var ErrUnknownValue = errors.New("security signal attribute value has no severity")

// ErrInvalidType refuses a registration.
var ErrInvalidType = errors.New("security signal type is invalid")

// Registry holds the types and the detectors. It is safe for concurrent
// use; registration normally happens once, at start-up.
type Registry struct {
	mu        sync.RWMutex
	types     map[string]Type
	detectors map[detectorKey]Confidence
}

type detectorKey struct{ component, name string }

// NewRegistry returns an empty registry. Builtin returns the platform's.
func NewRegistry() *Registry {
	return &Registry{types: map[string]Type{}, detectors: map[detectorKey]Confidence{}}
}

// Register adds a type after checking it: the name matches the envelope
// pattern and is new, the type has a title, at least one disposition, and a
// severity row for every disposition (and, with a closed attribute, every
// value), and its window and key are in bounds. A type that fails is not
// added.
func (r *Registry) Register(t Type) error {
	if err := checkType(t); err != nil {
		return err
	}
	t = cloneType(t)
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.types[t.Name]; ok {
		return fmt.Errorf("%w: %s is already registered", ErrInvalidType, t.Name)
	}
	r.types[t.Name] = t
	return nil
}

// RegisterDetector declares the confidence of one detector, keyed by
// component and name (ADR-0058 decision 1: per detector, not per detector
// type). A detector a producer uses and has not declared is a test failure
// in the producing story, not a runtime default.
func (r *Registry) RegisterDetector(component, name string, confidence Confidence) error {
	component, name = strings.TrimSpace(component), strings.TrimSpace(name)
	if component == "" || name == "" || len(component) > 128 || len(name) > 128 {
		return fmt.Errorf("%w: a detector needs a component and a name of at most 128 bytes", ErrInvalidType)
	}
	if !confidence.Valid() {
		return fmt.Errorf("%w: detector %s/%s has no declared confidence", ErrInvalidType, component, name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := detectorKey{component, name}
	if _, ok := r.detectors[key]; ok {
		return fmt.Errorf("%w: detector %s/%s is already registered", ErrInvalidType, component, name)
	}
	r.detectors[key] = confidence
	return nil
}

// Lookup returns a registered type.
func (r *Registry) Lookup(name string) (Type, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.types[name]
	if !ok {
		return Type{}, false
	}
	return cloneType(t), true
}

// Known reports whether the type is registered.
func (r *Registry) Known(name string) bool {
	_, ok := r.Lookup(name)
	return ok
}

// DefaultSeverity is the registry severity of one event of a type: the row
// of its disposition and attribute value, else the AnyValue row of its
// disposition. value is ignored by a type without an attribute.
func (r *Registry) DefaultSeverity(name string, disposition Disposition, value string) (Severity, error) {
	t, ok := r.Lookup(name)
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrUnknownType, name)
	}
	return t.DefaultSeverity(disposition, value)
}

// DefaultSeverity is the type's severity for one disposition and attribute
// value.
func (t Type) DefaultSeverity(disposition Disposition, value string) (Severity, error) {
	if !slices.Contains(t.Dispositions, disposition) {
		return "", fmt.Errorf("%w: %s cannot be %q", ErrUnknownDisposition, t.Name, disposition)
	}
	if t.Attribute == nil {
		value = AnyValue
	} else if len(t.Attribute.Values) > 0 && !slices.Contains(t.Attribute.Values, value) {
		return "", fmt.Errorf("%w: %s %s %q", ErrUnknownValue, t.Name, t.Attribute.Name, value)
	}
	fallback := Severity("")
	for _, row := range t.Severity {
		if row.Disposition != disposition {
			continue
		}
		if row.Value == value {
			return row.Severity, nil
		}
		if row.Value == AnyValue {
			fallback = row.Severity
		}
	}
	if fallback != "" {
		return fallback, nil
	}
	// checkType refuses a table with a hole, so this is a registry bug.
	return "", fmt.Errorf("%w: %s has no severity row for %q/%q", ErrUnknownValue, t.Name, disposition, value)
}

// WindowFor is the type's coalescing window and key.
func (r *Registry) WindowFor(name string) (time.Duration, WindowKey, error) {
	t, ok := r.Lookup(name)
	if !ok {
		return 0, "", fmt.Errorf("%w: %s", ErrUnknownType, name)
	}
	return t.EffectiveWindow(), t.EffectiveKey(), nil
}

// EffectiveWindow is Window, or DefaultWindow when unset.
func (t Type) EffectiveWindow() time.Duration {
	if t.Window == 0 {
		return DefaultWindow
	}
	return t.Window
}

// EffectiveKey is Key, or KeyDedup when unset.
func (t Type) EffectiveKey() WindowKey {
	if t.Key == "" {
		return KeyDedup
	}
	return t.Key
}

// Floor reports whether a registered type is a floor type.
func (r *Registry) Floor(name string) (bool, error) {
	if !r.Known(name) {
		return false, fmt.Errorf("%w: %s", ErrUnknownType, name)
	}
	return IsFloorType(name), nil
}

// Confidence is the declared confidence of a detector.
func (r *Registry) Confidence(component, name string) (Confidence, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.detectors[detectorKey{component, name}]
	return c, ok
}

// Types returns every registered type, sorted by name.
func (r *Registry) Types() []Type {
	r.mu.RLock()
	out := make([]Type, 0, len(r.types))
	for _, t := range r.types {
		out = append(out, cloneType(t))
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Detector is one declared detector.
type Detector struct {
	Component  string
	Name       string
	Confidence Confidence
}

// Detectors returns every declared detector, sorted.
func (r *Registry) Detectors() []Detector {
	r.mu.RLock()
	out := make([]Detector, 0, len(r.detectors))
	for k, c := range r.detectors {
		out = append(out, Detector{Component: k.component, Name: k.name, Confidence: c})
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Component != out[j].Component {
			return out[i].Component < out[j].Component
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func checkType(t Type) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s: %s", ErrInvalidType, t.Name, fmt.Sprintf(format, args...))
	}
	if len(t.Name) > maxTypeName || !typeNamePattern.MatchString(t.Name) {
		return fmt.Errorf("%w: %q does not match the signal.type pattern", ErrInvalidType, t.Name)
	}
	if strings.TrimSpace(t.Title) == "" {
		return bad("no title")
	}
	if len(t.Dispositions) == 0 {
		return bad("no disposition")
	}
	for i, d := range t.Dispositions {
		if !d.Valid() {
			return bad("unknown disposition %q", d)
		}
		if slices.Contains(t.Dispositions[:i], d) {
			return bad("disposition %q listed twice", d)
		}
	}
	if len(t.Severity) == 0 {
		return bad("no default severity")
	}
	if t.Attribute != nil {
		if !attributeNamePattern.MatchString(t.Attribute.Name) {
			return bad("attribute name %q", t.Attribute.Name)
		}
		for i, v := range t.Attribute.Values {
			if v == AnyValue || slices.Contains(t.Attribute.Values[:i], v) {
				return bad("attribute value %q is empty or repeated", v)
			}
		}
	}
	type rowKey struct {
		d Disposition
		v string
	}
	seen := map[rowKey]bool{}
	for _, row := range t.Severity {
		if !row.Severity.Valid() {
			return bad("severity %q", row.Severity)
		}
		if !slices.Contains(t.Dispositions, row.Disposition) {
			return bad("a severity row names disposition %q, which the type cannot have", row.Disposition)
		}
		if row.Value != AnyValue {
			if t.Attribute == nil {
				return bad("a severity row names value %q but the type has no attribute", row.Value)
			}
			if len(t.Attribute.Values) > 0 && !slices.Contains(t.Attribute.Values, row.Value) {
				return bad("a severity row names value %q outside the attribute's values", row.Value)
			}
		}
		k := rowKey{row.Disposition, row.Value}
		if seen[k] {
			return bad("two severity rows for %q/%q", row.Disposition, row.Value)
		}
		seen[k] = true
	}
	// Coverage: every disposition, and with a closed attribute every value,
	// has a severity.
	for _, d := range t.Dispositions {
		if seen[rowKey{d, AnyValue}] {
			continue
		}
		if t.Attribute == nil || len(t.Attribute.Values) == 0 {
			return bad("no severity row for disposition %q", d)
		}
		for _, v := range t.Attribute.Values {
			if !seen[rowKey{d, v}] {
				return bad("no severity row for disposition %q and %s %q", d, t.Attribute.Name, v)
			}
		}
	}
	if t.Window < 0 || t.Window > MaxWindow || (t.Window != 0 && t.Window < time.Second) {
		return bad("window %s is outside 1s to %s", t.Window, MaxWindow)
	}
	if t.Key != "" && t.Key != KeyDedup && t.Key != KeySubject {
		return bad("window key %q", t.Key)
	}
	if t.NoCoalesce && (t.Window != 0 || t.Key != "") {
		return bad("a type that never coalesces sets no window and no window key")
	}
	if len(t.DedupLabels) > 0 && (t.NoCoalesce || t.EffectiveKey() != KeyDedup) {
		return bad("dedup labels need the dedup_key window key")
	}
	for i, prefix := range t.DedupLabels {
		name, ok := Name(strings.TrimSuffix(prefix, ":"))
		if !strings.HasSuffix(prefix, ":") || strings.Count(prefix, ":") != 1 || !ok || name+":" != prefix ||
			slices.Contains(t.DedupLabels[:i], prefix) {
			return bad("dedup label %q is not one label prefix ending in \":\"", prefix)
		}
	}
	return nil
}

func cloneType(t Type) Type {
	t.Dispositions = slices.Clone(t.Dispositions)
	t.Severity = slices.Clone(t.Severity)
	t.DedupLabels = slices.Clone(t.DedupLabels)
	if t.Attribute != nil {
		a := *t.Attribute
		a.Values = slices.Clone(a.Values)
		t.Attribute = &a
	}
	return t
}
