package llmproxy

// The refusal producer of ADR-0058 E1.5 (issue 2346): each delivered
// rate-limit, throttle or budget refusal gives one resource.* signal whose
// event id is the request-log row's; an admitted request, a budget outage
// and a guardrail block give none.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/failmode"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// serveRecorded serves req through the request-log middleware and returns
// the response and the recorded rows.
func serveRecorded(t *testing.T, serve http.HandlerFunc, req *http.Request) (*httptest.ResponseRecorder, []requestlog.Record) {
	t.Helper()
	sink := &verdictSink{}
	rec := requestlog.New(sink, nil)
	resp := httptest.NewRecorder()
	requestlog.Middleware(rec)(serve).ServeHTTP(resp, req)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rec.Stop(ctx)
	sink.mu.Lock()
	defer sink.mu.Unlock()
	return resp, append([]requestlog.Record(nil), sink.records...)
}

// resourceSignals are the published signals of a resource.* type.
func resourceSignals(t *testing.T, c *signalCapture) []signalpub.Signal {
	t.Helper()
	var out []signalpub.Signal
	for _, s := range c.signals(t) {
		if strings.HasPrefix(string(s.Type), "resource.") {
			out = append(out, s)
		}
	}
	return out
}

func labelSet(s signalpub.Signal) string {
	parts := make([]string, 0, len(s.Labels))
	for _, l := range s.Labels {
		parts = append(parts, string(l))
	}
	return strings.Join(parts, ",")
}

func rateLimitHandler(t *testing.T, router *trackingRouter, pub *signalpub.Publisher) *Handler {
	t.Helper()
	snap := snapshotOf(t, govRow(policy.TypeRateLimit, "cap", map[string]any{
		"scope":      map[string]any{"project_ids": []any{"00000000-0000-0000-0000-000000000042"}},
		"rate_limit": map[string]any{"requests_per_min": 1.0},
	}))
	limiter := policy.NewLimiter(policy.LimiterConfig{
		Counter: newStubCounter(),
		Subject: func(kind, key string, window int64) string { return kind + key },
	})
	return newTestHandler(router, nil, nil,
		WithBudgetGate(allowingGate(), &fakeCostEstimator{}),
		WithGovernancePolicy(fixedPolicy{snap}, limiter, nil),
		WithSignalPublisher(pub))
}

