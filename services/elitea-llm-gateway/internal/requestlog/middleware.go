package requestlog

// The HTTP middleware that guarantees no request goes unrecorded.
//
// # Why it is middleware and not a call in each handler
//
// The /llm surface has seventeen routes across five dialects, plus NotFound and
// MethodNotAllowed. Recording from inside each handler means a list that has to
// stay complete, and this codebase has met that failure repeatedly: a section
// missing from `addressableModelSections` makes a configured model answer 404,
// a pair missing from a section list makes a row invisible. A log with the same
// shape of hole is worse than most, because its gaps look like absence of
// traffic.
//
// So the recording happens once, around everything. A route added tomorrow is
// logged without anyone remembering to log it, and the requests that never
// reach a handler at all — a 404, a 405, a rejection before dispatch — are
// recorded too. Those are often the interesting ones.
//
// # What the middleware knows, and what the handler adds
//
// The middleware sees the transport: method, route pattern, status, duration,
// and the forwarded identity headers. It cannot see the model, because that is
// in the request body and parsing the body here would mean buffering every
// request to read one field.
//
// So the handler ENRICHES. `FromContext(ctx).SetModel(...)` attaches what only
// the handler knows, and the middleware emits the finished record. Enrichment
// is best-effort by design: a request that fails before a model resolves has no
// model to report, and an empty model on a failed request is a true statement
// about it.

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// Identity headers, mirrored from internal/llmproxy. They are read rather than
// verified here: verification happens on the request path, and a record of a
// request whose signature failed is a record worth keeping — with its identity
// taken as claimed, which is why a refused request's project_id is only ever
// used for filtering and never for authorization.
const (
	headerProjectID = "X-Elitea-Project-Id"
	headerUserID    = "X-Elitea-User-Id"
	// headerExecutionID is the runtime execution the request was made from. It
	// is read here rather than enriched by a handler for the same reason the
	// other two are: it is on the transport, so it is known for a request that
	// 404s or is refused before any handler runs — and those are exactly the
	// agent runs an operator is looking for when a run produced nothing.
	//
	// Like the two above it is taken AS CLAIMED. The signature that covers it
	// (v2, llmproxy/identity.go) is checked on the request path; a record of a
	// request whose signature failed is still worth keeping, with its identity
	// unverified, which is why nothing read from here is ever an authorization
	// input.
	headerExecutionID = "X-Elitea-Execution-Id"
)

type contextKey struct{}

// Enrichment is what a handler can add to the record in flight. Every method is
// safe on a nil receiver, so a handler never needs to check whether logging is
// on.
//
// The mutex is not decoration. A streamed request settles its usage from the
// stream drain, and that drain can outlive the request on a detached goroutine
// (stream_drain.go). A write from there races the middleware's read, and it
// arrives after the row is already gone to the writer. `sealed` makes that late
// write a deterministic no-op instead of a race: the row states what the
// gateway knew when it answered.
type Enrichment struct {
	// eventID is the request-log row's event id (ADR-0058 section 4, E1.1),
	// minted at admission by Middleware. It is set once before the handle is
	// published on the context and never written again, so it is read
	// without the mutex.
	eventID uuid.UUID
	// rowEventID is the event id the row is written with when it is not
	// eventID: the event id of the fold bucket the request's refusal signal
	// went into (ADR-0058 E1.20b, FoldInto). Set at most once.
	rowEventID atomic.Pointer[uuid.UUID]
	// providerRefusal latches the request's one content.provider_refusal
	// signal (ClaimProviderRefusal).
	providerRefusal atomic.Bool
	// folded holds the event ids whose refusal signal this request already
	// folded (ClaimRefusalSignal; under noticeMu), at most maxNoticeReferences.
	folded []uuid.UUID
	// notices are the support references of the request's refusals
	// (ADR-0058 E6.8, NoticeReference), at most maxNoticeReferences. Its own mutex: it is read after the row is
	// sealed (the deferred signal publish runs after the answer).
	noticeMu   sync.Mutex
	notices    []noticeSlot
	mu         sync.Mutex
	sealed     bool
	provider   string
	model      string
	streaming  bool
	errorCode  string
	promptToks int64
	outputToks int64
	cacheRead  int64
	cacheWrite int64
	reasoning  int64
	owner      string
	metered    *MeteredFields
	image      *ImageFields
	guardrails []guardrail.Verdict
}

