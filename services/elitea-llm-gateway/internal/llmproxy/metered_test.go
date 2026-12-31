package llmproxy

// metered_test.go — the metered-call API (#1238, metered.go).
//
// The properties under test: a refusal is the LLM refusal byte for byte and
// comes before any provider I/O (the gateway calls no provider here; the
// worker calls none until admit answers 200); an unpriced operation is refused
// before the budget gate is asked; a settlement bills once per caller event id,
// with a derived member id; and an admission cannot be spent by anyone but the
// identity it was issued to.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/cost"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/failmode"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
)

// fakeMeteredPricer prices from a fixed table and counts lookups.
type fakeMeteredPricer struct {
	prices  map[string]cost.MeteredPrice
	lookups atomic.Int64
}

func (f *fakeMeteredPricer) MeteredPrice(_ context.Context, provider, operation string) (cost.MeteredPrice, bool) {
	f.lookups.Add(1)
	price, ok := f.prices[provider+"/"+operation]
	return price, ok
}

func defaultMeteredPrices() *fakeMeteredPricer {
	return &fakeMeteredPricer{prices: map[string]cost.MeteredPrice{
		"tavily/web_search":      {Unit: cost.MeteredUnitCredit, NanoUSDPerUnit: 8_000_000},
		"firecrawl/web_fetch":    {Unit: cost.MeteredUnitPage, NanoUSDPerUnit: 3_800_000},
		"ddg_instant/web_search": {Unit: cost.MeteredUnitRequest, NanoUSDPerUnit: 0},
		"browser/engine_seconds": {Unit: cost.MeteredUnitSecond, NanoUSDPerUnit: 5_000_000},
	}}
}

// meteredTestSecret is the identity secret of every metered test handler: the
// metered routes refuse a gateway without one.
var meteredTestSecret = []byte("metered-test-identity-secret")

func newMeteredHandler(gate BudgetChecker, pricer MeteredPricer, opts ...HandlerOption) *Handler {
	opts = append([]HandlerOption{WithBudgetGate(gate, &fakeCostEstimator{}), WithMeteredPrices(pricer)}, opts...)
	return newTestHandler(&trackingRouter{}, nil, meteredTestSecret, opts...)
}

func meteredRequest(t *testing.T, path, project, user, execution string, body any) *http.Request {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	SignIdentityHeaders(req.Header, meteredTestSecret, project, user, "", execution)
	return req
}

func admitBody(provider, operation string) map[string]any {
	return map[string]any{"operation": operation, "provider": provider, "estimate": map[string]any{"credits": 1}}
}

// admit runs one admission as project 42, member 7, execution exec-1.
func admit(t *testing.T, h *Handler, provider, operation string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.MeteredAdmit(rec, meteredRequest(t, "/llm/v1/metered/admit", "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", admitBody(provider, operation)))
	return rec
}

func admissionID(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("admit status = %d, body %s", rec.Code, rec.Body.String())
	}
	var resp meteredAdmitResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.AdmissionID
}

func settleBody(admission, eventID, provider, operation, outcome string, units map[string]any) map[string]any {
	return map[string]any{
		"admission_id": admission, "event_id": eventID, "operation": operation, "provider": provider,
		"units": units, "outcome": outcome,
	}
}

func settle(t *testing.T, h *Handler, project, user, execution string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.MeteredSettle(rec, meteredRequest(t, "/llm/v1/metered/settle", project, user, execution, body))
	return rec
}

