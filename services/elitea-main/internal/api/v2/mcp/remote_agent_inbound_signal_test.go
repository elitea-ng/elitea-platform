package mcp

// ADR-0058 E2.7 (issue #2366): each refusal of the inbound remote agent
// checks hands exactly one signal on, after its audit event and naming it;
// the answer the caller gets does not change.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/remoteagent"
	"go.opentelemetry.io/otel/trace"
)

type refusalSignalsStub struct {
	mu  sync.Mutex
	got []RemoteAgentRefusal
}

func (s *refusalSignalsStub) RemoteAgentRefused(r RemoteAgentRefusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, r)
}

func newSignalledInbound(t *testing.T, verifier AssertionVerifier, audit *remoteAuditStub, governed bool) (*RemoteAgentInbound, *refusalSignalsStub) {
	t.Helper()
	signals := &refusalSignalsStub{}
	inbound, err := NewRemoteAgentInbound(RemoteAgentInboundConfig{
		PublicOrigin: "https://elitea.example.com/", Verifier: verifier, Audit: audit, Governed: governed, Signals: signals,
	})
	if err != nil {
		t.Fatal(err)
	}
	return inbound, signals
}

func requireOneRefusal(t *testing.T, signals *refusalSignalsStub, audit *remoteAuditStub, code, operation string, userID objectids.UserID) RemoteAgentRefusal {
	t.Helper()
	if len(signals.got) != 1 || len(audit.events) != 1 {
		t.Fatalf("signals %+v, audit events %d: want one of each", signals.got, len(audit.events))
	}
	r := signals.got[0]
	if r.Code != code || r.Operation != operation || r.UserID != userID || r.ProjectID != objectids.ProjectIDFromTestNumber(9) {
		t.Fatalf("refusal %+v", r)
	}
	if r.RefusalID == "" || r.RefusalID != audit.events[0].ID {
		t.Fatalf("refusal id %q, audit event id %q", r.RefusalID, audit.events[0].ID)
	}
	if audit.err == nil && r.AuditEventID != audit.events[0].ID {
		t.Fatalf("the signal does not name its audit event: %+v", r)
	}
	if audit.err != nil && r.AuditEventID != "" {
		t.Fatalf("the signal names an audit event that was not written: %+v", r)
	}
	return r
}

func TestAssertionRefusalHandsOneSignal(t *testing.T) {
	for _, test := range []struct {
		name     string
		verifier *assertionVerifierStub
		audit    *remoteAuditStub
		status   int
		code     string
	}{
		{"replayed", &assertionVerifierStub{err: &remoteagent.RefusalError{Code: remoteagent.CodeReplayed}}, &remoteAuditStub{}, http.StatusUnauthorized, remoteagent.CodeReplayed},
		{"refusal not audited", &assertionVerifierStub{err: &remoteagent.RefusalError{Code: remoteagent.CodeExpired}},
			&remoteAuditStub{err: errors.New("database down")}, http.StatusUnauthorized, remoteagent.CodeExpired},
	} {
		t.Run(test.name, func(t *testing.T) {
			inbound, signals := newSignalledInbound(t, test.verifier, test.audit, false)
			recorder, seen := serveInbound(inbound, patContext(), "a.b.c")
			if recorder.Code != test.status || seen != nil || !strings.Contains(recorder.Body.String(), `"code":"`+test.code+`"`) {
				t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
			}
			requireOneRefusal(t, signals, test.audit, test.code, OperationEndpoint, objectids.UserIDFromTestNumber(42))
		})
	}

	// A request with no authenticated user names no person (no presenter:
	// the assertion is malformed).
	verifier := &assertionVerifierStub{}
	audit := &remoteAuditStub{}
	inbound, signals := newSignalledInbound(t, verifier, audit, false)
	recorder, _ := serveInbound(inbound, context.Background(), "a.b.c")
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", recorder.Code)
	}
	requireOneRefusal(t, signals, audit, remoteagent.CodeMalformed, OperationEndpoint, objectids.UserID{})

	// An unavailable check refused nothing: the 503 is unchanged, the audit
	// event is written, and no signal is raised.
	audit = &remoteAuditStub{}
	inbound, signals = newSignalledInbound(t, &assertionVerifierStub{err: errors.New("database down")}, audit, false)
	if recorder, _ := serveInbound(inbound, patContext(), "a.b.c"); recorder.Code != http.StatusServiceUnavailable ||
		len(audit.events) != 1 || len(signals.got) != 0 {
		t.Fatalf("unavailable: status %d, audit %d, signals %+v", recorder.Code, len(audit.events), signals.got)
	}

	// The request's trace id travels with the refusal.
	audit = &remoteAuditStub{}
	inbound, signals = newSignalledInbound(t, &assertionVerifierStub{err: &remoteagent.RefusalError{Code: remoteagent.CodeReplayed}}, audit, false)
	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	traced := trace.ContextWithSpanContext(patContext(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID}))
	serveInbound(inbound, traced, "a.b.c")
	if len(signals.got) != 1 || signals.got[0].TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("trace: %+v", signals.got)
	}

	// An accepted assertion hands nothing on.
	audit = &remoteAuditStub{}
	inbound, signals = newSignalledInbound(t, &assertionVerifierStub{}, audit, false)
	if recorder, _ := serveInbound(inbound, patContext(), "a.b.c"); recorder.Code != http.StatusNoContent || len(signals.got) != 0 {
		t.Fatalf("accepted: status %d, signals %+v", recorder.Code, signals.got)
	}
}

func TestInvocationRefusalHandsOneSignal(t *testing.T) {
	audit := &remoteAuditStub{}
	inbound, signals := newSignalledInbound(t, &assertionVerifierStub{}, audit, true)
	h := &Handler{remoteAgents: inbound}
	refused := h.admitAgentInvocation(patContext(), objectids.ProjectIDFromTestNumber(9), Tool{Name: "researcher"}, "do it")
	if refused.refusal == nil || !strings.Contains(fmt.Sprint(refused.refusal), remoteagent.CodeAgentCallerNeeded) {
		t.Fatalf("refusal = %+v", refused)
	}
	requireOneRefusal(t, signals, audit, remoteagent.CodeAgentCallerNeeded, OperationToolsCall, objectids.UserIDFromTestNumber(42))
}

func TestScopeRefusalHandsOneSignal(t *testing.T) {
	audit := &remoteAuditStub{}
	inbound, signals := newSignalledInbound(t, &assertionVerifierStub{}, audit, true)
	h := &Handler{remoteAgents: inbound}
	err := fmt.Errorf("admit: %w", &agentexecutionapp.AssertedScopeError{ToolkitType: "jira"})
	result, ok := h.scopeRefusal(patContext(), objectids.ProjectIDFromTestNumber(9), Tool{Name: "researcher"}, err)
	if !ok || !strings.Contains(fmt.Sprint(result), remoteagent.CodeScopeExceeded) {
		t.Fatalf("result = %v", result)
	}
	requireOneRefusal(t, signals, audit, remoteagent.CodeScopeExceeded, OperationToolsCall, objectids.UserIDFromTestNumber(42))
}