// TestEachRefusalCodeGivesOneSignalWithTheRequestLogEventID is the handler
// table: the loop breaker, an authored rate limit, the project ceiling and
// the member ceiling each give one signal of the right type, disposition,
// confidence and labels, with the event id of the refused request's row.
func TestEachRefusalCodeGivesOneSignalWithTheRequestLogEventID(t *testing.T) {
	cases := []struct {
		name        string
		handler     func(t *testing.T, router *trackingRouter, pub *signalpub.Publisher) *Handler
		warmup      int // admitted requests before the refused one
		user        string
		typ         string
		disposition string
		detector    string
		labels      string
		status      int
	}{
		{
			name: "loop breaker",
			handler: func(t *testing.T, router *trackingRouter, pub *signalpub.Publisher) *Handler {
				clk := &testClock{t: time.Unix(1_700_000_000, 0)}
				return newTestHandler(router, nil, nil, WithLoopBreakerClock(testLoopParams(), clk.now), WithSignalPublisher(pub))
			},
			warmup: testLoopThreshold - 1,
			typ:    "resource.rate_limited", disposition: "throttled", detector: "rate_limit",
			labels: "code:rate_limit_exceeded,limit:loop_breaker", status: http.StatusTooManyRequests,
		},
		{
			name:    "authored rate limit",
			handler: rateLimitHandler,
			warmup:  1,
			typ:     "resource.rate_limited", disposition: "throttled", detector: "rate_limit",
			labels: "code:rate_limit_exceeded,limit:rate_limit,class:project,bucket:requests", status: http.StatusTooManyRequests,
		},
		{
			name: "project ceiling",
			handler: func(t *testing.T, router *trackingRouter, pub *signalpub.Publisher) *Handler {
				return newTestHandler(router, nil, nil, WithBudgetGate(newScopedChecker(block402(), allow()), &fakeCostEstimator{}), WithSignalPublisher(pub))
			},
			typ: "resource.budget_exceeded", disposition: "blocked", detector: "budget",
			labels: "code:insufficient_quota,scope:project", status: http.StatusPaymentRequired,
		},
		{
			name: "member ceiling",
			handler: func(t *testing.T, router *trackingRouter, pub *signalpub.Publisher) *Handler {
				return newTestHandler(router, nil, nil, WithBudgetGate(newScopedChecker(allow(), block402()), &fakeCostEstimator{}), WithSignalPublisher(pub))
			},
			user: uid(7),
			typ:  "resource.budget_exceeded", disposition: "blocked", detector: "budget",
			labels: "code:member_budget_exceeded,scope:member", status: http.StatusPaymentRequired,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &signalCapture{}
			pub := signalPublisher(t, c, 16)
			router := &trackingRouter{}
			router.chatResp = &schemas.BifrostChatResponse{ID: "ok"}
			h := tc.handler(t, router, pub)
			for i := 0; i < tc.warmup; i++ {
				if resp, _ := serveRecorded(t, h.Chat, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", false)); resp.Code != http.StatusOK {
					t.Fatalf("warm-up request %d: status %d", i, resp.Code)
				}
			}
			req := memberChatRequest(t, "00000000-0000-0000-0000-000000000042", tc.user)
			req.Header.Set(headerExecutionID, "exec-1")
			resp, records := serveRecorded(t, h.Chat, req)
			if resp.Code != tc.status || len(records) != 1 {
				t.Fatalf("status %d (want %d), rows %d", resp.Code, tc.status, len(records))
			}
			waitSignals(t, c, 1)
			time.Sleep(20 * time.Millisecond) // a second signal would be published by now
			got := resourceSignals(t, c)
			if len(got) != 1 {
				t.Fatalf("resource signals = %+v, want exactly one", got)
			}
			s := got[0]
			if string(s.EventID) != records[0].EventID.String() {
				t.Fatalf("signal event id %s, request-log event_id %s", s.EventID, records[0].EventID)
			}
			if string(s.Type) != tc.typ || string(s.Disposition) != tc.disposition || s.Confidence != signalpub.ConfidenceHigh {
				t.Fatalf("signal = %+v", s)
			}
			if s.Detector == nil || *s.Detector != (signalpub.Detector{Component: guardrailoutcome.AdmissionComponent, Name: signalpub.Token(tc.detector), Type: signalpub.Token(tc.detector)}) {
				t.Fatalf("detector = %+v", s.Detector)
			}
			if labelSet(s) != tc.labels {
				t.Fatalf("labels = %s, want %s", labelSet(s), tc.labels)
			}
			if s.ProjectID != objectids.ProjectIDFromTestNumber(42) || s.ExecutionID != "exec-1" || s.Stage != signalpub.StageAdmission {
				t.Fatalf("signal context = %+v", s)
			}
			if tc.user == uid(7) && s.UserID != objectids.UserIDFromTestNumber(7) {
				t.Fatalf("user id = %v, want user 7", s.UserID)
			}
			// The delivered refusal's support reference (E6.8).
			if _, err := signalpub.ParseNoticeReference(string(s.NoticeReference)); err != nil {
				t.Fatalf("notice reference %q: %v", s.NoticeReference, err)
			}
			// The refusal body carries the same reference as error.reference
			// (E6.2), next to an unchanged message.
			var body openAIError
			if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil || body.Error.Reference != string(s.NoticeReference) || body.Error.Message == "" {
				t.Fatalf("refusal body %s, signal notice_reference %q", resp.Body.String(), s.NoticeReference)
			}
			// The wire body holds no message text.
			c.mu.Lock()
			raw := string(c.msgs[len(c.msgs)-1].Data)
			c.mu.Unlock()
			if strings.Contains(raw, "retry") || strings.Contains(raw, "exhausted") || strings.Contains(raw, `"cap"`) {
				t.Fatalf("the signal carries refusal text or the rule name: %s", raw)
			}
		})
	}
}

