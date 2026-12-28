package security

// The live feed's filter (ADR-0058 E5.12, issue 2414): which frame reaches
// which viewer. A leak here would show an administrator of project A a
// signal id of project B.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/natsbus"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

const (
	projectA = int64(7)
	projectB = int64(8)
)

func frameEvent(t *testing.T, eventType string, payload any) natsbus.Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return natsbus.Event{Type: eventType, Source: "elitea-main", Payload: raw}
}

func projectFrame(id string, project *int64) securitysignal.FeedFrame {
	var typed *objectids.ProjectID
	if project != nil {
		typed = new(objectids.ProjectIDFromTestNumber(uint64(*project)))
	}
	return securitysignal.FeedFrame{SignalID: id, ProjectID: typed, Type: "access.authz_denied", Severity: "medium"}
}

func ptr[T any](v T) *T { return &v }

// viewerOf is a project-only viewer holding the project permission in the
// given projects.
func viewerOf(projects ...int64) viewerScope {
	return viewerScope{holds: func(id objectids.ProjectID) bool {
		for _, p := range projects {
			if p == numberOfTestProject(id) {
				return true
			}
		}
		return false
	}}
}

func TestRelayFrameScopesEveryFrameToTheViewer(t *testing.T) {
	const (
		idA        = "11111111-1111-4111-8111-111111111111"
		idB        = "22222222-2222-4222-8222-222222222222"
		idPlatform = "33333333-3333-4333-8333-333333333333"
	)
	frameA := frameEvent(t, StreamEventType, projectFrame(idA, ptr(projectA)))
	frameB := frameEvent(t, StreamEventType, projectFrame(idB, ptr(projectB)))
	platform := frameEvent(t, StreamEventType, securitysignal.FeedFrame{
		SignalID: idPlatform, Type: "platform.chain_broken", Severity: "critical",
	})
	central := viewerScope{central: true}
	cases := []struct {
		name   string
		scope  viewerScope
		frame  natsbus.Event
		relays bool
	}{
		{"viewer of A gets a frame of A", viewerOf(projectA), frameA, true},
		{"viewer of A gets no frame of B", viewerOf(projectA), frameB, false},
		{"viewer of A and B gets B", viewerOf(projectA, projectB), frameB, true},
		{"project-only viewer never gets the platform partition", viewerOf(projectA, projectB), platform, false},
		{"viewer of no project gets nothing", viewerOf(), frameA, false},
		{"project viewer without a resolver gets nothing", viewerScope{}, frameA, false},
		{"central viewer gets A", central, frameA, true},
		{"central viewer gets B", central, frameB, true},
		{"central viewer gets the platform partition", central, platform, true},
		{"an unexpected type on the subject is dropped", central,
			frameEvent(t, "budget.soft_alert", projectFrame(idA, ptr(projectA))), false},
		{"a canvas roster on the subject is dropped", central,
			frameEvent(t, "canvas.editors", projectFrame(idA, ptr(projectA))), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload, ok := relayFrame(tc.frame, tc.scope)
			if ok != tc.relays {
				t.Fatalf("relayed = %v, want %v", ok, tc.relays)
			}
			if !ok {
				if payload != nil {
					t.Fatalf("a dropped frame returned a payload: %s", payload)
				}
				return
			}
			var got securitysignal.FeedFrame
			if err := json.Unmarshal(payload, &got); err != nil {
				t.Fatal(err)
			}
			var sent securitysignal.FeedFrame
			_ = json.Unmarshal(tc.frame.Payload, &sent)
			if got.SignalID != sent.SignalID {
				t.Fatalf("relayed signal %s, want %s", got.SignalID, sent.SignalID)
			}
		})
	}
}