// llmRefusalBody is the body the same gate writes for a chat call.
func llmRefusalBody(t *testing.T, gate BudgetChecker) []byte {
	t.Helper()
	router := &trackingRouter{}
	router.chatResp = &schemas.BifrostChatResponse{ID: "unreached"}
	h := newTestHandler(router, nil, nil, WithBudgetGate(gate, &fakeCostEstimator{}))
	rec := httptest.NewRecorder()
	h.Chat(rec, memberChatRequest(t, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007"))
	return rec.Body.Bytes()
}

func TestMeteredAdmitRefusesExhaustedProject(t *testing.T) {
	gate := newScopedChecker(block402(), allow())
	pricer := defaultMeteredPrices()
	rec := admit(t, newMeteredHandler(gate, pricer), "tavily", "web_search")
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", rec.Code)
	}
	if want := llmRefusalBody(t, newScopedChecker(block402(), allow())); !bytes.Equal(rec.Body.Bytes(), want) {
		t.Fatalf("refusal body\n got %s\nwant %s (the LLM refusal)", rec.Body.Bytes(), want)
	}
	if len(gate.billedCalls()) != 0 {
		t.Fatal("a refused admission billed")
	}
}

func TestMeteredAdmitRefusesExhaustedMember(t *testing.T) {
	gate := newScopedChecker(allow(), block402())
	rec := admit(t, newMeteredHandler(gate, defaultMeteredPrices()), "tavily", "web_search")
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", rec.Code)
	}
	if want := llmRefusalBody(t, newScopedChecker(allow(), block402())); !bytes.Equal(rec.Body.Bytes(), want) {
		t.Fatalf("refusal body\n got %s\nwant %s (the LLM refusal)", rec.Body.Bytes(), want)
	}
	if _, code := decodeErrorTypeAndCode(t, rec.Body.Bytes()); code != budgetCodeMember {
		t.Fatalf("code = %q, want %q", code, budgetCodeMember)
	}
}

func TestMeteredAdmitFailClosed503(t *testing.T) {
	gate := newScopedChecker(failmode.Decision{Verdict: failmode.Block503, State: failmode.StateDownPGStale}, allow())
	rec := admit(t, newMeteredHandler(gate, defaultMeteredPrices()), "tavily", "web_search")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if _, code := decodeErrorTypeAndCode(t, rec.Body.Bytes()); code != "nats_unavailable" {
		t.Fatalf("code = %q, want nats_unavailable", code)
	}
}

// An operation with no price row is refused before the budget gate is asked:
// there is no default price and no silent zero.
func TestMeteredAdmitUnpricedRefused(t *testing.T) {
	gate := newScopedChecker(allow(), allow())
	rec := admit(t, newMeteredHandler(gate, defaultMeteredPrices()), "brave", "web_search")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
	if _, code := decodeErrorTypeAndCode(t, rec.Body.Bytes()); code != "metered_operation_unpriced" {
		t.Fatalf("code = %q", code)
	}
	if len(gate.checkedScopes()) != 0 {
		t.Fatalf("the budget gate was asked %v for an unpriced operation", gate.checkedScopes())
	}
	// A gateway with no pricer at all refuses every operation the same way.
	bare := newTestHandler(&trackingRouter{}, nil, meteredTestSecret, WithBudgetGate(gate, &fakeCostEstimator{}))
	if rec := admit(t, bare, "tavily", "web_search"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("no pricer: status = %d, want 422", rec.Code)
	}
}

// The authored rate ceilings run on a metered admission as on a model call.
func TestMeteredAdmitRunsRateCeiling(t *testing.T) {
	snap := snapshotOf(t, govRow(policy.TypeRateLimit, "cap", map[string]any{
		"scope":      map[string]any{"project_ids": []any{"00000000-0000-0000-0000-000000000042"}},
		"rate_limit": map[string]any{"requests_per_min": 1.0},
	}))
	limiter := policy.NewLimiter(policy.LimiterConfig{
		Counter: newStubCounter(),
		Subject: func(kind, key string, window int64) string { return kind + key },
	})
	h := newMeteredHandler(newScopedChecker(allow(), allow()), defaultMeteredPrices(),
		WithGovernancePolicy(fixedPolicy{snap}, limiter, nil))
	if rec := admit(t, h, "tavily", "web_search"); rec.Code != http.StatusOK {
		t.Fatalf("first admission = %d, want 200", rec.Code)
	}
	second := admit(t, h, "tavily", "web_search")
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("second admission = %d, want 429; body %s", second.Code, second.Body.String())
	}
	if second.Header().Get("Retry-After") == "" {
		t.Fatal("a rate refusal carries no Retry-After")
	}
}