// FromContext returns the enrichment handle for this request, or nil when the
// request is not being logged.
func FromContext(ctx context.Context) *Enrichment {
	enrichment, _ := ctx.Value(contextKey{}).(*Enrichment)
	return enrichment
}

// EventID is the event id of this request's request-log row, minted at
// admission so that a producer deciding the request can name it while the
// request is in flight. On a refused request it is also the id of the
// request's resource.* signal. uuid.Nil on a nil handle (logging is off).
func (e *Enrichment) EventID() uuid.UUID {
	if e == nil {
		return uuid.Nil
	}
	return e.eventID
}

// FoldInto makes the row carry the event id of the fold bucket the
// request's refusal signal was folded into (ADR-0058 E1.20b,
// signalpub.Aggregator): the refused rows of one bucket share its id, so
// reconcile (E1.9a) rebuilds a lost folded message as one signal counting
// its rows. Only the first call counts; EventID keeps returning the id
// minted at admission (the key of the request's notice references). A nil
// id or handle does nothing.
func (e *Enrichment) FoldInto(id uuid.UUID) {
	if e == nil || id == uuid.Nil || id == e.eventID {
		return
	}
	e.rowEventID.CompareAndSwap(nil, &id)
}

// RowEventID is the event id the request-log row is written with: the fold
// bucket's when FoldInto named one, else EventID. uuid.Nil on a nil handle.
func (e *Enrichment) RowEventID() uuid.UUID {
	if e == nil {
		return uuid.Nil
	}
	if id := e.rowEventID.Load(); id != nil {
		return *id
	}
	return e.eventID
}

// ReplaceNoticeReference sets the support reference of the refusal named by
// key to ref (ADR-0058 E1.20b: a folded refusal shows its bucket's
// reference, the one its published signal carries). Call it where the
// refusal is decided, before its text is written. An empty ref means the
// refusal shows none (a refusal folded into an overflow bucket, whose own
// reference would resolve to nothing); NoticeReference then answers "" for
// the key and mints nothing. An empty key changes nothing.
func (e *Enrichment) ReplaceNoticeReference(key string, ref signalpub.NoticeReference) {
	if e == nil || key == "" {
		return
	}
	e.noticeMu.Lock()
	defer e.noticeMu.Unlock()
	for i, n := range e.notices {
		if n.key == key {
			e.notices[i].ref = ref
			return
		}
	}
	if len(e.notices) == maxNoticeReferences {
		e.notices = append(e.notices[:0], e.notices[1:]...)
	}
	e.notices = append(e.notices, noticeSlot{key: key, ref: ref})
}

// ClaimRefusalSignal reports true the first time a request's refusal of
// event id id is offered for folding, false after (ADR-0058 E1.20b): a
// bucket counts each refusal once, as the ledger kept one row per event id
// before folding. It holds the last maxNoticeReferences ids. False on a nil
// handle.
func (e *Enrichment) ClaimRefusalSignal(id uuid.UUID) bool {
	if e == nil {
		return false
	}
	e.noticeMu.Lock()
	defer e.noticeMu.Unlock()
	if slices.Contains(e.folded, id) {
		return false
	}
	if len(e.folded) == maxNoticeReferences {
		e.folded = append(e.folded[:0], e.folded[1:]...)
	}
	e.folded = append(e.folded, id)
	return true
}

// ClaimProviderRefusal reports true exactly once per request: the first
// caller publishes the request's content.provider_refusal signal (ADR-0058
// E1.13), and a later recognition of the same request (a retry, a fallback
// provider, a second choice) publishes nothing. False on a nil handle.
func (e *Enrichment) ClaimProviderRefusal() bool {
	if e == nil {
		return false
	}
	return e.providerRefusal.CompareAndSwap(false, true)
}

// noticeSlot is one refusal's support reference and the key of the refusal
// it belongs to.
type noticeSlot struct {
	key string
	ref signalpub.NoticeReference
}

// maxNoticeReferences bounds the references one request holds: a long-lived
// request (a realtime session) that refuses many times drops the oldest.
const maxNoticeReferences = 16