// TestAdmittedOutageAndGuardrailBlockGiveNoResourceSignal: an admitted
// request, a budget outage 503 and a guardrail block give no resource.*
// signal.
func TestAdmittedOutageAndGuardrailBlockGiveNoResourceSignal(t *testing.T) {
	t.Run("admitted", func(t *testing.T) {
		c := &signalCapture{}
		pub := signalPublisher(t, c, 16)
		router := &trackingRouter{}
		router.chatResp = &schemas.BifrostChatResponse{ID: "ok"}
		h := newTestHandler(router, nil, nil, WithBudgetGate(allowingGate(), &fakeCostEstimator{}), WithSignalPublisher(pub))
		if resp, _ := serveRecorded(t, h.Chat, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", false)); resp.Code != http.StatusOK {
			t.Fatalf("status %d", resp.Code)
		}
		time.Sleep(50 * time.Millisecond)
		if got := c.signals(t); len(got) != 0 {
			t.Fatalf("an admitted request published %+v", got)
		}
	})
	t.Run("budget outage", func(t *testing.T) {
		c := &signalCapture{}
		pub := signalPublisher(t, c, 16)
		outage := failmode.Decision{Verdict: failmode.Block503, State: failmode.StateNATSHealthy}
		h := newTestHandler(&trackingRouter{}, nil, nil, WithBudgetGate(newScopedChecker(outage, allow()), &fakeCostEstimator{}), WithSignalPublisher(pub))
		// An outage gives no signal, so its body names no reference (E6.2).
		if resp, _ := serveRecorded(t, h.Chat, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", false)); resp.Code != http.StatusServiceUnavailable ||
			strings.Contains(resp.Body.String(), `"reference"`) {
			t.Fatalf("status %d (want the outage 503): %s", resp.Code, resp.Body.String())
		}
		time.Sleep(50 * time.Millisecond)
		if got := c.signals(t); len(got) != 0 {
			t.Fatalf("a budget outage published %+v", got)
		}
	})
	t.Run("guardrail block", func(t *testing.T) {
		c := &signalCapture{}
		pub := signalPublisher(t, c, 16)
		h := signalGuardHandler(t, &trackingRouter{}, pub, secretsRow("input", "block"))
		if resp, _ := serveRecorded(t, h.Chat, blockedSecretRequest()); resp.Code != http.StatusBadRequest {
			t.Fatalf("status %d, want the guardrail refusal", resp.Code)
		}
		waitSignals(t, c, 1) // the verdict's content.secret
		time.Sleep(50 * time.Millisecond)
		if got := resourceSignals(t, c); len(got) != 0 {
			t.Fatalf("a guardrail block published %+v", got)
		}
	})
}

// TestImageEstimateRefusalIsBudgetExceeded: an image estimate that does not
// fit is refused at the project ceiling and is resource.budget_exceeded; an
// unscoped budget_exceeded (a provider's own quota answer) is not.
func TestImageEstimateRefusalIsBudgetExceeded(t *testing.T) {
	src := refusalSignalSource{eventID: uuid.New(), projectID: "00000000-0000-0000-0000-000000000042", at: time.Now()}
	v := budgetVerdict{status: http.StatusPaymentRequired, errType: budgetErrorType, code: budgetCodeProject, scope: budgetScopeFieldProject,
		message: "the estimated cost of this request exceeds the remaining project budget for this billing period"}
	s, ok := refusalSignal(v, src)
	if !ok || s.Type != signalBudgetExceeded || labelSet(s) != "code:insufficient_quota,scope:project" {
		t.Fatalf("signal = %+v ok=%v", s, ok)
	}
	v.scope = ""
	if _, ok := refusalSignal(v, src); ok {
		t.Fatal("a budget refusal the gate did not decide gave a signal")
	}
	if _, ok := refusalSignal(budgetEnforcementPendingVerdict, src); ok {
		t.Fatal("the enforcement-pending 503 gave a signal")
	}
	if _, ok := refusalSignal(budgetVerdict{errType: "rate_limit_error", code: "rate_limit_exceeded"}, refusalSignalSource{at: time.Now()}); ok {
		t.Fatal("a request without a request-log event id gave a signal")
	}
}

// TestEpisodeEventIDsAreDeterministicAndDistinct: the first refusal of a
// session carries the row's id, later ones distinct ids derived from it.
func TestEpisodeEventIDsAreDeterministicAndDistinct(t *testing.T) {
	row := uuid.New()
	if episodeEventID(row, 1) != row {
		t.Fatal("the first episode does not carry the row's event id")
	}
	second, third := episodeEventID(row, 2), episodeEventID(row, 3)
	if second == row || third == row || second == third {
		t.Fatalf("episode ids are not distinct: %s %s %s", row, second, third)
	}
	if episodeEventID(row, 2) != second {
		t.Fatal("an episode id is not deterministic")
	}
	if episodeEventID(uuid.Nil, 2) != uuid.Nil {
		t.Fatal("a request without an event id derived one")
	}
}

// loggedRealtimeFixture is newRealtimeFixture behind the request log and
// with a signal publisher.
// The returned WaitGroup counts the handlers in flight (a hijacked
// realtime handler outlives the server's Close).
func loggedRealtimeFixture(t *testing.T, c *signalCapture, opts ...HandlerOption) (*realtimeFixture, *verdictSink, *requestlog.Recorder, *sync.WaitGroup) {
	t.Helper()
	pub := signalPublisher(t, c, 16)
	f := newRealtimeFixture(t, append([]HandlerOption{WithSignalPublisher(pub)}, opts...)...)
	sink := &verdictSink{}
	rec := requestlog.New(sink, nil)
	inflight := &sync.WaitGroup{}
	logged := requestlog.Middleware(rec)(f.handler.route())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inflight.Add(1)
		defer inflight.Done()
		logged.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	f.server = srv
	return f, sink, rec, inflight
}

func stopRecorder(t *testing.T, rec *requestlog.Recorder, sink *verdictSink, inflight *sync.WaitGroup) []requestlog.Record {
	t.Helper()
	done := make(chan struct{})
	go func() { inflight.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a handler did not return")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rec.Stop(ctx)
	sink.mu.Lock()
	defer sink.mu.Unlock()
	return append([]requestlog.Record(nil), sink.records...)
}

// TestRealtimeTurnRefusedAtARecheckGivesOneSignal: a live session whose
// re-check finds the budget exhausted publishes one resource.budget_exceeded
// with the event id of the upgrade's request-log row.
func TestRealtimeTurnRefusedAtARecheckGivesOneSignal(t *testing.T) {
	c := &signalCapture{}
	f, sink, rec, inflight := loggedRealtimeFixture(t, c)
	conn := f.dial(t)
	f.gate.setVerdict(failmode.Block402)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
				t.Fatalf("session ended with %v, want the budget close", err)
			}
			break
		}
	}
	waitSignals(t, c, 1)
	records := stopRecorder(t, rec, sink, inflight)
	got := resourceSignals(t, c)
	if len(got) != 1 {
		t.Fatalf("resource signals = %+v, want one", got)
	}
	if len(records) != 1 || string(got[0].EventID) != records[0].EventID.String() {
		t.Fatalf("signal event id %s, rows %+v", got[0].EventID, records)
	}
	if got[0].Type != signalBudgetExceeded || labelSet(got[0]) != "code:insufficient_quota,scope:project" || got[0].ProjectID != objectids.ProjectIDFromTestNumber(42) {
		t.Fatalf("signal = %+v", got[0])
	}
}

