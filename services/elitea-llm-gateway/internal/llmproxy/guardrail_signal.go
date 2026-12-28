package llmproxy

// guardrail_signal.go — one security signal per non-pass guardrail verdict
// (ADR-0058 section 3, story E1.4b, issue 2646).
//
// When the request ends (recordGuardrailVerdicts, deferred by every handler
// so that it runs after the last stage), each merged verdict is converted
// into at most one signal and handed to the asynchronous publisher
// (internal/signalpub, E1.4a). The conversion builds a small struct; Publish
// is a non-blocking channel send. The application id is resolved by the
// publisher's worker, off the request path. A blocked request has already
// written its refusal when this runs, and nothing here can delay or fail it.
//
// What the signal holds:
//   - the event id of the verdict (its event_id column in
//     gateway.guardrail_verdicts), so that reconcile (E1.9a, #2350) and the
//     stream carry one id and ingest keeps one row;
//   - the type, disposition and detector class from the shared mapping
//     (libs/go/guardrailoutcome.MapVerdict) and the class's declared
//     confidence (DetectorClasses);
//   - the detector component, class and detector type, never the governance
//     entry or the detector names that an administrator typed (the verdict
//     row with the same event id holds those);
//   - the verdict's bounded labels, the stage, the route template, the
//     signed project, user and execution ids, the time the verdict reached
//     its outcome (Verdict.DecidedAt);
//   - the locator of the first finding (part index and byte range,
//     integers), none for a streamed output verdict;
//   - on the verdict that refused the request only, the support reference
//     minted when the refusal was decided (E6.8, issue 2680).
//
// No content, no matched text, no row or detector name reaches a signal or a
// log line here.

