package auditexport

// What a change to a sink announces (ADR-0058 section 6 "A sink is a path
// out of the deployment, so a change to one is loud", story E4.1b, issue
// 2660).
//
// ClassifyChange is a pure function from the record before and after a write
// to the changes it makes, read off one data table (sinkChangeKinds): every
// widening kind raises platform.sink_changed (high, a floor type), every
// narrowing kind raises platform.control_disabled with its change label
// (decision 8). RaiseSinkChange writes one config.changed security audit
// event, marked with those kinds, in the transaction of the write, so the
// change and its signals commit together and a rolled-back write leaves
// neither (the audit observer, securitysignal.InstallAuditSignals, raises
// them). E4.3a (#2390) calls it on create, update and delete; the backfill
// (RequestBackfill) raises its own.
//
// The identity mode is not a column of SinkState: SetIdentityMode (E0.9b)
// raises its own platform.sink_changed, so one change never raises twice.
// The project excerpt switch is E7.2.

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// SinkState is what a change to a sink is classified on: whether it exists
// and is enabled, its target, its filter and its signal switch.
type SinkState struct {
	ID      string
	Name    string
	Origin  string
	Project int64
	Enabled bool
	// Target is the receiver; a change of type, target or options (the
	// private egress names) is a target change.
	Type    string
	Target  string
	Options map[string]any
	Filter  StoredFilter
	// SignalsEnabled is the signal switch; nil is unset (the install
	// default, signals_switch.go).
	SignalsEnabled *bool
}

// The platform.sink_changed change kinds of a sink write.
const (
	SinkChangeCreated              = "sink_created"
	SinkChangeEnabled              = "sink_enabled"
	SinkChangeTargetChanged        = "target_changed"
	SinkChangeFilterWidened        = "filter_widened"
	SinkChangeContentLevelRaised   = "content_level_raised"
	SinkChangeSignalsOn            = "sink_signals_on"
	SinkChangeBackfillRequested    = "backfill_requested"
	sinkChangeSignal               = securitysignal.TypeSinkChanged
	sinkChangeControlDisabled      = securitysignal.TypeControlDisabled
	ActionSinkChanged              = "audit_export.sink.changed"
	ActionSinkBackfillRequested    = "audit_export.sink.backfill_requested"
	reasonPreviousContentLevel     = "previous_content_level:"
	reasonContentLevel             = "content_level:"
	reasonSinkOrigin               = "origin:"
	sinkChangeReasonStated         = "reason_stated"
	maxSinkChangeReasonCodeSegment = 64
)

// SinkChange is one change a write makes.
type SinkChange struct {
	// Kind is the label change: a SinkChange* kind, or a weakening kind of
	// securitysignal (sink_disabled, sink_filter_narrowed, sink_signals_off).
	Kind string
	// Signal is platform.sink_changed (widening) or
	// platform.control_disabled (narrowing).
	Signal string
}

// Widening reports whether the change widens what leaves.
func (c SinkChange) Widening() bool { return c.Signal == sinkChangeSignal }

// sinkChangeKind is one row of the change table: the kind, the signal it
// raises, and whether a write before -> after makes it. before is nil for
// a create, after nil for a delete.
type sinkChangeKind struct {
	kind   string
	signal string
	makes  func(before, after *SinkState) bool
}

