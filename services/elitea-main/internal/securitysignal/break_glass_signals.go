package securitysignal

// The producer of the break-glass signals of ADR-0059 R2.4 (issue #2518),
// each derived from one security audit event in the transaction that
// appended it (the append observer, InstallAuditSignals):
//
//   - admin.elevation/started (every start path, sealed included) gives
//     access.break_glass_activated (critical). An activation on the self or
//     sealed path, where no approver was involved, carries approver:none.
//   - admin.elevation/denied, and the decision event of a refused sealed
//     sign-in (admin.elevation.sealed_signin_refused), give
//     access.break_glass_refused (high). A refused sign-in names no person:
//     its window key is the keyed client digest the event carries.
//   - admin.elevation/unreviewed (the move to unreviewed_no_reviewer) gives
//     access.break_glass_review_overdue with the rating terminal (critical).
//     The daily raise before it has no audit event: the reconciler ingests
//     it in its own transaction (IngestReviewOverdue).
//   - admin.elevation/local_admin_signin (the Form sign-in of R2.15) gives
//     access.admin_local_signin (high), at most one per person per day.
//   - admin.access.changed of kind break_glass_approval with the reason code
//     approval_off_requested gives platform.control_disabled with the change
//     kind break_glass_approval_off (critical).
//
// A signal carries ids and codes only: never a reason text, a note text or
// anything the caller of a refused sign-in supplied.

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// breakGlassSignalNamespace makes a signal's event id from its source
// (UUIDv5), so a redelivered source gives the same id and the ingest stores
// it once.
var breakGlassSignalNamespace = uuid.MustParse("a3d5c0e2-61b4-5f7e-8a29-4c0f1e7b9d36")

// Facts named by the events, mirrored from internal/adminaccess (this
// package sits below it; adminaccess's tests pin that they agree).
const (
	// SealedSignInRefusedAction is adminaccess.SealedSignInRefusedAction.
	SealedSignInRefusedAction = "admin.elevation.sealed_signin_refused"
	// ReasonApprovalOffRequested is the reason code of the approval switch
	// event that switches approval off (R2.2a).
	ReasonApprovalOffRequested = "approval_off_requested"
	pathSelf                   = "self"
	pathSealed                 = "sealed"
)

// Labels of the break-glass signals.
const (
	// LabelPath is the elevation's path (approved, self, sealed).
	LabelPath = "path:"
	// LabelLevel is the elevation's level (admin, super_admin).
	LabelLevel = "level:"
	// LabelApprover is approver:none for an activation with no approver.
	LabelApprover = "approver:"
	// LabelCause is the cause of a refusal: the sealed refusal code, or
	// denied.
	LabelCause = "cause:"
	// LabelDenialReason is the reason code of a denied request.
	LabelDenialReason = "denial_reason:"
	// LabelCredential is the sealed credential a refused sign-in named.
	LabelCredential = "credential:"
	// LabelChange is the change kind of platform.control_disabled (the
	// value of its severity attribute change, which the ledger row does not
	// otherwise carry).
	LabelChange = "change:"
)

// UnknownClientKey is the client key of a refused sealed sign-in whose
// event names no client digest.
const UnknownClientKey = "unknown"

// CauseDenied is the cause label of a denied elevation request.
const CauseDenied = "denied"

// DeriveBreakGlassSignal answers the signal one security audit event gives
// under R2.4, and false for an event that gives none.
func DeriveBreakGlassSignal(e securityaudit.SecurityEvent) (Input, bool) {
	switch e.Type {
	case securityaudit.TypeAdminElevation:
		return deriveElevationSignal(e)
	case securityaudit.TypeDecision:
		return deriveSealedRefusal(e)
	case securityaudit.TypeAdminAccessChanged:
		return deriveApprovalOff(e)
	}
	return Input{}, false
}