// TestRealtimeSessionPoolRefusalGivesOneSignal: the capacity refusal at the
// upgrade is resource.rate_limited with code rate_limit_exceeded.
func TestRealtimeSessionPoolRefusalGivesOneSignal(t *testing.T) {
	c := &signalCapture{}
	f, sink, rec, inflight := loggedRealtimeFixture(t, c, WithRealtimeSessionLimit(1))
	first := f.dial(t)
	defer func() { _ = first.CloseNow() }()
	resp := refusedDial(t, f.realtimeURL("gpt-4o-realtime-preview"), http.Header{headerProjectID: []string{realtimeProjectID}})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", resp.StatusCode)
	}
	body := decodeError(t, resp)
	got := waitSignals(t, c, 1)
	// The 429 body carries the signal's support reference (E6.2); its
	// message and code do not change.
	if body.Error.Reference == "" || body.Error.Reference != string(got[0].NoticeReference) ||
		body.Error.Code != "rate_limit_exceeded" || body.Error.Message != realtimeCapacityVerdict.message {
		t.Fatalf("refusal body %+v, signal notice_reference %q", body, got[0].NoticeReference)
	}
	_ = first.CloseNow()
	records := stopRecorder(t, rec, sink, inflight)
	if len(got) != 1 || got[0].Type != signalRateLimited || labelSet(got[0]) != "code:rate_limit_exceeded,limit:realtime_capacity" {
		t.Fatalf("signals = %+v", got)
	}
	found := false
	for _, r := range records {
		if r.EventID.String() == string(got[0].EventID) && r.Status == http.StatusTooManyRequests {
			found = true
		}
	}
	if !found {
		t.Fatalf("no 429 row carries the signal's event id %s: %+v", got[0].EventID, records)
	}
}

