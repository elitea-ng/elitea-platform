package securitysignal

// The automatic and manual responses of ADR-0058 decision 5 (stories E5.14a
// #2416 and E5.14b #2676; owner decision of 2026-12-10, no ADR amendment):
// taxonomy 1.19.0. Each start and each end of a response that restricts a
// person is a signal, resource.user_restricted, modelled on
// resource.suspended:
//
//   - a throttle start (disposition throttled) and an approval escalation
//     start (approval_required) are medium: the signal that caused the
//     response already paged, so the start is a consequence and not a new
//     detection;
//   - an end (observed) is info and never pages;
//   - every start and end is its own fact: the type never coalesces;
//   - it is not a floor type.
//
// The actor is the restricted person (role subject); the labels are kind:,
// cause:, ended_by: (an end only), response: (the response row id) and
// related_event: (the event id of the signal that caused it, exported as
// OCSF finding_info.related_events). The free-text note of a manual action
// is never in the signal.

// TypeUserRestricted is a response that restricts a person started or ended.
const TypeUserRestricted = "resource.user_restricted"

// The labels of resource.user_restricted.
const (
	LabelResponseKind    = "kind:"
	LabelResponseCause   = "cause:"
	LabelResponseEndedBy = "ended_by:"
	LabelResponseID      = "response:"
	// LabelRelatedEvent names the signal that caused the response.
	LabelRelatedEvent = "related_event:"
)

// responseTypesV1 is registered through builtinSets (taxonomy 1.19.0).
var responseTypesV1 = []Type{
	{
		Name: TypeUserRestricted, Title: "Response restricting a person started or ended",
		Dispositions: []Disposition{throttled, approvalRequired, observed},
		Severity: []SeverityRow{
			{Disposition: throttled, Value: AnyValue, Severity: SeverityMedium},
			{Disposition: approvalRequired, Value: AnyValue, Severity: SeverityMedium},
			{Disposition: observed, Value: AnyValue, Severity: SeverityInfo},
		},
		NoCoalesce: true,
	},
}
