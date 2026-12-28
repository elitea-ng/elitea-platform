package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	toolkitexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

func testResumeCursor(now time.Time) resumeCursor {
	return resumeCursor{StreamID: "stream-1", ProjectID: objectids.ProjectIDFromTestNumber(2), ActorID: objectids.UserIDFromTestNumber(7), RequestID: json.RawMessage(`"call-17"`), ExecutionID: "execution-1", ResponseMessageID: "message-1", ApplicationID: objectids.ApplicationIDFromTestNumber(20), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(30), ToolName: "agent", ExpiresAt: now.Add(time.Hour).Unix()}
}

func TestResumeCursorSurvivesReplacementAndRejectsInvalidInput(t *testing.T) {
	now := time.Now()
	key := bytes.Repeat([]byte{42}, 32)
	codec, err := NewResumeCursorCodec(vaultsealtest.Ring(key))
	if err != nil {
		t.Fatal(err)
	}
	cursor := testResumeCursor(now)
	encoded, err := codec.seal(cursor, now)
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := NewResumeCursorCodec(vaultsealtest.Ring(key))
	if err != nil {
		t.Fatal(err)
	}
	restored, err := replacement.open(encoded, now.Add(time.Minute))
	if err != nil || restored.ExecutionID != cursor.ExecutionID || !bytes.Equal(restored.RequestID, cursor.RequestID) {
		t.Fatalf("restored=%#v err=%v", restored, err)
	}
	encoded2, err := codec.seal(cursor, now)
	if err != nil || encoded == encoded2 {
		t.Fatal("cursor encryption reused its nonce")
	}
	other, _ := NewResumeCursorCodec(vaultsealtest.Ring(bytes.Repeat([]byte{43}, 32)))
	if _, err := other.open(encoded, now); err == nil {
		t.Fatal("another key accepted cursor")
	}
	for _, bad := range []string{"", strings.Repeat("x", maxResumeCursorBytes+1), encoded[:len(encoded)/2], "!" + encoded[1:]} {
		if _, err := codec.open(bad, now); err == nil {
			t.Fatal("invalid cursor accepted")
		}
	}
	if _, err := codec.open(encoded, now.Add(time.Hour)); err == nil {
		t.Fatal("expired cursor accepted")
	}
	cursor.ExpiresAt = now.Add(2 * resumeCursorLifetime).Unix()
	if _, err := codec.seal(cursor, now); err == nil {
		t.Fatal("unbounded lifetime accepted")
	}
	if _, err := NewResumeCursorCodec(nil); err == nil {
		t.Fatal("missing master key accepted")
	}
}

func TestResumeGETChecksCallerScopeAndCurrentExportWithoutStartingWork(t *testing.T) {
	codec, _ := NewResumeCursorCodec(vaultsealtest.Ring(bytes.Repeat([]byte{42}, 32)))
	for _, test := range []struct {
		name         string
		actor        objectids.UserID
		path, accept string
		removed      bool
		want         int
	}{
		{"completed", objectids.UserIDFromTestNumber(7), "/app/00000000-0000-0000-0000-000000000002/mcp", "text/event-stream", false, 204},
		{"different actor", objectids.UserIDFromTestNumber(8), "/app/00000000-0000-0000-0000-000000000002/mcp", "text/event-stream", false, 403},
		{"different project", objectids.UserIDFromTestNumber(7), "/app/00000000-0000-0000-0000-000000000003/mcp", "text/event-stream", false, 404},
		{"different scope", objectids.UserIDFromTestNumber(7), "/app/00000000-0000-0000-0000-000000000002/mcp/applications", "text/event-stream", false, 404},
		{"removed export", objectids.UserIDFromTestNumber(7), "/app/00000000-0000-0000-0000-000000000002/mcp", "text/event-stream", true, 403},
		{"wrong accept", objectids.UserIDFromTestNumber(7), "/app/00000000-0000-0000-0000-000000000002/mcp", "application/json", false, 406},
	} {
		t.Run(test.name, func(t *testing.T) {
			cursor := testResumeCursor(time.Now())
			cursor.Complete = true
			encoded, err := codec.seal(cursor, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			source := &funcSource{fn: func(string, scope) ([]Tool, error) {
				if test.removed {
					return nil, nil
				}
				return []Tool{{Name: "agent", applicationID: objectids.ApplicationIDFromTestNumber(20), applicationVersionID: objectids.ApplicationVersionIDFromTestNumber(30)}}, nil
			}}
			start := &recordingStart{}
			permissions := allowRuns()
			permissions.userID = test.actor
			handler := NewHandler(nil, nil, start, permissions, WithResumeCursorCodec(codec))
			handler.source = source
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}))
			request.Header.Set("Accept", test.accept)
			request.Header.Set("Last-Event-ID", encoded)
			response := httptest.NewRecorder()
			newTestRouter(handler).ServeHTTP(response, request)
			if response.Code != test.want || start.calls != 0 {
				t.Fatalf("status=%d want=%d admissions=%d body=%s", response.Code, test.want, start.calls, response.Body.String())
			}
		})
	}
}

