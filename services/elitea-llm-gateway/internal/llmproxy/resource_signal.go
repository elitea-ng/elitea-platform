package llmproxy

// resource_signal.go: one security signal per delivered rate-limit,
// throttle or budget refusal (ADR-0058 section 3, story E1.5, issue 2346).
//
// A refusal is published where it is DELIVERED, never where it is computed:
// admissionVerdict* also runs for the realtime re-check and in tests, and a
// verdict that nobody writes is not a refusal. The delivery points are
// writeBudgetVerdictRefusal (every HTTP route that refuses through
// checkBudget, the audio and the image admission), the metered admit route,
// the realtime session pool at the upgrade, and the realtime session's
// refusals after the upgrade (realtime.go).
//
// What a signal is:
//   - resource.rate_limited, disposition throttled, detector
//     gateway-admission/rate_limit: a refusal of type rate_limit_error (the
//     loop breaker, an authored rate limit, an agent or user throttle, the
//     realtime session pool);
//   - resource.budget_exceeded, disposition blocked, detector
//     gateway-admission/budget: a refusal the budget gate decided at the
//     project or member ceiling (error.scope set), an image estimate that
//     does not fit included.
//
// Anything else gives no resource.* signal here: the budget outage 503, an
// unpriced model, a guardrail block, a provider's own quota answer.
//
// The event id is the request-log row's (requestlog.Enrichment.EventID,
// E1.1): the signal and its row are one fact for the ledger's idempotency
// and for reconcile (E1.9a, issue 2350). A request without a request log
// has no row and publishes nothing. A realtime session can be refused more
// than once (each refusal episode is a delivered refusal); its first one
// carries the row's id and every later one a version 5 uuid of the row's id
// and the episode number, so each id is deterministic from the request.
//
// FLOOD: a rate limit costs the caller nothing and one client can drive it
// at will. This file deliberately only publishes, one signal per delivered
// refusal, through the bounded non-blocking buffer of internal/signalpub
// (a full buffer drops and counts). The route table sends resource.* to
// the volume stream GATEWAY_SECURITY_SIGNALS_VOLUME (E1.20a, issue 2569), so
// a flood fills only that stream and never refuses a content signal.
// The publisher folds a flood per key and second (E1.20b, issue 2653;
// signalpub/aggregate.go): foldRefusal pins the bucket's event id on the
// request-log row and its notice reference on the request, so the refusal
// text shows the reference of the signal that is published. Do not add ad
// hoc deduplication here.
//
// The signal carries ids and bounded labels only: the refusal code, the
// limit that refused, the budget scope, the rate-limit class and bucket. No
// message, no authored rule name, no model text. No metric here gains a
// user, project or agent label (E1.10a, issue 2351).