// NoticeReference is the support reference of the refusal named by key
// (ADR-0058 E6.8): minted from crypto/rand the first time it is asked for,
// the same value for every later call with the same key. Call it where the
// refusal is decided, so the refusal text (E6.2) and the refusal's signal
// carry one value. Each refusal of a request (each blocking verdict, each
// realtime episode) has its own key and reference, and a later refusal
// never replaces an earlier one's, so the earlier one's deferred signal
// still carries the value its person was shown. "" on a nil handle.
func (e *Enrichment) NoticeReference(key string) signalpub.NoticeReference {
	if e == nil || key == "" {
		return ""
	}
	e.noticeMu.Lock()
	defer e.noticeMu.Unlock()
	for _, n := range e.notices {
		if n.key == key {
			return n.ref
		}
	}
	if len(e.notices) == maxNoticeReferences {
		e.notices = append(e.notices[:0], e.notices[1:]...)
	}
	ref := signalpub.NewNoticeReference()
	e.notices = append(e.notices, noticeSlot{key: key, ref: ref})
	return ref
}

// NoticeReferenceOf is the reference minted for key, "" when none was. It
// never mints.
func (e *Enrichment) NoticeReferenceOf(key string) signalpub.NoticeReference {
	if e == nil || key == "" {
		return ""
	}
	e.noticeMu.Lock()
	defer e.noticeMu.Unlock()
	for _, n := range e.notices {
		if n.key == key {
			return n.ref
		}
	}
	return ""
}

// SetModel records which provider and model served the request.
func (e *Enrichment) SetModel(provider, model string) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sealed {
		return
	}
	e.provider, e.model = provider, model
}

// SetMetered records a metered tool settlement (#1238): the units billed, their
// unit and the cost in nano-USD. Provider and model are set with SetModel (the
// vendor and the operation).
func (e *Enrichment) SetMetered(units int64, unit string, costNanoUSD int64) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sealed {
		return
	}
	e.metered = &MeteredFields{Units: units, Unit: unit, CostNanoUSD: costNanoUSD}
}

// SetMeteredDuration records how long the provider call of a metered tool
// operation took, as the worker timed it. The row then carries that time
// instead of the gateway's own few milliseconds. It does nothing before
// SetMetered, and a zero or negative duration changes nothing.
func (e *Enrichment) SetMeteredDuration(duration time.Duration) {
	if e == nil || duration <= 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sealed || e.metered == nil {
		return
	}
	e.metered.Duration = duration
}

// SetImage records the image facts of the request (issue 1969). The handler
// calls it at admission with the request's size and quality, and again after
// the bill with the count and the pricing source; the last call wins.
func (e *Enrichment) SetImage(fields ImageFields) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sealed {
		return
	}
	e.image = &fields
}

// SetStreaming marks the response as streamed.
func (e *Enrichment) SetStreaming(streaming bool) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sealed {
		return
	}
	e.streaming = streaming
}

// SetError records the gateway's CLASSIFICATION of a failure.
//
// A code, never a message. There is deliberately no way to attach an upstream
// error string: provider errors quote the offending fragment of the request
// back, and the request is user content.
func (e *Enrichment) SetError(code string) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sealed {
		return
	}
	e.errorCode = code
}

// SetTokens records the usage the response reported.
func (e *Enrichment) SetTokens(prompt, completion int64) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sealed {
		return
	}
	e.promptToks, e.outputToks = prompt, completion
}

// SetCacheTokens records the prompt-cache counts the response reported: the
// tokens read from the provider's cache and the tokens written to it. Both are
// subsets of the prompt count, never additions to it.
func (e *Enrichment) SetCacheTokens(read, write int64) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sealed {
		return
	}
	e.cacheRead, e.cacheWrite = read, write
}

// SetReasoningTokens records the reasoning tokens the response reported
// (ADR-0038 decision 5). They are a SUBSET of the completion count, never an
// addition to it.
func (e *Enrichment) SetReasoningTokens(reasoning int64) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sealed {
		return
	}
	e.reasoning = reasoning
}