func TestResumeStreamFramesKeepRequestIdentity(t *testing.T) {
	codec, _ := NewResumeCursorCodec(vaultsealtest.Ring(bytes.Repeat([]byte{42}, 32)))
	cursor := testResumeCursor(time.Now())
	encoded, err := codec.seal(cursor, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	if err := startResumeStream(response, encoded); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{resumeCodec: codec}
	handler.finishResumeStream(response, cursor, newResult(cursor.RequestID, map[string]any{"content": []any{}}))
	body := response.Body.String()
	if response.Header().Get("Content-Type") != "text/event-stream" || !response.Flushed || !strings.Contains(body, "data:\nretry: 1000\n\n") || strings.Count(body, "event: message") != 1 || !strings.Contains(body, `"id":"call-17"`) {
		t.Fatalf("invalid SSE response: %s", body)
	}
	var ids []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "id: ") {
			ids = append(ids, strings.TrimPrefix(line, "id: "))
		}
	}
	if len(ids) != 2 {
		t.Fatalf("ids=%v", ids)
	}
	final, err := codec.open(ids[1], time.Now())
	if err != nil || !final.Complete || final.StreamID != cursor.StreamID {
		t.Fatalf("final cursor=%#v err=%v", final, err)
	}
}

func TestResumeObservationFailureDoesNotFinishStream(t *testing.T) {
	codec, _ := NewResumeCursorCodec(vaultsealtest.Ring(bytes.Repeat([]byte{42}, 32)))
	handler := &Handler{resumeCodec: codec}
	response := httptest.NewRecorder()
	var unavailable map[string]any
	handler.finishResumeStream(response, testResumeCursor(time.Now()), newResult(json.RawMessage(`1`), unavailable))
	if response.Body.Len() != 0 {
		t.Fatalf("transient observation became terminal: %s", response.Body.String())
	}
}

type resumeToolkitStub struct {
	observed   toolkitexecutionapp.ReadToolResultReference
	admissions int
	err        error
	delay      time.Duration
}

func (s *resumeToolkitStub) Execute(context.Context, toolkitexecutionapp.ExecuteCurrentReadToolRequest) (toolkitexecutionapp.CurrentReadToolExecutionOutcome, error) {
	s.admissions++
	return toolkitexecutionapp.CurrentReadToolExecutionOutcome{}, errors.New("unexpected execute")
}
func (s *resumeToolkitStub) Admit(context.Context, toolkitexecutionapp.ExecuteCurrentReadToolRequest) (toolkitexecutionapp.AdmittedCurrentReadTool, error) {
	s.admissions++
	return toolkitexecutionapp.AdmittedCurrentReadTool{}, errors.New("unexpected admit")
}
func (s *resumeToolkitStub) WaitForResult(_ context.Context, r toolkitexecutionapp.ReadToolResultReference) (toolkitexecutionapp.CurrentReadToolExecutionOutcome, error) {
	s.observed = r
	time.Sleep(s.delay)
	return toolkitexecutionapp.CurrentReadToolExecutionOutcome{ExecutionID: r.ExecutionID, Completion: toolkitexecutionapp.Completion{ResultJSON: json.RawMessage(`{"marker":"one-result"}`)}}, s.err
}