import (
	"context"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// The signal types and dispositions of an admission refusal (the registry
// of elitea-main, taxonomy_v1.go).
const (
	signalRateLimited    = "resource.rate_limited"
	signalBudgetExceeded = "resource.budget_exceeded"
)

// The limits a rate-limit refusal names (budgetVerdict.limit).
const (
	limitLoopBreaker      = "loop_breaker"
	limitRatePolicy       = "rate_limit"
	limitRealtimeCapacity = "realtime_capacity"
)

// realtimeCapacityVerdict is the refusal of the realtime session pool, as
// the upgrade writes it.
var realtimeCapacityVerdict = budgetVerdict{
	status:  429,
	errType: "rate_limit_error",
	message: "too many concurrent realtime sessions; retry later",
	code:    "rate_limit_exceeded",
	limit:   limitRealtimeCapacity,
}

// refusalSignalSource is the request context a refusal signal carries.
type refusalSignalSource struct {
	eventID     uuid.UUID
	projectID   string
	userID      string
	executionID string
	route       string
	at          time.Time
}

// refusalSourceFromContext reads the source of a refusal off the request
// context: the request-log event id, the signed identity and the route.
func refusalSourceFromContext(ctx context.Context) refusalSignalSource {
	src := refusalSignalSource{
		eventID:     requestlog.FromContext(ctx).EventID(),
		projectID:   identityProjectFromCtx(ctx),
		userID:      identityUserFromCtx(ctx),
		executionID: identityExecutionFromCtx(ctx),
		at:          time.Now(),
	}
	if rc := chi.RouteContext(ctx); rc != nil {
		src.route = rc.RoutePattern()
	}
	return src
}

// publishRefusal publishes the signal of one delivered refusal with the
// request-log row's event id. It never blocks: Publish is a channel send
// that drops and counts when the buffer is full.
func (h *Handler) publishRefusal(ctx context.Context, v budgetVerdict) {
	if h == nil || h.signals == nil || ctx == nil {
		return
	}
	src := refusalSourceFromContext(ctx)
	if s, ok := refusalSignal(v, src); ok {
		s.NoticeReference = resourceNoticeReference(ctx, src.eventID)
		h.foldRefusal(ctx, s, src.eventID, true)
	}
}

// foldRefusal publishes a refusal's signal through the aggregator (E1.20b).
// The refusal's notice reference (key "resource:<eventID>") becomes the
// bucket's, so the text written after this shows the reference Main
// resolves; it is pinned before the signal is built where none was minted,
// and replaced here where it was (with none for a refusal folded into an
// overflow bucket). A refusal of one event id is folded once per request.
// The row takes the bucket's event id when row is true (the request's own
// refusal, not a later realtime episode).
func (h *Handler) foldRefusal(ctx context.Context, s signalpub.Signal, eventID uuid.UUID, row bool) {
	enrichment := requestlog.FromContext(ctx)
	if enrichment != nil && !enrichment.ClaimRefusalSignal(eventID) {
		// Already folded for this request: a bucket counts each refusal
		// once (before folding, the ledger's one row per event id did).
		return
	}
	f := h.signals.Fold(s)
	if f.NoticeReference != s.NoticeReference {
		enrichment.ReplaceNoticeReference("resource:"+eventID.String(), f.NoticeReference)
	}
	if row && string(f.EventID) != eventID.String() {
		if id, err := uuid.Parse(string(f.EventID)); err == nil {
			enrichment.FoldInto(id)
		}
	}
}

// publishRefusalEpisode publishes the signal of the n-th refusal (from 1)
// of a long-lived request (a realtime session): the first carries the row's
// event id, a later one an id derived from it.
func (h *Handler) publishRefusalEpisode(ctx context.Context, v budgetVerdict, n int64) {
	if h == nil || h.signals == nil || ctx == nil {
		return
	}
	src := refusalSourceFromContext(ctx)
	row := src.eventID
	src.eventID = episodeEventID(src.eventID, n)
	if s, ok := refusalSignal(v, src); ok {
		s.NoticeReference = resourceNoticeReference(ctx, src.eventID)
		h.foldRefusal(ctx, s, src.eventID, src.eventID == row)
	}
}

// resourceNoticeReference is the support reference of the delivered
// refusal whose signal has event id eventID (E6.8): minted here, where the
// refusal is delivered, and held for the request so the refusal text
// (E6.2) carries the same value. Each episode of a realtime session has its
// own event id and so its own reference.
func resourceNoticeReference(ctx context.Context, eventID uuid.UUID) signalpub.NoticeReference {
	return requestlog.FromContext(ctx).NoticeReference("resource:" + eventID.String())
}

// deliveredRefusalReference is the support reference the HTTP body of a
// delivered refusal carries as error.reference (E6.2): the same value as its
// signal's notice_reference (publishRefusal), for a refusal that gives a
// resource.* signal and has a request-log row; "" otherwise (the refusal
// gives no signal, so a reference would resolve to nothing). It is minted
// even when the signal publisher is off.
//
// It is keyed on the row's own event id, as publishRefusal is: an HTTP
// request delivers one refusal body. The later episodes of a realtime
// session (publishRefusalEpisode, a derived event id each) are refused on
// the socket after the upgrade and write no HTTP body, so they never reach
// here.
func deliveredRefusalReference(ctx context.Context, v budgetVerdict) signalpub.NoticeReference {
	if _, _, _, ok := refusalKind(v); !ok || ctx == nil {
		return ""
	}
	eventID := requestlog.FromContext(ctx).EventID()
	if eventID == uuid.Nil {
		return ""
	}
	return resourceNoticeReference(ctx, eventID)
}

// episodeEventID is the event id of the n-th refusal of one request: the
// row's id for the first, uuid v5(row id, "resource-refusal:<n>") after it.
func episodeEventID(row uuid.UUID, n int64) uuid.UUID {
	if row == uuid.Nil || n <= 1 {
		return row
	}
	return uuid.NewSHA1(row, []byte("resource-refusal:"+strconv.FormatInt(n, 10)))
}

// refusalKind classifies a refusal: its signal type, disposition and
// detector, and false when it gives no resource.* signal.
func refusalKind(v budgetVerdict) (typ, disposition, detector string, ok bool) {
	if v.allow {
		return "", "", "", false
	}
	switch {
	case v.errType == "rate_limit_error":
		return signalRateLimited, guardrailoutcome.DispositionThrottled, guardrailoutcome.AdmissionRateLimit, true
	case v.errType == budgetErrorType && (v.scope == budgetScopeFieldProject || v.scope == budgetScopeFieldMember):
		return signalBudgetExceeded, guardrailoutcome.DispositionBlocked, guardrailoutcome.AdmissionBudget, true
	}
	return "", "", "", false
}

// refusalSignal converts one refusal into its signal, and false when it
// gives none or the request has no event id.
func refusalSignal(v budgetVerdict, src refusalSignalSource) (signalpub.Signal, bool) {
	typName, dispName, detector, ok := refusalKind(v)
	if !ok || src.eventID == uuid.Nil {
		return signalpub.Signal{}, false
	}
	id, err := signalpub.ParseEventID(src.eventID.String())
	if err != nil {
		return signalpub.Signal{}, false
	}
	typ, err := signalpub.ParseType(typName)
	if err != nil {
		return signalpub.Signal{}, false
	}
	disposition, err := signalpub.ParseDisposition(dispName)
	if err != nil {
		return signalpub.Signal{}, false
	}
	s := signalpub.NewSignal(id, typ, disposition, src.at)
	if c, ok := guardrailoutcome.RefusalConfidence(guardrailoutcome.AdmissionComponent, detector); ok {
		s.Confidence = signalpub.Confidence(c)
	}
	component, err1 := signalpub.ParseToken(guardrailoutcome.AdmissionComponent)
	name, err2 := signalpub.ParseToken(detector)
	if err1 == nil && err2 == nil {
		s.Detector = &signalpub.Detector{Component: component, Name: name, Type: name}
	}
	s.Labels = refusalLabels(v)
	s.ProjectID = objectids.ProjectIDFromInt64(positiveID(src.projectID))
	s.UserID = positiveID(src.userID)
	if e, err := signalpub.ParseExecutionID(src.executionID); err == nil {
		s.ExecutionID = e
	}
	s.Stage = signalpub.StageAdmission
	if rt, err := signalpub.ParseRouteTemplate(src.route); err == nil {
		s.Route = rt
	}
	return s, true
}

// refusalLabels are the bounded labels of a refusal: code:<code>,
// limit:<limit>, scope:<project|member>, class:<project|agent|user>,
// bucket:<requests|tokens>. A value that does not parse is left out.
func refusalLabels(v budgetVerdict) signalpub.Labels {
	var out signalpub.Labels
	for _, l := range []struct{ prefix, value string }{
		{"code:", v.code},
		{"limit:", v.limit},
		{"scope:", v.scope},
		{"class:", v.rateClass},
		{"bucket:", v.rateBucket},
	} {
		if l.value == "" {
			continue
		}
		if p, err := signalpub.ParseLabel(l.prefix + l.value); err == nil {
			out = append(out, p)
		}
	}
	return out
}