// A metered call with no execution has no run to land on.
func TestMeteredAdmitNeedsAnExecution(t *testing.T) {
	h := newMeteredHandler(newScopedChecker(allow(), allow()), defaultMeteredPrices())
	rec := httptest.NewRecorder()
	h.MeteredAdmit(rec, meteredRequest(t, "/llm/v1/metered/admit", "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "", admitBody("tavily", "web_search")))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestMeteredAdmitAnswersPriceAndEstimate(t *testing.T) {
	rec := admit(t, newMeteredHandler(newScopedChecker(allow(), allow()), defaultMeteredPrices()), "tavily", "web_search")
	var resp meteredAdmitResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.AdmissionID == "" || resp.Price.Unit != "credit" || resp.Price.NanoUSDPerUnit != 8_000_000 || resp.EstimateNanoUSD != 8_000_000 {
		t.Fatalf("admission = %+v", resp)
	}
}

// Settling the same event id twice hands the SAME project and member ids to
// the counter both times, so the NATS dedup window, processed_event_ids and
// the ledger key collapse the retry.
func TestMeteredSettleIdempotent(t *testing.T) {
	gate := newScopedChecker(allow(), allow())
	h := newMeteredHandler(gate, defaultMeteredPrices())
	admission := admissionID(t, admit(t, h, "tavily", "web_search"))
	eventID := uuid.NewString()
	body := settleBody(admission, eventID, "tavily", "web_search", "ok", map[string]any{"requests": 1, "credits": 1})
	for range 2 {
		if rec := settle(t, h, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", body); rec.Code != http.StatusOK {
			t.Fatalf("settle = %d, body %s", rec.Code, rec.Body.String())
		}
	}
	h.DrainBilling()
	bills := gate.billedCalls()
	if len(bills) != 4 {
		t.Fatalf("bills = %d, want 4 (project and member, twice)", len(bills))
	}
	ids := map[string]map[string]bool{}
	for _, bill := range bills {
		if ids[bill.scope] == nil {
			ids[bill.scope] = map[string]bool{}
		}
		ids[bill.scope][bill.eventID] = true
	}
	if len(ids[failmode.ScopeProject]) != 1 || !ids[failmode.ScopeProject][eventID] {
		t.Fatalf("project event ids = %v, want only %s", ids[failmode.ScopeProject], eventID)
	}
	if len(ids[failmode.ScopeUser]) != 1 {
		t.Fatalf("member event ids = %v, want one stable id", ids[failmode.ScopeUser])
	}
}

// The member scope is billed under UUIDv5(event_id, "member"): stable for a
// retry, and never the project's id (processed_event_ids would read a shared
// id as a redelivery and the member accumulator would never move). Only the
// project delta carries dimensions, so the ledger gets one row.
func TestMeteredSettleMemberDerivedID(t *testing.T) {
	gate := newScopedChecker(allow(), allow())
	h := newMeteredHandler(gate, defaultMeteredPrices())
	admission := admissionID(t, admit(t, h, "tavily", "web_search"))
	eventID := uuid.NewString()
	rec := settle(t, h, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1",
		settleBody(admission, eventID, "tavily", "web_search", "ok", map[string]any{"requests": 1, "credits": 2}))
	if rec.Code != http.StatusOK {
		t.Fatalf("settle = %d, body %s", rec.Code, rec.Body.String())
	}
	var resp meteredSettleResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.BilledNanoUSD != 16_000_000 {
		t.Fatalf("settle answer = %s (%v), want billed 16000000", rec.Body.String(), err)
	}
	gate.waitForBothBilled(t)
	want := uuid.NewSHA1(uuid.MustParse(eventID), []byte("member")).String()
	for _, bill := range gate.billedCalls() {
		switch bill.scope {
		case failmode.ScopeProject:
			if bill.eventID != eventID || bill.cost != 16_000_000 || bill.dims == nil {
				t.Fatalf("project bill = %+v", bill)
			}
			d := bill.dims
			if d.Operation != failmode.UsageOperationTool || d.Units != 2 || d.Unit != "credit" ||
				d.Provider != "tavily" || d.Model != "web_search" || d.ExecutionID != "exec-1" {
				t.Fatalf("project dims = %+v", d)
			}
		case failmode.ScopeUser:
			if bill.eventID != want || bill.eventID == eventID || bill.dims != nil {
				t.Fatalf("member bill = %+v, want event %s and no dimensions", bill, want)
			}
		}
	}
}

func TestMeteredSettleRejectsForeignAdmission(t *testing.T) {
	gate := newScopedChecker(allow(), allow())
	h := newMeteredHandler(gate, defaultMeteredPrices())
	admission := admissionID(t, admit(t, h, "tavily", "web_search"))
	other := newMeteredHandler(gate, defaultMeteredPrices())
	other.admissionKey = meteredAdmissionKey([]byte("another deployment's secret"))
	// Change the signature's second-to-last character to one it is not.
	// A fixed "AA" suffix left the admission untouched whenever the real
	// signature already ended in it (about 1 run in 256), and the case
	// answered 200. The last character carries padding bits, so it is not
	// the one changed.
	flip := byte('A')
	if admission[len(admission)-2] == flip {
		flip = 'B'
	}
	tampered := admission[:len(admission)-2] + string(flip) + admission[len(admission)-1:]
	cases := map[string]struct {
		h                           *Handler
		project, user, execution    string
		admission, provider, opname string
	}{
		"another project":      {h, "43", "00000000-0000-0000-0000-000000000007", "exec-1", admission, "tavily", "web_search"},
		"another member":       {h, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000008", "exec-1", admission, "tavily", "web_search"},
		"another execution":    {h, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-2", admission, "tavily", "web_search"},
		"another operation":    {h, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", admission, "tavily", "web_fetch"},
		"another provider":     {h, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", admission, "firecrawl", "web_search"},
		"a tampered signature": {h, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", tampered, "tavily", "web_search"},
		"another key":          {other, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", admission, "tavily", "web_search"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rec := settle(t, tc.h, tc.project, tc.user, tc.execution,
				settleBody(tc.admission, uuid.NewString(), tc.provider, tc.opname, "ok", map[string]any{"credits": 1}))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403; body %s", rec.Code, rec.Body.String())
			}
			if _, code := decodeErrorTypeAndCode(t, rec.Body.Bytes()); code != "metered_admission_invalid" {
				t.Fatalf("code = %q", code)
			}
		})
	}
	h.DrainBilling()
	if len(gate.billedCalls()) != 0 {
		t.Fatalf("a refused settlement billed %v", gate.billedCalls())
	}
}

// An admission expires: a settle after the TTL is refused.
func TestMeteredSettleRefusesExpiredAdmission(t *testing.T) {
	h := newMeteredHandler(newScopedChecker(allow(), allow()), defaultMeteredPrices())
	admission := h.signAdmission(meteredAdmission{
		Version: 1, ProjectID: "00000000-0000-0000-0000-000000000042", UserID: "00000000-0000-0000-0000-000000000007", ExecutionID: "exec-1", Provider: "tavily",
		Operation: "web_search", Unit: "credit", NanoPerUnit: 1, ExpiresUnix: time.Now().Add(-time.Second).Unix(),
	})
	rec := settle(t, h, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1",
		settleBody(admission, uuid.NewString(), "tavily", "web_search", "ok", map[string]any{"credits": 1}))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

// A $0 operation still bills: it writes its ledger row and moves the counter
// by zero, so free operations appear in Usage and analytics.
func TestMeteredZeroPriceStillWritesLedgerRow(t *testing.T) {
	gate := newScopedChecker(allow(), allow())
	h := newMeteredHandler(gate, defaultMeteredPrices())
	admission := admissionID(t, admit(t, h, "ddg_instant", "web_search"))
	eventID := uuid.NewString()
	rec := settle(t, h, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1",
		settleBody(admission, eventID, "ddg_instant", "web_search", "ok", map[string]any{"requests": 1}))
	if rec.Code != http.StatusOK {
		t.Fatalf("settle = %d, body %s", rec.Code, rec.Body.String())
	}
	gate.waitForBothBilled(t)
	var project *billCall
	for _, bill := range gate.billedCalls() {
		if bill.scope == failmode.ScopeProject {
			project = &bill
		}
	}
	if project == nil || project.cost != 0 || project.dims == nil || project.dims.Units != 1 ||
		project.dims.Unit != "request" || project.dims.Operation != failmode.UsageOperationTool {
		t.Fatalf("project bill = %+v, want a $0 tool row with 1 request", project)
	}
}

// Firecrawl charges a page for a scrape whose page answered 404: a provider
// error with no reported units bills that charge, but only when the worker
// says the provider reached the target (failure "target_failed"). An egress
// refusal before any I/O, a timeout, a refused key or a rate limit bills
// nothing, and so does any other provider's error.
func TestMeteredSettleBillsTheDocumentedFailureCharge(t *testing.T) {
	cases := map[string]struct {
		provider, operation, failure string
		want                         int64
	}{
		"firecrawl fetch, target failed": {"firecrawl", "web_fetch", "target_failed", 3_800_000},
		"firecrawl fetch, not reached":   {"firecrawl", "web_fetch", "not_reached", 0},
		"firecrawl fetch, refused":       {"firecrawl", "web_fetch", "refused", 0},
		"firecrawl fetch, failed":        {"firecrawl", "web_fetch", "failed", 0},
		"firecrawl fetch, no class":      {"firecrawl", "web_fetch", "", 0},
		"tavily search, target failed":   {"tavily", "web_search", "target_failed", 0},
		// A cloud browser call refused before the engine settles 0 seconds:
		// nothing is billed for it, whatever the failure class.
		"browser, not reached": {"browser", "engine_seconds", "not_reached", 0},
		"browser, failed":      {"browser", "engine_seconds", "failed", 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newMeteredHandler(newScopedChecker(allow(), allow()), defaultMeteredPrices())
			admission := admissionID(t, admit(t, h, tc.provider, tc.operation))
			body := settleBody(admission, uuid.NewString(), tc.provider, tc.operation, "provider_error", map[string]any{})
			if tc.failure != "" {
				body["failure"] = tc.failure
			}
			rec := settle(t, h, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", body)
			var resp meteredSettleResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.BilledNanoUSD != tc.want {
				t.Fatalf("settle = %d %s, want billed %d", rec.Code, rec.Body.String(), tc.want)
			}
			h.DrainBilling()
		})
	}
}

// A gateway without GATEWAY_IDENTITY_SECRET refuses every metered call: a
// per-process key would sign admissions no other replica can verify.
func TestMeteredRoutesRefuseWithoutASharedSecret(t *testing.T) {
	gate := newScopedChecker(allow(), allow())
	h := newTestHandler(&trackingRouter{}, nil, nil,
		WithBudgetGate(gate, &fakeCostEstimator{}), WithMeteredPrices(defaultMeteredPrices()))
	for _, path := range []string{"/llm/v1/metered/admit", "/llm/v1/metered/settle"} {
		rec := httptest.NewRecorder()
		req := meteredRequest(t, path, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", admitBody("tavily", "web_search"))
		if path == "/llm/v1/metered/admit" {
			h.MeteredAdmit(rec, req)
		} else {
			h.MeteredSettle(rec, req)
		}
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: status = %d, want 503", path, rec.Code)
		}
		if _, code := decodeErrorTypeAndCode(t, rec.Body.Bytes()); code != "metered_signing_unconfigured" {
			t.Fatalf("%s: code = %q", path, code)
		}
	}
	if len(gate.checkedScopes()) != 0 {
		t.Fatal("the budget gate was asked without a signing key")
	}
}

// Two replicas that share the identity secret verify each other's
// admissions: a settle may land anywhere.
func TestMeteredAdmissionVerifiesOnAnotherReplica(t *testing.T) {
	gate := newScopedChecker(allow(), allow())
	first := newMeteredHandler(gate, defaultMeteredPrices())
	second := newMeteredHandler(gate, defaultMeteredPrices())
	admission := admissionID(t, admit(t, first, "tavily", "web_search"))
	rec := settle(t, second, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1",
		settleBody(admission, uuid.NewString(), "tavily", "web_search", "ok", map[string]any{"credits": 1}))
	if rec.Code != http.StatusOK {
		t.Fatalf("settle on the other replica = %d, body %s", rec.Code, rec.Body.String())
	}
	second.DrainBilling()
}

// A retried settle says it is a duplicate, so the edge writes one audit row
// per call: on the same replica from its memory, on another from the ledger.
func TestMeteredSettleReportsADuplicate(t *testing.T) {
	gate := newScopedChecker(allow(), allow())
	ledger := &fakeMeteredLedger{billed: map[string]bool{}}
	h := newMeteredHandler(gate, defaultMeteredPrices(), WithMeteredLedger(ledger))
	admission := admissionID(t, admit(t, h, "tavily", "web_search"))
	eventID := uuid.NewString()
	body := settleBody(admission, eventID, "tavily", "web_search", "ok", map[string]any{"credits": 1})
	for i, want := range []bool{false, true} {
		rec := settle(t, h, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", body)
		var resp meteredSettleResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK || resp.Duplicate != want {
			t.Fatalf("settle %d = %d %s, want duplicate %v", i, rec.Code, rec.Body.String(), want)
		}
	}
	other := newMeteredHandler(gate, defaultMeteredPrices(), WithMeteredLedger(ledger))
	ledger.billed[eventID] = true
	rec := settle(t, other, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", body)
	var resp meteredSettleResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.Duplicate {
		t.Fatalf("settle on another replica = %s, want duplicate from the ledger", rec.Body.String())
	}
	h.DrainBilling()
	other.DrainBilling()
}

type fakeMeteredLedger struct {
	mu     sync.Mutex
	billed map[string]bool
}

func (f *fakeMeteredLedger) MeteredEventBilled(_ context.Context, eventID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.billed[eventID], nil
}

// reservingGate admits like the scoped checker and, as the degraded
// CheckBudget does, reserves against a share and adds the hold to the
// request's holds.
type reservingGate struct {
	*scopedBudgetChecker
	degraded *failmode.DegradedCounters
}

func (g *reservingGate) CheckBudget(ctx context.Context, projectID objectids.ProjectID, scope, scopeID string, periodStart, estimate int64) (failmode.Decision, error) {
	decision, err := g.scopedBudgetChecker.CheckBudget(ctx, projectID, scope, scopeID, periodStart, estimate)
	if scope == failmode.ScopeProject && !failmode.IsCheckOnly(ctx) {
		if hold, ok := g.degraded.TryReserve("project:42", 5, 1_000); ok {
			failmode.HoldsFrom(ctx).Add(hold)
		}
	}
	return decision, err
}

// A NATS-down admission's reservation outlives the admit handler: the
// provider is called after it returns, so the hold goes only once the settle
// has put the cost on the counter (CLAUDE.md, "A NATS-down admission RESERVES
// against the share").
func TestMeteredAdmitHoldsTheReservationUntilTheSettle(t *testing.T) {
	gate := &reservingGate{scopedBudgetChecker: newScopedChecker(allow(), allow()), degraded: failmode.NewDegradedCounters()}
	h := newMeteredHandler(gate, defaultMeteredPrices())

	holds := failmode.NewHolds()
	req := meteredRequest(t, "/llm/v1/metered/admit", "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", admitBody("tavily", "web_search"))
	rec := httptest.NewRecorder()
	h.MeteredAdmit(rec, req.WithContext(failmode.WithHolds(req.Context(), holds)))
	holds.End() // the admit handler returns
	admission := admissionID(t, rec)
	if held := gate.degraded.Held("project:42"); held != 5 {
		t.Fatalf("held after the admit returned = %d, want 5 (the reservation must outlive the handler)", held)
	}

	settleHolds := failmode.NewHolds()
	sreq := meteredRequest(t, "/llm/v1/metered/settle", "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1",
		settleBody(admission, uuid.NewString(), "tavily", "web_search", "ok", map[string]any{"credits": 1}))
	srec := httptest.NewRecorder()
	h.MeteredSettle(srec, sreq.WithContext(failmode.WithHolds(sreq.Context(), settleHolds)))
	settleHolds.End()
	if srec.Code != http.StatusOK {
		t.Fatalf("settle = %d, body %s", srec.Code, srec.Body.String())
	}
	h.DrainBilling()
	if held := gate.degraded.Held("project:42"); held != 0 {
		t.Fatalf("held after the settle billed = %d, want 0", held)
	}
	if h.meteredHolds.len() != 0 {
		t.Fatal("the settled admission is still registered")
	}
}

// An admission whose settle never comes to this replica releases its hold
// when the admission expires.
func TestMeteredHoldsReleaseAtExpiry(t *testing.T) {
	holds := newMeteredHolds()
	released := make(chan struct{})
	holds.keep("nonce", func() { close(released) }, 10*time.Millisecond)
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the hold was not released at expiry")
	}
	if holds.len() != 0 {
		t.Fatal("an expired admission is still registered")
	}
	// take after expiry is a no-op.
	holds.take("nonce")()
}

func TestMeteredSettleRefusesANonUUIDEventID(t *testing.T) {
	h := newMeteredHandler(newScopedChecker(allow(), allow()), defaultMeteredPrices())
	admission := admissionID(t, admit(t, h, "tavily", "web_search"))
	rec := settle(t, h, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1",
		settleBody(admission, "not-a-uuid", "tavily", "web_search", "ok", map[string]any{"credits": 1}))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "event_id") {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
}

// A retried settle writes no units on its request-log row: only the first
// settle of an event id carries them, so the log never counts a retry twice.
func TestMeteredSettleLogsUnitsOnlyForTheFirstSettle(t *testing.T) {
	gate := newScopedChecker(allow(), allow())
	h := newMeteredHandler(gate, defaultMeteredPrices())
	admission := admissionID(t, admit(t, h, "tavily", "web_search"))
	body := settleBody(admission, uuid.NewString(), "tavily", "web_search", "ok", map[string]any{"credits": 1})
	sink := &verdictSink{}
	recorder := requestlog.New(sink, nil)
	for range 2 {
		requestlog.Middleware(recorder)(http.HandlerFunc(h.MeteredSettle)).ServeHTTP(httptest.NewRecorder(),
			meteredRequest(t, "/llm/v1/metered/settle", "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", body))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	recorder.Stop(ctx)
	h.DrainBilling()
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.records) != 2 {
		t.Fatalf("records = %d, want 2", len(sink.records))
	}
	if sink.records[0].Metered == nil || sink.records[0].Metered.Units != 1 {
		t.Fatalf("first settle metered = %+v, want 1 unit", sink.records[0].Metered)
	}
	if sink.records[1].Metered != nil {
		t.Fatalf("retried settle metered = %+v, want none", sink.records[1].Metered)
	}
}

// A settlement that names the provider's time puts it on the request-log row
// instead of the gateway's own milliseconds; one that names none, a negative
// or an absurd one keeps the gateway's time (or the one-hour bound), and the
// retried settle carries none.
func TestMeteredSettleLogsTheProviderDuration(t *testing.T) {
	cases := []struct {
		name        string
		send        any
		wantAtLeast time.Duration
		wantExact   time.Duration
	}{
		{name: "provider time", send: 2500, wantExact: 2500 * time.Millisecond},
		{name: "absent", send: nil, wantAtLeast: 0},
		{name: "negative", send: -5, wantAtLeast: 0},
		{name: "absurd", send: int64(1) << 40, wantExact: time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMeteredHandler(newScopedChecker(allow(), allow()), defaultMeteredPrices())
			admission := admissionID(t, admit(t, h, "tavily", "web_search"))
			body := settleBody(admission, uuid.NewString(), "tavily", "web_search", "ok", map[string]any{"credits": 1})
			if tc.send != nil {
				body["duration_ms"] = tc.send
			}
			sink := &verdictSink{}
			recorder := requestlog.New(sink, nil)
			requestlog.Middleware(recorder)(http.HandlerFunc(h.MeteredSettle)).ServeHTTP(httptest.NewRecorder(),
				meteredRequest(t, "/llm/v1/metered/settle", "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", body))
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			recorder.Stop(ctx)
			h.DrainBilling()
			sink.mu.Lock()
			defer sink.mu.Unlock()
			if len(sink.records) != 1 {
				t.Fatalf("records = %d, want 1", len(sink.records))
			}
			got := sink.records[0].Duration
			if tc.wantExact != 0 && got != tc.wantExact {
				t.Fatalf("duration = %s, want %s", got, tc.wantExact)
			}
			if tc.wantExact == 0 && got >= time.Second {
				t.Fatalf("duration = %s, want the gateway's own few milliseconds", got)
			}
		})
	}
}

// A hold that is older than the admission lifetime frees its share, and a
// younger one keeps it (ADR-0075, issue 4850). The lifetime is 10 minutes; the
// test shortens it, because the point is that the expiry reaches the degraded
// counters, not how long the timer is.
func TestAnExpiredAdmissionFreesItsShare(t *testing.T) {
	if meteredAdmissionTTL != 10*time.Minute {
		t.Fatalf("meteredAdmissionTTL = %s; the documentation says 10 minutes", meteredAdmissionTTL)
	}
	gate := &reservingGate{scopedBudgetChecker: newScopedChecker(allow(), allow()), degraded: failmode.NewDegradedCounters()}
	h := newMeteredHandler(gate, defaultMeteredPrices())
	h.meteredTTL = 80 * time.Millisecond

	holds := failmode.NewHolds()
	req := meteredRequest(t, "/llm/v1/metered/admit", "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "exec-1", admitBody("tavily", "web_search"))
	rec := httptest.NewRecorder()
	h.MeteredAdmit(rec, req.WithContext(failmode.WithHolds(req.Context(), holds)))
	holds.End()
	if held := gate.degraded.Held("project:42"); held != 5 {
		t.Fatalf("held after the admit = %d, want 5 while the admission is young", held)
	}
	deadline := time.Now().Add(5 * time.Second)
	for gate.degraded.Held("project:42") != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the share is still held after the admission expired: %d", gate.degraded.Held("project:42"))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if h.meteredHolds.len() != 0 {
		t.Fatal("the expired admission is still registered")
	}
}
