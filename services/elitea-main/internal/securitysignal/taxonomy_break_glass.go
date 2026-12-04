package securitysignal

import "time"

// The four break-glass types of ADR-0059 decision 8 ("Signals (ADR-0058)"),
// story R2.4, issue #2518. They are derived from security audit events in
// the transaction that appended them (break_glass_signals.go), except the
// daily raise of an overdue review, which has no audit event and is ingested
// by the elevation reconciler's pass in its own transaction
// (Ingester.IngestReviewOverdue). The OCSF class of each type is
// ADR-0058's (#2627).
//
// Windows (coordinator decision for #2518, 2026-12-03):
//   - access.break_glass_activated and access.break_glass_review_overdue
//     never coalesce: every activation and every overdue step is its own
//     ledger row.
//   - access.break_glass_refused keeps the default window keyed by the dedup
//     key. A refused sealed sign-in names no person, so its key holds the
//     keyed client digest: refusals from one client in one 60 s window are
//     one ledger row whose window counts them (the "repeated" of the ADR),
//     and a flood stays bounded; two clients are two rows. A denial names its
//     requester, so its key is per requester: two people denied within a
//     minute are two rows, and two denials of one person within one window
//     fold into one row whose window counts the second.
//   - access.admin_local_signin is one signal per person per UTC day
//     (Window 24h, KeySubject, owning partition 0). It is derived from the
//     Form sign-in event only: a sealed sign-in starts an elevation, whose
//     started event gives access.break_glass_activated on its own row, so no
//     break-glass sign-in can fold into the daily window.
//
// The three access.break_glass_* types are floor types (IsFloorType).

// The type names.
const (
	TypeBreakGlassActivated     = "access.break_glass_activated"
	TypeBreakGlassRefused       = "access.break_glass_refused"
	TypeBreakGlassReviewOverdue = "access.break_glass_review_overdue"
	TypeAdminLocalSignin        = "access.admin_local_signin"
)

// RatingTerminal: the move of an elevation to unreviewed_no_reviewer, the
// last raise of its overdue review.
const RatingTerminal = "terminal"

// LocalSigninWindow is the window of access.admin_local_signin: one signal
// per person per day.
const LocalSigninWindow = 24 * time.Hour

// breakGlassTypesV1 is registered through builtinSets (taxonomy 1.2.0).
var breakGlassTypesV1 = []Type{
	{
		Name:         TypeBreakGlassActivated,
		Title:        "Break-glass elevation started",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Attribute:    &Attribute{Name: RatingAttribute, Values: []string{RatingDefault}},
		Severity: []SeverityRow{
			{Disposition: observed, Value: RatingDefault, Severity: SeverityCritical},
		},
	},
	{
		Name:         TypeBreakGlassRefused,
		Title:        "Break-glass sign-in refused or elevation request denied",
		Dispositions: []Disposition{observed},
		Attribute:    &Attribute{Name: RatingAttribute, Values: []string{RatingDefault}},
		Severity: []SeverityRow{
			{Disposition: observed, Value: RatingDefault, Severity: SeverityHigh},
		},
	},
	{
		Name:         TypeBreakGlassReviewOverdue,
		Title:        "Review of an ended break-glass elevation is overdue",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Attribute:    &Attribute{Name: RatingAttribute, Values: []string{RatingDefault, RatingTerminal}},
		Severity: []SeverityRow{
			{Disposition: observed, Value: RatingDefault, Severity: SeverityHigh},
			{Disposition: observed, Value: RatingTerminal, Severity: SeverityCritical},
		},
	},
	{
		Name:         TypeAdminLocalSignin,
		Title:        "Administrator signed in with Form while an identity provider is enabled",
		Dispositions: []Disposition{observed},
		Window:       LocalSigninWindow,
		Key:          KeySubject,
		Attribute:    &Attribute{Name: RatingAttribute, Values: []string{RatingDefault}},
		Severity: []SeverityRow{
			{Disposition: observed, Value: RatingDefault, Severity: SeverityHigh},
		},
	},
}