// sinkChangeKinds is the change table: the single place that says which
// edit widens and which narrows (scripts/ci/check-weakening-kinds.mjs sees
// the narrowing kinds by their constants here).
var sinkChangeKinds = []sinkChangeKind{
	{SinkChangeCreated, sinkChangeSignal, func(b, a *SinkState) bool { return b == nil && a != nil }},
	{SinkChangeEnabled, sinkChangeSignal, func(b, a *SinkState) bool { return b != nil && a != nil && !b.Enabled && a.Enabled }},
	{SinkChangeTargetChanged, sinkChangeSignal, func(b, a *SinkState) bool { return both(b, a) && targetChanged(*b, *a) }},
	{SinkChangeFilterWidened, sinkChangeSignal, func(b, a *SinkState) bool { return both(b, a) && filterWidened(b.Filter, a.Filter) }},
	{SinkChangeContentLevelRaised, sinkChangeSignal, func(b, a *SinkState) bool {
		return both(b, a) && contentLevelRank[a.Filter.ContentLevel] > contentLevelRank[b.Filter.ContentLevel]
	}},
	{SinkChangeSignalsOn, sinkChangeSignal, func(b, a *SinkState) bool {
		return both(b, a) && !switchOn(b.SignalsEnabled) && switchOn(a.SignalsEnabled)
	}},
	{securitysignal.ChangeSinkDisabled, sinkChangeControlDisabled, func(b, a *SinkState) bool {
		return b != nil && b.Enabled && (a == nil || !a.Enabled)
	}},
	{securitysignal.ChangeSinkFilterNarrowed, sinkChangeControlDisabled, func(b, a *SinkState) bool {
		return both(b, a) && filterNarrowed(b.Filter, a.Filter)
	}},
	{securitysignal.ChangeSinkSignalsOff, sinkChangeControlDisabled, func(b, a *SinkState) bool {
		return both(b, a) && switchOn(b.SignalsEnabled) && !switchOn(a.SignalsEnabled)
	}},
}

// SinkChangeKinds lists the change table's kinds, in table order.
func SinkChangeKinds() []SinkChange {
	out := make([]SinkChange, len(sinkChangeKinds))
	for i, k := range sinkChangeKinds {
		out[i] = SinkChange{Kind: k.kind, Signal: k.signal}
	}
	return out
}

func both(b, a *SinkState) bool { return b != nil && a != nil }

// switchOn reads a stated switch; unset is not on (an administrator sink
// with no install fact is off until set, SignalSwitch).
func switchOn(v *bool) bool { return v != nil && *v }

func targetChanged(b, a SinkState) bool {
	if b.Type != a.Type || b.Target != a.Target {
		return true
	}
	// An OAuth2 sink's token endpoint receives its client credential.
	if optionString(b.Options, OptionOAuth2TokenURL) != optionString(a.Options, OptionOAuth2TokenURL) {
		return true
	}
	return !slices.Equal(optionStrings(b.Options, OptionEgressAllowlist), optionStrings(a.Options, OptionEgressAllowlist))
}

// ClassifyChange answers the changes a write from before to after makes,
// in table order; nil before is a create, nil after a delete. A sink being
// created or deleted is classified as that alone: its filter is no change.
func ClassifyChange(before, after *SinkState) []SinkChange {
	var out []SinkChange
	for _, k := range sinkChangeKinds {
		if before == nil || after == nil {
			if k.kind != SinkChangeCreated && k.kind != securitysignal.ChangeSinkDisabled {
				continue
			}
		}
		if k.makes(before, after) {
			out = append(out, SinkChange{Kind: k.kind, Signal: k.signal})
		}
	}
	return out
}

// filterWidened: a lower minimum severity, or a source, category, project
// or explicit type the sink did not receive before. An empty list is every
// value, so going from a list to empty widens.
func filterWidened(b, a StoredFilter) bool {
	if securitysignal.Severity(a.MinSeverity).Rank() < securitysignal.Severity(b.MinSeverity).Rank() {
		return true
	}
	return listWidened(b.Sources, a.Sources) || listWidened(b.Categories, a.Categories) ||
		listWidened(b.Projects, a.Projects) || typesAdded(b.Types, a.Types)
}

// filterNarrowed: a higher minimum severity, or a source, category,
// project or explicit type the sink no longer receives.
func filterNarrowed(b, a StoredFilter) bool {
	if securitysignal.Severity(a.MinSeverity).Rank() > securitysignal.Severity(b.MinSeverity).Rank() {
		return true
	}
	return listWidened(a.Sources, b.Sources) || listWidened(a.Categories, b.Categories) ||
		listWidened(a.Projects, b.Projects) || typesAdded(a.Types, b.Types)
}

// listWidened reports whether the selection after admits a value before
// did not: empty is everything.
func listWidened[T comparable](before, after []T) bool {
	if len(before) == 0 {
		return false
	}
	if len(after) == 0 {
		return true
	}
	for _, v := range after {
		if !slices.Contains(before, v) {
			return true
		}
	}
	return false
}