func TestToolkitResumeGETUsesOnlyOriginalResultReference(t *testing.T) {
	codec, _ := NewResumeCursorCodec(vaultsealtest.Ring(bytes.Repeat([]byte{42}, 32)))
	for _, transient := range []bool{false, true} {
		t.Run(map[bool]string{false: "completed", true: "temporary storage error"}[transient], func(t *testing.T) {
			cursor := testResumeCursor(time.Now())
			cursor.ApplicationID = objectids.ApplicationIDFromTestNumber(0)
			cursor.ApplicationVersionID = objectids.ApplicationVersionIDFromTestNumber(0)
			cursor.ResponseMessageID = ""
			cursor.ToolkitID = objectids.ToolkitIDFromTestNumber(31)
			cursor.ToolkitResult = &toolkitexecutionapp.ReadToolResultReference{ExecutionID: cursor.ExecutionID, ToolkitType: "mcp", ToolkitName: "echo", ToolName: "echo_marker"}
			encoded, err := codec.seal(cursor, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			service := &resumeToolkitStub{}
			if transient {
				service.err = errors.New("storage unavailable")
			}
			handler := NewHandler(nil, nil, nil, allowRuns(), WithResumeCursorCodec(codec), WithToolkitExecuteRead(service))
			handler.source = &funcSource{fn: func(string, scope) ([]Tool, error) {
				return []Tool{{Name: cursor.ToolName, toolkitID: objectids.ToolkitIDFromTestNumber(31), toolkitToolName: "echo_marker"}}, nil
			}}
			request := httptest.NewRequest(http.MethodGet, "/app/00000000-0000-0000-0000-000000000002/mcp", nil)
			request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}))
			request.Header.Set("Accept", "text/event-stream")
			request.Header.Set("Last-Event-ID", encoded)
			response := httptest.NewRecorder()
			newTestRouter(handler).ServeHTTP(response, request)
			if response.Code != 200 || service.admissions != 0 || service.observed != *cursor.ToolkitResult {
				t.Fatalf("status=%d admissions=%d reference=%#v", response.Code, service.admissions, service.observed)
			}
			count := strings.Count(response.Body.String(), "event: message")
			if transient && count != 0 || !transient && (count != 1 || !strings.Contains(response.Body.String(), "one-result")) {
				t.Fatalf("unexpected stream: %s", response.Body.String())
			}
		})
	}
}

// TestResumeStreamKeepsAnIdleWaitAlive: between the primed cursor and the
// result a tools/call stream waits up to mcpRunDeadline (90 seconds) in
// silence, within a second or two of the 100-second idle timeout of a
// Cloudflare-style proxy in front of the load balancer. The stream writes an
// SSE comment while it waits, and the result still arrives as one event.
func TestResumeStreamKeepsAnIdleWaitAlive(t *testing.T) {
	previous := streamKeepalive
	streamKeepalive = 20 * time.Millisecond
	t.Cleanup(func() { streamKeepalive = previous })

	codec, _ := NewResumeCursorCodec(vaultsealtest.Ring(bytes.Repeat([]byte{42}, 32)))
	cursor := testResumeCursor(time.Now())
	cursor.ApplicationID = objectids.ApplicationIDFromTestNumber(0)
	cursor.ApplicationVersionID = objectids.ApplicationVersionIDFromTestNumber(0)
	cursor.ResponseMessageID = ""
	cursor.ToolkitID = objectids.ToolkitIDFromTestNumber(31)
	cursor.ToolkitResult = &toolkitexecutionapp.ReadToolResultReference{ExecutionID: cursor.ExecutionID, ToolkitType: "mcp", ToolkitName: "echo", ToolName: "echo_marker"}
	encoded, err := codec.seal(cursor, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	service := &resumeToolkitStub{delay: 150 * time.Millisecond}
	handler := NewHandler(nil, nil, nil, allowRuns(), WithResumeCursorCodec(codec), WithToolkitExecuteRead(service))
	handler.source = &funcSource{fn: func(string, scope) ([]Tool, error) {
		return []Tool{{Name: cursor.ToolName, toolkitID: objectids.ToolkitIDFromTestNumber(31), toolkitToolName: "echo_marker"}}, nil
	}}
	request := httptest.NewRequest(http.MethodGet, "/app/00000000-0000-0000-0000-000000000002/mcp", nil)
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}))
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("Last-Event-ID", encoded)
	response := httptest.NewRecorder()
	newTestRouter(handler).ServeHTTP(response, request)

	body := response.Body.String()
	keepalive := strings.Index(body, ": keepalive\n\n")
	message := strings.Index(body, "event: message")
	if response.Code != 200 || keepalive < 0 || message < 0 || keepalive > message {
		t.Fatalf("status=%d stream=%q; want a keepalive comment before the one result event", response.Code, body)
	}
	if strings.Count(body, "event: message") != 1 || !strings.Contains(body, "one-result") {
		t.Fatalf("the result did not arrive intact: %q", body)
	}
}