func deriveElevationSignal(e securityaudit.SecurityEvent) (Input, bool) {
	c := e.Elevation
	if c == nil {
		return Input{}, false
	}
	var signalType, rating string
	labels := []string{LabelAuditEvent + e.ID}
	switch c.Action {
	case securityaudit.ElevationStarted:
		signalType, rating = TypeBreakGlassActivated, RatingDefault
		labels = append(labels, LabelPath+c.Path, LabelLevel+c.Level)
		// Only the two paths without an approver: an empty or unknown path
		// claims nothing.
		if c.Path == pathSelf || c.Path == pathSealed {
			labels = append(labels, LabelApprover+"none")
		}
	case securityaudit.ElevationDenied:
		signalType, rating = TypeBreakGlassRefused, RatingDefault
		labels = append(labels, LabelCause+CauseDenied, LabelLevel+c.Level)
		if code, ok := reasonValue(e.Reasons, "denial_reason:"); ok {
			labels = append(labels, LabelDenialReason+code)
		}
	case securityaudit.ElevationUnreviewed:
		signalType, rating = TypeBreakGlassReviewOverdue, RatingTerminal
		labels = append(labels, LabelPath+c.Path, LabelLevel+c.Level)
	case securityaudit.ElevationLocalAdminSignin:
		if !c.UserID.Valid() {
			// The window is per person: a sign-in that names nobody would
			// share one window with every other such sign-in. The Form
			// sign-in recorder never writes one (formsignin.Record).
			return Input{}, false
		}
		signalType, rating = TypeAdminLocalSignin, RatingDefault
	default:
		return Input{}, false
	}
	if c.ElevationID != "" {
		labels = append(labels, LabelElevation+c.ElevationID)
	}
	labels = append(labels, LabelRating+rating, LabelSource+c.Source)
	return Input{
		EventID:        signalEventID(e.ID, signalType),
		Time:           e.Time,
		Actor:          elevatedPerson(c.UserID),
		TraceID:        e.CorrelationID,
		Type:           signalType,
		Disposition:    DispositionObserved,
		AttributeValue: rating,
		Labels:         grammarLabels(labels),
	}, true
}

// deriveSealedRefusal: one refused sealed sign-in. The client digest is a
// keyed digest of the client (the address is never recorded); as the
// ClientKey it keys the window of a signal that names no person.
func deriveSealedRefusal(e securityaudit.SecurityEvent) (Input, bool) {
	if e.Action != SealedSignInRefusedAction || e.Effect != securityaudit.EffectDeny {
		return Input{}, false
	}
	// The refusal recorder always writes the digest; a refusal without one
	// is still raised (a floor type is never skipped), under one fixed
	// client key.
	client, ok := reasonValue(e.Reasons, "client:")
	if !ok || client == "" {
		client = UnknownClientKey
	}
	labels := []string{LabelAuditEvent + e.ID, LabelRating + RatingDefault}
	if cause, ok := reasonValue(e.Reasons, "cause:"); ok {
		labels = append(labels, LabelCause+cause)
	}
	// The credential label names a stored credential id only (the writer
	// sets the resource id from the credential row, never from the form).
	if e.ResourceType == "sealed_credential" {
		if id, err := uuid.Parse(e.ResourceID); err == nil && id.String() == e.ResourceID {
			labels = append(labels, LabelCredential+e.ResourceID)
		}
	}
	return Input{
		EventID:        signalEventID(e.ID, TypeBreakGlassRefused),
		Time:           e.Time,
		Actor:          InputActor{Type: "unknown", Role: "subject"},
		TraceID:        e.CorrelationID,
		Type:           TypeBreakGlassRefused,
		Disposition:    DispositionObserved,
		AttributeValue: RatingDefault,
		ClientKey:      client,
		Labels:         grammarLabels(labels),
	}, true
}