// typesAdded: the explicit type list only ever adds, so empty is nothing.
func typesAdded(before, after []string) bool {
	for _, v := range after {
		if !slices.Contains(before, v) {
			return true
		}
	}
	return false
}

// SinkActor is who changed a sink.
type SinkActor = IdentityActor

// RaiseSinkChange writes one config.changed security audit event for a
// sink write, marked with every change ClassifyChange finds, in tx: the
// audit observer raises one platform.sink_changed per widening kind and one
// platform.control_disabled per narrowing kind, in the same transaction. A
// write that changes nothing writes nothing. reasonStated says whether the
// actor stated a reason (the text stays in the admin audit, ADR-0059
// decision 6). The event carries codes only: the kinds, the origin and the
// content levels, never the target or a filter value.
func RaiseSinkChange(ctx context.Context, tx pgx.Tx, appender auditAppender, actor SinkActor, before, after *SinkState, reasonStated bool) ([]SinkChange, error) {
	return appendSinkWrite(ctx, tx, appender, sinkWrite{action: ActionSinkChanged, actor: actor, before: before, after: after, reasonStated: reasonStated})
}

// sinkWrite is one sink write's audit event: RaiseSinkChange's (written
// only when the write makes a change of the table), or an administrator
// sink write's (always written, with the names of the fields it changed,
// sinkstore.go).
type sinkWrite struct {
	action        string
	actor         SinkActor
	before, after *SinkState
	reasonStated  bool
	// always writes the event when the write makes no change of the table.
	always bool
	// codes are more reason codes: the changed field names.
	codes []string
	// system is the principal of a write no user makes ("system:..."),
	// in place of actor.
	system string
}

// appendSinkWrite writes w's config.changed event, marked with every change
// ClassifyChange finds, in tx.
func appendSinkWrite(ctx context.Context, tx pgx.Tx, appender auditAppender, w sinkWrite) ([]SinkChange, error) {
	changes := ClassifyChange(w.before, w.after)
	if len(changes) == 0 && !w.always {
		return nil, nil
	}
	if appender == nil {
		a, err := securityaudit.NewPostgresAppender("elitea-main")
		if err != nil {
			return nil, fmt.Errorf("the audit appender: %w", err)
		}
		appender = a
	}
	state := w.after
	if state == nil {
		state = w.before
	}
	reasons := []string{reasonSinkOrigin + state.Origin}
	if w.before != nil && w.after != nil && w.before.Filter.ContentLevel != w.after.Filter.ContentLevel {
		reasons = append(reasons, reasonPreviousContentLevel+w.before.Filter.ContentLevel, reasonContentLevel+w.after.Filter.ContentLevel)
	}
	reasons = append(reasons, w.codes...)
	if w.reasonStated {
		reasons = append(reasons, sinkChangeReasonStated)
	}
	event := sinkChangeEvent(w.action, *state, w.actor, reasons)
	if w.system != "" {
		event.PrincipalRef = w.system
	}
	for _, c := range changes {
		if c.Widening() {
			securityaudit.MarkSinkWidened(&event, c.Kind)
		} else {
			securityaudit.MarkControlDisabled(&event, c.Kind)
		}
	}
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return nil, fmt.Errorf("append the sink change audit event: %w", err)
	}
	return changes, nil
}

// sinkChangeEvent is the config.changed event of a sink write.
func sinkChangeEvent(action string, state SinkState, actor SinkActor, reasons []string) securityaudit.SecurityEvent {
	kept := make([]string, 0, len(reasons))
	for _, r := range reasons {
		if len(r) <= maxSinkChangeReasonCodeSegment && securityaudit.IsReasonCode(r) {
			kept = append(kept, r)
		}
	}
	return securityaudit.SecurityEvent{
		Type:            securityaudit.TypeConfigChanged,
		Action:          action,
		Effect:          securityaudit.EffectAllow,
		Reasons:         kept,
		PrincipalRef:    actor.principal(),
		ResourceType:    sinkResourceType,
		ResourceID:      state.ID,
		TenantProjectID: objectids.ProjectIDFromInt64(state.Project),
	}
}