// A viewer of A never sees an id of B anywhere in what is relayed, whatever
// the frames of B look like.
func TestRelayFrameNeverLeaksAnotherProjectsID(t *testing.T) {
	const idB = "22222222-2222-4222-8222-222222222222"
	viewer := viewerOf(projectA)
	for _, payload := range []any{
		projectFrame(idB, ptr(projectB)),
		// B's id in a frame that claims project A but carries a field the
		// relay does not know: dropped whole.
		map[string]any{"signal_id": idB, "project_id": objectids.ProjectIDFromTestNumber(uint64(projectA)), "type": "access.authz_denied", "severity": "medium", "audience": []int{1}},
		map[string]any{"signal_id": idB, "project_id": objectids.ProjectIDFromTestNumber(uint64(projectB)), "type": "access.authz_denied", "severity": "medium"},
	} {
		if out, ok := relayFrame(frameEvent(t, StreamEventType, payload), viewer); ok || strings.Contains(string(out), idB) {
			t.Fatalf("relayed %s to a viewer of project A", out)
		}
	}
}

func TestRelayFrameDropsMalformedFrames(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	central := viewerScope{central: true}
	for name, payload := range map[string]any{
		"extra field":        map[string]any{"signal_id": id, "project_id": objectids.ProjectIDFromTestNumber(uint64(projectA)), "type": "access.authz_denied", "severity": "medium", "content": "x"},
		"not a uuid":         projectFrame("not-a-uuid", ptr(projectA)),
		"zero project":       projectFrame(id, ptr(int64(0))),
		"project not a guid": map[string]any{"signal_id": id, "project_id": "-3", "type": "access.authz_denied", "severity": "medium"},
		"unknown severity":   securitysignal.FeedFrame{SignalID: id, ProjectID: ptr(objectids.ProjectIDFromTestNumber(uint64(projectA))), Type: "access.authz_denied", Severity: "urgent"},
		"empty type":         securitysignal.FeedFrame{SignalID: id, ProjectID: ptr(objectids.ProjectIDFromTestNumber(uint64(projectA))), Severity: "low"},
		"type with markup":   securitysignal.FeedFrame{SignalID: id, ProjectID: ptr(objectids.ProjectIDFromTestNumber(uint64(projectA))), Type: "<b>x</b>", Severity: "low"},
		"type too long":      securitysignal.FeedFrame{SignalID: id, ProjectID: ptr(objectids.ProjectIDFromTestNumber(uint64(projectA))), Type: strings.Repeat("a", maxFrameType+1), Severity: "low"},
		"array, not object":  []any{id},
	} {
		t.Run(name, func(t *testing.T) {
			if out, ok := relayFrame(frameEvent(t, StreamEventType, payload), central); ok {
				t.Fatalf("relayed %s", out)
			}
		})
	}
	oversized := natsbus.Event{Type: StreamEventType, Payload: json.RawMessage(`"` + strings.Repeat("a", maxFrameBytes) + `"`)}
	if _, ok := relayFrame(oversized, central); ok {
		t.Fatal("relayed an oversized frame")
	}
}

// The scope remembers a project's answer until the refresh, and is bounded.
func TestProjectScopeRemembersUntilReset(t *testing.T) {
	calls := 0
	scope := newProjectScope(func(id objectids.ProjectID) bool { calls++; return numberOfTestProject(id) == projectA })
	for range 3 {
		if !scope.holds(objectids.ProjectIDFromTestNumber(uint64(projectA))) || scope.holds(objectids.ProjectIDFromTestNumber(uint64(projectB))) {
			t.Fatal("wrong answer")
		}
	}
	if calls != 2 {
		t.Fatalf("resolved %d times, want once per project", calls)
	}
	scope.reset()
	scope.holds(objectids.ProjectIDFromTestNumber(uint64(projectA)))
	if calls != 3 {
		t.Fatalf("resolved %d times after the reset, want 3", calls)
	}
	for id := int64(100); id < 100+maxScopedProjects+5; id++ {
		scope.holds(objectids.ProjectIDFromTestNumber(uint64(id)))
	}
	if len(scope.held) > maxScopedProjects {
		t.Fatalf("remembers %d projects, want at most %d", len(scope.held), maxScopedProjects)
	}
}