// ReasoningTokens is the reasoning count SetReasoningTokens recorded, 0 when
// none was. The billing path reads it for the usage ledger row.
func (e *Enrichment) ReasoningTokens() int64 {
	if e == nil {
		return 0
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.reasoning
}

// SetGuardrailVerdicts records the request's guardrail verdicts (ADR-0043
// decision 1). The handler sets them once, after the last stage ran.
func (e *Enrichment) SetGuardrailVerdicts(verdicts []guardrail.Verdict) {
	if e == nil || len(verdicts) == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sealed {
		return
	}
	// Each verdict row names its request-log row (request_event_id). The
	// slice is copied so the stamp never writes into the caller's array.
	stamped := make([]guardrail.Verdict, len(verdicts))
	for i, v := range verdicts {
		v.RequestEventID = e.eventID
		stamped[i] = v
	}
	e.guardrails = stamped
}

// SetCredentialOwner records who owns the credential that served the request:
// CredentialOwnerProject or CredentialOwnerPlatform. An empty owner is ignored,
// so a later call that knows nothing cannot erase an earlier one that did.
func (e *Enrichment) SetCredentialOwner(owner string) {
	if e == nil || owner == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sealed {
		return
	}
	e.owner = owner
}

// snapshot is the sealed value of an Enrichment. It is a separate type because
// Enrichment holds a mutex, and a mutex must not be copied.
type snapshot struct {
	provider   string
	model      string
	streaming  bool
	errorCode  string
	promptToks int64
	outputToks int64
	cacheRead  int64
	cacheWrite int64
	reasoning  int64
	owner      string
	metered    *MeteredFields
	image      *ImageFields
	guardrails []guardrail.Verdict
}

// seal takes the final values and closes the handle to further writes.
//
// The middleware calls it once, from the defer that emits the row. A write
// after it is dropped, because there is no row left to write it to.
func (e *Enrichment) seal() snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sealed = true
	if row := e.RowEventID(); row != e.eventID {
		// The verdict rows name the row by the id it is written with: a
		// folded refusal's row shares its bucket's event id with the
		// bucket's other refused rows (reconcile counts them by it), so a
		// verdict's request_event_id names that group, not one row.
		// Nothing joins on it today; a reader that needs one row joins on
		// the id together with the time.
		for i := range e.guardrails {
			e.guardrails[i].RequestEventID = row
		}
	}
	return snapshot{
		provider:   e.provider,
		model:      e.model,
		streaming:  e.streaming,
		errorCode:  e.errorCode,
		promptToks: e.promptToks,
		outputToks: e.outputToks,
		cacheRead:  e.cacheRead,
		cacheWrite: e.cacheWrite,
		reasoning:  e.reasoning,
		owner:      e.owner,
		metered:    e.metered,
		image:      e.image,
		guardrails: e.guardrails,
	}
}

// ErrorCodeSetter is how the gateway's error writer attaches its own
// classification to the record without every call site knowing about the log.
//
// `writeError` receives the wrapped ResponseWriter and type-asserts to this,
// so one change there covers all thirty-odd refusal sites — and when the log is
// off the assertion simply fails and nothing happens.
type ErrorCodeSetter interface{ SetErrorCode(code string) }

// statusRecorder captures the status code and whether anything was written.
type statusRecorder struct {
	http.ResponseWriter
	// traceID is the request's trace id, read from its span context at
	// admission (ADR-0058 E8.12), "" when it had none. TraceID answers it.
	traceID   string
	status    int
	written   bool
	errorCode string
	// refusalCode is the gateway's specific refusal code (a
	// gatewaycodes.Code* value), which error_code may not hold: the log
	// keeps the error TYPE when there is one. It feeds the refusal reason
	// of the labelled metrics only.
	refusalCode string
}

// TraceIDReporter is implemented by the request log's response writer: the
// trace id of the request's span context, 32 lower-case hex characters, or
// "" when the request had no valid one. An error body carries it beside the
// support reference (ADR-0058 E8.20).
type TraceIDReporter interface{ TraceID() string }

// TraceID answers the request's trace id.
func (w *statusRecorder) TraceID() string { return w.traceID }

// traceIDOf is the trace id of ctx's span context, or "" when it holds no
// valid one. It is never made up.
func traceIDOf(ctx context.Context) string {
	spanContext := trace.SpanContextFromContext(ctx)
	if !spanContext.IsValid() {
		return ""
	}
	return spanContext.TraceID().String()
}

// RefusalCodeSetter is implemented by the request log's response writer:
// a handler that refuses names its specific refusal code here, for the
// refusal reason of gateway_refusals_total (ADR-0058 E1.10a).
type RefusalCodeSetter interface{ SetRefusalCode(code string) }

// SetRefusalCode records the refusal code. First write wins, as for
// SetErrorCode.
func (w *statusRecorder) SetRefusalCode(code string) {
	if w.refusalCode == "" {
		w.refusalCode = code
	}
}

// observedStatus is the status the metrics count: a handler that panicked
// before it wrote a status is a 500 (the recovery middleware answers one),
// not the recorder's default 200.
func observedStatus(recording *statusRecorder, returned bool) int {
	if !returned && !recording.written {
		return http.StatusInternalServerError
	}
	return recording.status
}

