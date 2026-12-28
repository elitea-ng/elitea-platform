package securitysignal

// reference_mint.go: the one rule for minting a signal's evidence reference
// (ADR-0058 decision 7), shared by the export's reference content level
// (auditexport.SignalReferencer, E7.1a, issue 2429) and the console's
// signal detail (E5.4b, issue 2669), so the two cannot drift.
//
// A reference names the step side a signal's locator names, in the run
// its correlation id names, of its project. It is minted only while that
// side holds stored content, and only with a signing key: never an
// unsigned token. Without one, the reason is a content_unavailable label
// value (ContentUnavailable*).
//
// The console's purpose also mints for content that expired: the resolve
// route then answers the expiry (its time and policy) instead of content,
// which is the reason the drawer shows. The export never does: a receiver
// is told the expiry by the label, at the metadata level.

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"time"
)

// ReferencePurpose is who a reference is minted for.
type ReferencePurpose int

// The purposes.
const (
	// ReferenceForExport: a sink at the reference level (E7.1a).
	ReferenceForExport ReferencePurpose = iota
	// ReferenceForConsole: a reader of the signal detail who holds
	// runs.evidence.read (E5.4b).
	ReferenceForConsole
)

// StepReferenceKey is the step side a reference of a signal of projectID
// would name: the run is the signal's correlation id, stepRef its locator's
// step reference ("<step id>:<side>"). ok is false when any is missing or the signal
// is of the platform partition: such a signal has no reference (a direct
// /llm call, a desktop local turn, the caller's own turn).
func StepReferenceKey(projectID objectids.ProjectID, runID, stepRef string) (StepKey, bool) {
	if !projectID.Valid() || runID == "" {
		return StepKey{}, false
	}
	step, side, ok := ParseStepRef(stepRef)
	if !ok {
		return StepKey{}, false
	}
	return StepKey{ProjectID: projectID, RunID: runID, StepID: step, Side: side}, true
}

// MintStepReference answers the reference of the signal with ledger row id
// signalID for key, whose content has status at now; or, when there is
// none, the content_unavailable reason: expired content (for the export),
// no stored content (or no such step), or no signing key.
func MintStepReference(codec ReferenceCodec, purpose ReferencePurpose, signalID int64, key StepKey, status StepContentStatus, now time.Time) (token, unavailable string) {
	switch status {
	case StepContentStored:
	case StepContentExpired:
		if purpose != ReferenceForConsole {
			return "", ContentUnavailableExpired
		}
	default:
		return "", ContentUnavailableNoStepContent
	}
	token, err := codec.Mint(signalID, key.RunID, key.StepID, key.Side, now)
	if err != nil {
		// A missing key, or an id the token cannot hold: no token, never an
		// unsigned one.
		return "", ContentUnavailableNoKey
	}
	return token, ""
}