// TestBudgetCloseIsPublishedOnce: regate's and gateTurn's 402 branches both
// close the session through closeOnBudget; when both reach it (a turn start
// racing a re-check tick), also after an outage tick left the session
// refusing, the close is one delivered refusal and one signal.
func TestBudgetCloseIsPublishedOnce(t *testing.T) {
	for _, refusingBefore := range []bool{false, true} {
		name := "fresh"
		if refusingBefore {
			name = "after an outage tick"
		}
		t.Run(name, func(t *testing.T) {
			c := &signalCapture{}
			h := newTestHandler(&trackingRouter{}, nil, nil,
				WithBudgetGate(allowingGate(), &fakeCostEstimator{}),
				WithSignalPublisher(signalPublisher(t, c, 16)))
			v := budgetVerdict{status: http.StatusPaymentRequired, errType: budgetErrorType, code: "insufficient_quota", scope: budgetScopeFieldProject, message: "budget"}
			client := newScriptedClientSocket()
			serve := func(w http.ResponseWriter, r *http.Request) {
				s := newTestSession(t, h, client, newFakeProviderSocket())
				ctx, cancel := schemas.NewBifrostContextWithCancel(r.Context())
				defer cancel()
				s.ctx, s.cancel = ctx, cancel
				if refusingBefore {
					s.refuseTurns(budgetVerdict{status: http.StatusServiceUnavailable, errType: "api_error", code: "nats_unavailable"})
				}
				s.closeOnBudget(v)
				s.closeOnBudget(v)
				w.WriteHeader(http.StatusOK)
			}
			_, records := serveRecorded(t, serve, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", false))
			waitSignals(t, c, 1)
			time.Sleep(30 * time.Millisecond) // a second signal would be published by now
			got := resourceSignals(t, c)
			if len(got) != 1 || len(records) != 1 || string(got[0].EventID) != records[0].EventID.String() {
				t.Fatalf("signals = %+v rows %d", got, len(records))
			}
			if client.code() != RealtimeClosePolicy {
				t.Fatalf("close code %v", client.code())
			}
		})
	}
}

// TestResourceRefusalWithoutAPublisherStillHasAReference: with the signal
// publisher off a delivered rate-limit refusal still names a reference in
// error.reference (it resolves to nothing), and the message is unchanged.
func TestResourceRefusalWithoutAPublisherStillHasAReference(t *testing.T) {
	h := newTestHandler(&trackingRouter{}, nil, nil, WithBudgetGate(newScopedChecker(block402(), allow()), &fakeCostEstimator{}))
	resp, _ := serveRecorded(t, h.Chat, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", false))
	var body openAIError
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil || resp.Code != http.StatusPaymentRequired {
		t.Fatalf("%d %s", resp.Code, resp.Body.String())
	}
	if _, err := signalpub.ParseNoticeReference(body.Error.Reference); err != nil || body.Error.Message != "project budget exhausted for this billing period" {
		t.Fatalf("refusal body %s", resp.Body.String())
	}
}