import (
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// signalContextLabels is the room a verdict signal leaves in the 16 labels
// of a signal for the two context labels elitea-main adds at decode
// (stage:<stage>, route:<template>).
const signalContextLabels = 2

// recordGuardrailVerdicts hands the request's verdicts to the request log
// and publishes one security signal per non-pass verdict. Handlers defer it,
// so it runs after the last stage.
func (h *Handler) recordGuardrailVerdicts(ctx *schemas.BifrostContext, r *http.Request) {
	col, ok := ctx.Value(guardrailCollectorKey{}).(*guardrail.Collector)
	if !ok {
		return
	}
	verdicts := col.Verdicts()
	requestlog.FromContext(ctx).SetGuardrailVerdicts(verdicts)
	if h.signals == nil {
		return
	}
	enrichment := requestlog.FromContext(ctx)
	src := verdictSignalSource{identity: identityFromHeaders(r.Header), route: routeTemplate(r), at: time.Now()}
	for _, v := range verdicts {
		if s, ok := verdictSignal(v, src); ok {
			// A verdict that refused carries its refusal's reference: the one
			// minted when the refusal was decided (logGuardrailRefusal), or one
			// minted here for a refusal written elsewhere (a streamed block, a
			// fail-closed outage). A verdict that did not refuse carries none.
			if refusingDisposition(s.Disposition) {
				s.NoticeReference = enrichment.NoticeReference(guardrailNoticeKey(&v))
			}
			h.signals.Publish(s)
		}
	}
}

// verdictSignalSource is the request context a verdict signal carries.
type verdictSignalSource struct {
	identity identity
	route    string
	at       time.Time
}

// routeTemplate is the chi route pattern of r, "" when it has none.
func routeTemplate(r *http.Request) string {
	if rc := chi.RouteContext(r.Context()); rc != nil {
		return rc.RoutePattern()
	}
	return ""
}

// verdictSignal converts one verdict into its signal, and false when the
// verdict gives none (a pass, a prompt_injection finding, an unknown
// detector type: guardrailoutcome.MapVerdict) or its event id is missing.
func verdictSignal(v guardrail.Verdict, src verdictSignalSource) (signalpub.Signal, bool) {
	m, ok := guardrailoutcome.MapVerdict(v.DetectorType, v.Labels, v.Outcome)
	if !ok {
		return signalpub.Signal{}, false
	}
	id, err := signalpub.ParseEventID(v.EventID.String())
	if err != nil || v.EventID == uuid.Nil {
		return signalpub.Signal{}, false
	}
	typ, err := signalpub.ParseType(m.Type)
	if err != nil {
		return signalpub.Signal{}, false
	}
	disposition, err := signalpub.ParseDisposition(m.Disposition)
	if err != nil {
		return signalpub.Signal{}, false
	}
	at := v.DecidedAt
	if at.IsZero() {
		at = src.at
	}
	s := signalpub.NewSignal(id, typ, disposition, at)
	if c, ok := guardrailoutcome.DetectorConfidence(m.Detector); ok {
		s.Confidence = signalpub.Confidence(c)
	}
	s.Detector = signalDetector(m.Detector, v.DetectorType)
	s.Labels = signalLabels(v.Labels)
	s.ProjectID = parseProjectID(src.identity.projectID)
	s.UserID = signalUser(src.identity.userID)
	if e, err := signalpub.ParseExecutionID(src.identity.executionID); err == nil {
		s.ExecutionID = e
	}
	switch v.Stage {
	case guardrail.StageInput:
		s.Stage = signalpub.StageInput
	case guardrail.StageOutput:
		s.Stage = signalpub.StageOutput
	}
	if rt, err := signalpub.ParseRouteTemplate(src.route); err == nil {
		s.Route = rt
	}
	if l := v.Locator; l != nil && !v.Windowed {
		s.Locator = signalLocator(*l)
	}
	// A prompt attack (E1.6b, #2647): the origin and the actor role of the
	// shared table, and the provenance of an injection.
	switch m.Origin {
	case guardrailoutcome.OriginClient:
		s.Origin = signalpub.OriginClient
	case guardrailoutcome.OriginClientAttested:
		// A registered desktop's signed request (E9.11b): attested, never
		// server. Main marks its provenance claimed.
		s.Origin = signalpub.OriginClientAttested
	}
	switch m.ActorRole {
	case guardrailoutcome.ActorAffected:
		s.ActorRole = signalpub.ActorAffected
	case guardrailoutcome.ActorSubject:
		s.ActorRole = signalpub.ActorSubject
	}
	switch {
	case m.Type == guardrailoutcome.SignalPromptInjection && v.Provenance != nil && !v.Provenance.SelfSupplied:
		s.Provenance = signalProvenance(v.Provenance)
	case m.Type == guardrailoutcome.SignalJailbreak && m.Origin == guardrailoutcome.OriginServer &&
		selfSuppliedOnly(v.Labels) && v.Provenance != nil && v.Provenance.SelfSupplied:
		// A jailbreak in the caller's own attachment, skill or message
		// (E1.18b, #2652): the provenance names the part and claims
		// self_supplied; Main verifies the claim against the record.
		s.Provenance = signalProvenance(v.Provenance)
	}
	return s, true
}

// signalProvenance is the wire provenance of an injection verdict; a value
// that does not parse is left out (the kind falls back to tool_result, the
// gateway's default kind of an untrusted part), never the signal.
func signalProvenance(p *guardrail.Provenance) *signalpub.Provenance {
	if p == nil {
		return nil
	}
	kind, err := signalpub.ParseProvenanceKind(p.Kind)
	if err != nil {
		kind = signalpub.ProvenanceKind(guardrail.ProvenanceToolResult)
	}
	out := &signalpub.Provenance{Kind: kind, SelfSupplied: p.SelfSupplied}
	if v, err := signalpub.ParseProvenanceName(p.Toolkit); err == nil {
		out.Toolkit = v
	}
	if v, err := signalpub.ParseProvenanceName(p.DocumentID); err == nil {
		out.DocumentID = v
	}
	if v, err := signalpub.ParseRecordID(p.SourceRecordID); err == nil {
		out.SourceRecordID = v
	}
	if v, err := signalpub.ParseDigest(p.Digest); err == nil {
		out.Digest = v
	}
	return out
}

// selfSuppliedOnly reports whether a prompt-attack verdict was found in
// content the caller supplied (found_in:self_supplied) and not in their
// typed turn: the jailbreak whose type rests on the author mark.
func selfSuppliedOnly(labels []string) bool {
	self := guardrailoutcome.FoundInLabel(guardrailoutcome.FoundInSelfSupplied)
	own := guardrailoutcome.FoundInLabel(guardrailoutcome.FoundInUserTurn)
	return slices.Contains(labels, self) && !slices.Contains(labels, own)
}

// signalDetector names the detector class; nil when a token does not parse
// (every class and detector type is a code constant that does).
func signalDetector(class, detectorType string) *signalpub.Detector {
	component, err1 := signalpub.ParseToken(guardrailoutcome.SignalComponent)
	name, err2 := signalpub.ParseToken(class)
	typ, err3 := signalpub.ParseToken(detectorType)
	if err1 != nil || err2 != nil || err3 != nil {
		return nil
	}
	return &signalpub.Detector{Component: component, Name: name, Type: typ}
}

// signalLabels is the verdict's labels that fit a signal: each parsed, the
// confidence, claimed_part, origin and found_in labels first, at most signalpub.MaxLabels
// minus the context labels.
func signalLabels(labels []string) signalpub.Labels {
	limit := signalpub.MaxLabels - signalContextLabels
	var first, rest signalpub.Labels
	for _, l := range labels {
		p, err := signalpub.ParseLabel(l)
		if err != nil {
			continue
		}
		if guardrailoutcome.LeadingLabel(l) {
			first = append(first, p)
			continue
		}
		rest = append(rest, p)
	}
	out := append(first, rest...)
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// signalUser is the user a security signal names: the zero id when the call
// has no user. A request whose user id cannot be read is refused at the
// identity check before any signal is built, and a signal only reports, so
// text that is not a GUID names no one here.
func signalUser(s string) objectids.UserID {
	user, err := userFromText(s)
	if err != nil {
		return objectids.UserID{}
	}
	return user
}

// refusingDisposition reports whether a verdict's disposition refused the
// request, so a person was shown a refusal with a support reference.
func refusingDisposition(d signalpub.Disposition) bool {
	switch string(d) {
	case guardrailoutcome.DispositionBlocked, guardrailoutcome.DispositionErrorClosed:
		return true
	}
	return false
}

// signalLocator is the wire locator of a verdict's locator. A step reference
// (E7.5, #2685) changes what the range is relative to (the envelope's inner
// text), so one that is not a valid StepRef drops the whole locator rather
// than leave an inner range without its step.
func signalLocator(l guardrail.Locator) *signalpub.Locator {
	out := &signalpub.Locator{PartIndex: l.Part, Start: l.Start, End: l.End}
	if l.Step == "" {
		return out
	}
	step, err := signalpub.ParseStepRef(l.Step)
	if err != nil {
		return nil
	}
	out.Step = step
	return out
}