// refusalCode is what the refusal reason is mapped from: the specific
// refusal code when a handler named one, else the logged error code.
func refusalCodeFor(enrichment *snapshot, recording *statusRecorder) string {
	if recording.refusalCode != "" {
		return recording.refusalCode
	}
	return errorCodeFor(enrichment, recording)
}

// SetErrorCode records the gateway's error TYPE. First write wins: the first
// refusal is the one that decided the response, and a later write (an error
// while writing an error) would relabel it.
func (w *statusRecorder) SetErrorCode(code string) {
	if w.errorCode == "" {
		w.errorCode = code
	}
}

func (w *statusRecorder) WriteHeader(status int) {
	if !w.written {
		w.status = status
		w.written = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if !w.written {
		// An implicit 200: the handler wrote a body without calling
		// WriteHeader. Recording 0 here would make every successful buffered
		// response look like a request that never answered.
		w.status = http.StatusOK
		w.written = true
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets the http.ResponseController machinery reach the real writer.
func (w *statusRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// Flush forwards to the wrapped writer.
//
// WITHOUT THIS, EVERY STREAMED REQUEST FAILS. `beginStream` asserts
// `w.(http.Flusher)` DIRECTLY — not through http.NewResponseController — and
// answers 500 "streaming unsupported" when the assertion fails. A wrapper that
// embeds http.ResponseWriter promotes only that interface's methods, so it does
// NOT satisfy Flusher, and inserting this middleware without forwarding Flush
// would have broken chat on every deployment: the product's most visible path,
// failing with an error about a capability the real writer has.
//
// Unwrap alone does not fix it. Unwrap is what ResponseController follows; a
// direct type assertion never consults it.
func (w *statusRecorder) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Hijack forwards to the wrapped writer, for the realtime WebSocket route.
//
// `websocket.Accept` hijacks the connection, and it reaches for http.Hijacker
// on the writer it is handed. The same argument as Flush: a wrapper that hides
// it turns every realtime session into a failed upgrade.
//
// It returns the wrapped writer's error when the underlying writer cannot be
// hijacked, rather than a nil connection with a nil error — a caller that got
// both would panic on first use.
func (w *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	// A hijacked connection means the status this middleware recorded is the
	// last one net/http knows about. 101 is what the upgrade answers, and
	// recording it here keeps a realtime session from being logged as a 200
	// that never streamed.
	if !w.written {
		w.status = http.StatusSwitchingProtocols
		w.written = true
	}
	return hijacker.Hijack()
}

// Middleware records one row per request. It is MiddlewareWithClasses
// with every route in class other.
func Middleware(recorder *Recorder) func(http.Handler) http.Handler {
	return MiddlewareWithClasses(recorder, nil)
}

// RouteClassifier answers the route class (internal/metrics.RouteClasses)
// of a method and chi pattern.
type RouteClassifier func(method, pattern string) string

// MiddlewareWithClasses records one row per request and counts it on the
// labelled metrics (ADR-0058 E1.10a: requests, latency, refusals by reason,
// guardrail outcomes) at the one place that sees the final status and
// error code, so the metrics cannot drift from the log. classify gives the
// route class; nil means other.
//
// A nil recorder writes no row and keeps no enrichment, so a deployment
// with no log pays only the counting wrapper; its refusal reasons come from
// the error code the response writer recorded.
func MiddlewareWithClasses(recorder *Recorder, classify RouteClassifier) func(http.Handler) http.Handler {
	routeClass := func(r *http.Request) string {
		if classify == nil {
			return metrics.Other
		}
		return classify(r.Method, routePattern(r))
	}
	if recorder == nil {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				started := time.Now()
				recording := &statusRecorder{ResponseWriter: w, status: http.StatusOK, traceID: traceIDOf(r.Context())}
				returned := false
				// The admission time of time to first token (E8.22).
				r = r.WithContext(metrics.WithAdmission(r.Context(), started))
				defer func() {
					metrics.ObserveRequest(metrics.RequestFacts{
						RouteClass: routeClass(r), Status: observedStatus(recording, returned),
						ErrorCode: refusalCodeFor(&snapshot{}, recording), Duration: time.Since(started),
					})
				}()
				next.ServeHTTP(recording, r)
				returned = true
			})
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			started := recorder.now()
			// The request's event id is minted here, at admission, and not
			// in the deferred call below: the handlers read it while the
			// request is decided (Enrichment.EventID).
			enrichment := &Enrichment{eventID: uuid.New()}
			// The trace id of the request's span (ADR-0058 E8.12): the gRPC
			// listener's server span, a child of elitea-main's client span.
			traceID := traceIDOf(r.Context())
			// The client's own session label (#4298), or "" when it is not
			// well-formed. Read here once, for the row and for nothing else.
			clientSession := clientSessionOf(r.Header)
			recording := &statusRecorder{ResponseWriter: w, status: http.StatusOK, traceID: traceID}
			returned := false

			// The admission time of time to first token (E8.22), on the
			// wall clock: recorder.now may be a test clock.
			request := r.WithContext(metrics.WithAdmission(context.WithValue(r.Context(), contextKey{}, enrichment), time.Now()))
			// The record is emitted from a defer so a handler that panics is
			// still logged. The panic then continues to the recovery
			// middleware; swallowing it here would turn a crash into a
			// silently-empty response.
			defer func() {
				final := enrichment.seal()
				elapsed := recorder.now().Sub(started)
				rowDuration := elapsed
				if final.metered != nil && final.metered.Duration > 0 {
					rowDuration = final.metered.Duration
				}
				recorder.Record(Record{
					EventID:       enrichment.RowEventID(),
					TraceID:       traceID,
					OccurredAt:    started,
					ProjectID:     r.Header.Get(headerProjectID),
					UserID:        r.Header.Get(headerUserID),
					Route:         routePattern(request),
					Method:        r.Method,
					Status:        recording.status,
					Duration:      rowDuration,
					Provider:      final.provider,
					Model:         final.model,
					Streaming:     final.streaming,
					ErrorCode:     errorCodeFor(&final, recording),
					PromptToks:    final.promptToks,
					OutputToks:    final.outputToks,
					ExecutionID:   r.Header.Get(headerExecutionID),
					ClientSession: clientSession,
					// Enriched: only the billing path knows which
					// credential served the request and what the
					// usage block said about the cache.
					CredentialOwner: final.owner,
					CacheReadToks:   final.cacheRead,
					CacheWriteToks:  final.cacheWrite,
					ReasoningToks:   final.reasoning,
					Metered:         final.metered,
					Image:           final.image,
					Guardrails:      final.guardrails,
				})
				facts := metrics.RequestFacts{
					RouteClass: routeClass(request), Status: observedStatus(recording, returned),
					ErrorCode: refusalCodeFor(&final, recording), Duration: elapsed,
					// ADR-0058 E8.22: the provider, model and token families.
					Provider: final.provider, Model: final.model,
					PromptTokens: final.promptToks, CompletionTokens: final.outputToks,
				}
				for _, v := range final.guardrails {
					facts.Verdicts = append(facts.Verdicts, metrics.Verdict{Stage: v.Stage, Outcome: v.Outcome})
				}
				metrics.ObserveRequest(facts)
			}()

			next.ServeHTTP(recording, request)
			returned = true
		})
	}
}