// deriveApprovalOff: the approval switch of the break_glass section was
// switched off (written when requested, though it takes effect after the
// delay).
func deriveApprovalOff(e securityaudit.SecurityEvent) (Input, bool) {
	c := e.Access
	if c == nil || c.Kind != securityaudit.AccessBreakGlassApproval || c.ReasonCode != ReasonApprovalOffRequested {
		return Input{}, false
	}
	labels := []string{LabelAuditEvent + e.ID, LabelChange + ChangeBreakGlassApprovalOff, LabelKind + string(c.Kind)}
	if c.ElevationID != "" {
		labels = append(labels, LabelElevation+c.ElevationID)
	}
	return Input{
		EventID:        signalEventID(e.ID, TypeControlDisabled),
		Time:           e.Time,
		Actor:          adminAccessActor(e),
		TraceID:        e.CorrelationID,
		Type:           TypeControlDisabled,
		Disposition:    DispositionObserved,
		AttributeValue: ChangeBreakGlassApprovalOff,
		Labels:         grammarLabels(labels),
	}, true
}

// TypeControlDisabled is the ADR-0058 type a detection-weakening change
// raises.
const TypeControlDisabled = "platform.control_disabled"

// ReviewOverdue is one daily raise of an overdue review (R2.9b), which has
// no audit event of its own.
type ReviewOverdue struct {
	ElevationID uuid.UUID
	// UserID is the person elevated.
	UserID objectids.UserID
	Level  string
	Path   string
	// At is the reconciler's time of the raise; its UTC day keys the event
	// id, so a replay of the same day is stored once and each day's raise
	// has its own row.
	At time.Time
}

// DeriveReviewOverdue answers the high access.break_glass_review_overdue of
// one daily raise.
func DeriveReviewOverdue(r ReviewOverdue) Input {
	day := r.At.UTC().Format(time.DateOnly)
	labels := []string{
		LabelElevation + r.ElevationID.String(), LabelPath + r.Path, LabelLevel + r.Level,
		LabelRating + RatingDefault, LabelSource + securityaudit.ElevationSourceSystem,
	}
	return Input{
		EventID:        signalEventID(r.ElevationID.String()+"\x00"+day, TypeBreakGlassReviewOverdue),
		Time:           r.At,
		Actor:          elevatedPerson(r.UserID),
		Type:           TypeBreakGlassReviewOverdue,
		Disposition:    DispositionObserved,
		AttributeValue: RatingDefault,
		Labels:         grammarLabels(labels),
	}
}

// IngestReviewOverdue ingests one daily raise on tx, the reconciler's
// transaction. The caller runs it under a savepoint and drops its error
// (counted here): a failed signal never fails the reconciler pass.
func (i *Ingester) IngestReviewOverdue(ctx context.Context, tx pgx.Tx, r ReviewOverdue) error {
	in := DeriveReviewOverdue(r)
	if _, err := i.Ingest(ctx, tx, in); err != nil {
		i.logDropped(ctx, in, "elevation:"+r.ElevationID.String(), err)
		return err
	}
	return nil
}

func signalEventID(source, signalType string) string {
	return uuid.NewSHA1(breakGlassSignalNamespace, []byte(source+"\x00"+signalType)).String()
}

func elevatedPerson(userID objectids.UserID) InputActor {
	if userID.Valid() {
		return InputActor{Type: "user", UserID: userID, Role: "subject"}
	}
	return InputActor{Type: "unknown", Role: "subject"}
}

// reasonValue answers the value of the first reason code with prefix.
func reasonValue(reasons []string, prefix string) (string, bool) {
	for _, reason := range reasons {
		if value, ok := strings.CutPrefix(reason, prefix); ok {
			return value, true
		}
	}
	return "", false
}

// grammarLabels keeps the labels that pass the label grammar of ingest
// (Name): a label that fails it would be dropped there, so it is not built.
// A label with an empty value ("path:" of an event that names no path) is
// not built either.
func grammarLabels(labels []string) []string {
	out := labels[:0]
	for _, label := range labels {
		if strings.HasSuffix(label, ":") {
			continue
		}
		if v, ok := Name(label); ok {
			out = append(out, v)
		}
	}
	return out
}
