package securitysignal

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// content_level.go: the content level a signal is exported at (ADR-0058
// decision 7, stories E7.1a issue 2429 and E7.2a issue 2430).
//
// Three controls bound it. The platform administrator sets the ceiling
// (security_signals.content_level_ceiling) and each sink's level. The
// project's administrator sets the per-project excerpt switch
// (elitea_runtime.security_signal_project_content, shared 0383). The
// excerpt needs all three: in a deployment with one administrator they are
// one person, and the control is one decision made twice.

// The labels an exported signal carries when the reference level gives it
// no reference (E7.1a) or the excerpt level no excerpt (E7.2c, issue 2684,
// adds its own reasons with the same prefix).
const (
	LabelContentUnavailable = "content_unavailable:"
	// ContentUnavailableExpired: the step content expired before the
	// export (the step_content retention class).
	ContentUnavailableExpired = "expired"
	// ContentUnavailableNoStepContent: the signal names no stored step (a
	// direct /llm call, a desktop local turn, the caller's own turn, any
	// signal without a locator step).
	ContentUnavailableNoStepContent = "no_step_content"
	// ContentUnavailableNoKey: the signing key is missing, so no reference
	// is minted (never an unsigned one).
	ContentUnavailableNoKey = "no_key"
	// ContentUnavailableStatusUnavailable: the step content status could
	// not be read for this batch, so no reference is minted. The signal is
	// still delivered: a failed read never stops the sink.
	ContentUnavailableStatusUnavailable = "status_unavailable"

	// The reasons of the excerpt level (E7.2c, issue 2684): the signal
	// keeps its reference and carries no excerpt. Main never guesses a span.

	// ContentUnavailableReferenceOnly: the step side stores a reference
	// only (an attachment step, a filtered side with no text).
	ContentUnavailableReferenceOnly = "reference_only"
	// ContentUnavailableTruncated: the stored part was truncated, and the
	// locator's range ends past what it holds (or the part is over the
	// size the export reads).
	ContentUnavailableTruncated = "truncated"
	// ContentUnavailableRangeOutside: the locator has no byte range, or
	// the range does not fall inside the neutralised part.
	ContentUnavailableRangeOutside = "range_outside"
	// ContentUnavailableNotText: the stored part is not valid UTF-8.
	ContentUnavailableNotText = "not_text"
	// ContentUnavailableUnreadable: the stored part could not be read for
	// this batch, or does not match its recorded digest.
	ContentUnavailableUnreadable = "unreadable"
	// ContentUnavailablePseudonymous: the sink is pseudonymous. An excerpt
	// is text a person or a tool wrote and can name people, which a
	// pseudonymous sink must not receive, so it gets none.
	ContentUnavailablePseudonymous = "pseudonymous"
)

// contentLevelRank orders the levels; an unknown level ranks below
// metadata, so it clamps to metadata.
func contentLevelRank(level string) int {
	switch level {
	case ContentLevelMetadata:
		return 0
	case ContentLevelReference:
		return 1
	case ContentLevelExcerpt:
		return 2
	}
	return -1
}

// ContentLevelInputs are the three controls of one signal's export.
type ContentLevelInputs struct {
	// Ceiling is the platform ceiling (content_level_ceiling).
	Ceiling string
	// Sink is the sink record's content_level.
	Sink string
	// ProjectID is the signal's project; 0 is the platform partition.
	ProjectID objectids.ProjectID
	// ExcerptEnabled is the project's excerpt switch.
	ExcerptEnabled bool
}

// EffectiveContentLevel is the level a signal is exported at: the lower of
// the ceiling and the sink's level, and excerpt only when the ceiling and
// the sink are both excerpt and the signal's project has its switch on. A
// signal of the platform partition (no project) never gets excerpt. An
// unknown value clamps to metadata.
func EffectiveContentLevel(in ContentLevelInputs) string {
	rank := min(contentLevelRank(in.Ceiling), contentLevelRank(in.Sink))
	switch {
	case rank <= 0:
		return ContentLevelMetadata
	case rank == 1:
		return ContentLevelReference
	case !in.ProjectID.Valid() || !in.ExcerptEnabled:
		return ContentLevelReference
	default:
		return ContentLevelExcerpt
	}
}

// CarriesReference reports whether a level carries a reference: reference
// and excerpt do, metadata never.
func CarriesReference(level string) bool { return contentLevelRank(level) >= 1 }