// routePattern returns the chi route PATTERN, never the raw URL.
//
// The pattern is bounded — there are seventeen of them — while a raw path is
// not, and a raw path carries the query string. Both matter: unbounded values
// make the column useless for grouping, and a query string is somewhere a
// caller can put a secret.
//
// A request that matched no route has no pattern; it is reported as the literal
// "(unmatched)" rather than as an empty string, so a 404 flood is legible as
// one thing instead of as a column of blanks.
func routePattern(r *http.Request) string {
	if routeCtx := chi.RouteContext(r.Context()); routeCtx != nil {
		if pattern := routeCtx.RoutePattern(); pattern != "" {
			return pattern
		}
	}
	return "(unmatched)"
}

// errorCodeFor resolves the failure classification, in precedence order.
//
//  1. What the HANDLER set explicitly, which is the most specific.
//  2. What the gateway's error writer captured — the OpenAI-shaped error type
//     it returned to the caller.
//  3. Nothing on a 2xx/3xx, and a status-derived bucket otherwise, so a failure
//     that took neither path above is still legible as a failure rather than
//     appearing successful with an empty code.
//
// (3) matters: a request that fails inside net/http, or one a future route
// refuses without going through writeError, would otherwise be a 500 with no
// classification, and a log that shows failures with no reason is only half the
// answer.
func errorCodeFor(enrichment *snapshot, recording *statusRecorder) string {
	if enrichment.errorCode != "" {
		return enrichment.errorCode
	}
	if recording.errorCode != "" {
		return recording.errorCode
	}
	if recording.status < 400 {
		return ""
	}
	if recording.status < 500 {
		return "client_error"
	}
	return "server_error"
}
