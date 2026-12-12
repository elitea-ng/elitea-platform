package output

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

const toolNoticeReference = "0123456789abcdef0123456789abcdef"

func toolFrame(frameType, notice string) json.RawMessage {
	return json.RawMessage(`{"type":"` + frameType + `","stream_id":"s","content":null,"response_metadata":{"tool_run_id":"call-1","tool_name":"send_mail","blocked_notice":` + notice + `,"finish_reason":"error"},"references":[]}`)
}

func noticeOfFrame(t *testing.T, data json.RawMessage) (map[string]any, bool) {
	t.Helper()
	var frame struct {
		ResponseMetadata map[string]json.RawMessage `json:"response_metadata"`
	}
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("frame: %v (%s)", err, data)
	}
	raw, ok := frame.ResponseMetadata["blocked_notice"]
	if !ok {
		return nil, false
	}
	var notice map[string]any
	if err := json.Unmarshal(raw, &notice); err != nil {
		t.Fatal(err)
	}
	return notice, true
}

// AC (E6.9 #2681): a refused tool call, a rejected approval and a refused
// egress host each reach the browser with their kind (and the reference
// the refusing component set); the rest of the frame is byte-for-byte what
// the worker wrote.
func TestAToolErrorKeepsItsToolLevelNotice(t *testing.T) {
	for _, kind := range ToolNoticeKinds() {
		in := toolFrame("agent_tool_error", `{"kind":"`+kind+`","reference":"`+toolNoticeReference+`","reported":true}`)
		out := ProjectToolBlockedNotice(in, true)
		notice, ok := noticeOfFrame(t, out)
		if !ok || notice["kind"] != kind || notice["reference"] != toolNoticeReference || notice["reported"] != true || len(notice) != 3 {
			t.Fatalf("%s: notice = %v (%v)", kind, notice, ok)
		}
		if string(out) != string(in) {
			t.Fatalf("%s: an admitted notice changed the frame:\n%s\n%s", kind, in, out)
		}
	}
	known := map[string]bool{}
	for _, k := range securitysignal.NoticeKinds() {
		known[string(k)] = true
	}
	for _, kind := range ToolNoticeKinds() {
		if !known[kind] {
			t.Errorf("%q is not a contract kind", kind)
		}
	}
}

// AC: an unknown kind, a run-level kind, or a notice on another frame type
// reaches the browser without the member; a reference that is not 32
// lower-case hex characters is dropped from a notice that is kept.
func TestAToolNoticeOutsideTheClosedSetIsDropped(t *testing.T) {
	for name, in := range map[string]json.RawMessage{
		"unknown kind":     toolFrame("agent_tool_error", `{"kind":"detector_hit","reported":true}`),
		"run-level kind":   toolFrame("agent_tool_error", `{"kind":"suspended","reported":true}`),
		"guardrail kind":   toolFrame("agent_tool_error", `{"kind":"guardrail","stage":"input","reported":true}`),
		"kind not string":  toolFrame("agent_tool_error", `{"kind":7,"reported":true}`),
		"not an object":    toolFrame("agent_tool_error", `"tool_denied"`),
		"null":             toolFrame("agent_tool_error", `null`),
		"on a tool end":    toolFrame("agent_tool_end", `{"kind":"tool_denied","reported":true}`),
		"on a chunk":       toolFrame("agent_llm_chunk", `{"kind":"egress_refused","reported":true}`),
		"on a full answer": toolFrame("full_message", `{"kind":"approval_rejected","reported":true}`),
	} {
		out := ProjectToolBlockedNotice(in, false)
		if notice, ok := noticeOfFrame(t, out); ok {
			t.Errorf("%s: notice kept: %v", name, notice)
		}
		if !json.Valid(out) || !strings.Contains(string(out), `"tool_run_id":"call-1"`) || !strings.Contains(string(out), `"finish_reason":"error"`) {
			t.Errorf("%s: the rest of the frame changed: %s", name, out)
		}
	}
	for _, reference := range []string{"0123456789ABCDEF0123456789ABCDEF", "short", toolNoticeReference + "00", `x` + toolNoticeReference[1:]} {
		ref, _ := json.Marshal(reference)
		out := ProjectToolBlockedNotice(toolFrame("agent_tool_error", `{"kind":"tool_denied","reference":`+string(ref)+`,"reported":false}`), false)
		notice, ok := noticeOfFrame(t, out)
		if !ok || notice["kind"] != "tool_denied" || notice["reference"] != nil || notice["reported"] != false {
			t.Errorf("reference %q: notice = %v (%v)", reference, notice, ok)
		}
	}
}

// `reported` is Main's: the organisation's setting, whatever the worker
// wrote (the worker sends false; a forged true or a non-boolean is
// overwritten).
func TestAToolNoticeReportedIsMainsSetting(t *testing.T) {
	for _, worker := range []string{`false`, `true`, `"yes"`, `null`} {
		in := toolFrame("agent_tool_error", `{"kind":"egress_refused","reported":`+worker+`}`)
		for _, want := range []bool{false, true} {
			notice, ok := noticeOfFrame(t, ProjectToolBlockedNotice(in, want))
			if !ok || notice["reported"] != want {
				t.Errorf("worker %s, setting %v: notice = %v", worker, want, notice)
			}
		}
	}
	// The worker's frame: no reported member at all is fine too.
	notice, ok := noticeOfFrame(t, ProjectToolBlockedNotice(toolFrame("agent_tool_error", `{"kind":"tool_denied"}`), true))
	if !ok || notice["reported"] != true {
		t.Errorf("notice = %v", notice)
	}
}

// AC: no notice of these kinds holds the tool name, the host name or the
// suspension scope, whatever the worker put in it (a JSON walk of the
// projected notice).
func TestAToolNoticeNamesTheKindOnly(t *testing.T) {
	planted := []string{"send_mail", "evil.example.com", "internal.corp:8443", "agent:42", "project", "prompt_injection", "0.97"}
	for _, kind := range ToolNoticeKinds() {
		in := toolFrame("agent_tool_error", `{"kind":"`+kind+`","reported":true,"tool":"send_mail","tool_name":"send_mail",`+
			`"host":"evil.example.com","url":"https://evil.example.com/x?token=s3cret","destination":"internal.corp:8443",`+
			`"scope":"agent","scope_key":"agent:42","suspension":{"scope":"project"},"stage":"input","policy":"Block mail",`+
			`"retry_after":30,"detector":"prompt_injection","score":0.97}`)
		notice, ok := noticeOfFrame(t, ProjectToolBlockedNotice(in, false))
		if !ok {
			t.Fatalf("%s: dropped", kind)
		}
		keys := make([]string, 0, len(notice))
		for key := range notice {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, []string{"kind", "reported"}) {
			t.Fatalf("%s: notice keys = %v, want kind and reported only", kind, keys)
		}
		encoded, _ := json.Marshal(notice)
		for _, value := range append(planted, "s3cret", "Block mail") {
			if strings.Contains(string(encoded), value) {
				t.Fatalf("%s: notice holds %q: %s", kind, value, encoded)
			}
		}
	}
}

// A frame with no notice, and a frame that cannot be read, pass unchanged;
// the rewrite is deterministic, so a redelivered frame stays the same
// bytes (replay idempotence).
func TestToolNoticeProjectionIsStableAndLeavesOtherFramesAlone(t *testing.T) {
	plain := json.RawMessage(`{"type":"agent_tool_error","response_metadata":{"tool_run_id":"c"},"content":"blocked_notice text"}`)
	if got := ProjectToolBlockedNotice(plain, false); string(got) != string(plain) {
		t.Fatalf("a frame with no notice changed: %s", got)
	}
	in := toolFrame("agent_tool_error", `{"reported":true,"kind":"tool_denied","host":"x"}`)
	first := ProjectToolBlockedNotice(in, false)
	if second := ProjectToolBlockedNotice(append(json.RawMessage(nil), in...), false); string(second) != string(first) {
		t.Fatalf("not deterministic:\n%s\n%s", first, second)
	}
	if again := ProjectToolBlockedNotice(first, false); string(again) != string(first) {
		t.Fatalf("not idempotent:\n%s\n%s", first, again)
	}
}

// A notice that would push the frame past its bound is dropped, never the
// frame.
func TestAToolNoticeNeverPushesTheFramePastItsBound(t *testing.T) {
	notice := `{"kind":"tool_denied"}`
	base := toolFrame("agent_tool_error", notice)
	pad := MaxNodeEventOutputBytes - len(base) - len(`,"pad":""`)
	in := json.RawMessage(strings.Replace(string(base), `"references":[]`, `"references":[],"pad":"`+strings.Repeat("a", pad)+`"`, 1))
	if len(in) != MaxNodeEventOutputBytes {
		t.Fatalf("fixture is %d bytes, want %d", len(in), MaxNodeEventOutputBytes)
	}
	out := ProjectToolBlockedNotice(in, false)
	if len(out) > MaxNodeEventOutputBytes {
		t.Fatalf("frame grew to %d bytes", len(out))
	}
	if _, ok := noticeOfFrame(t, out); ok {
		t.Fatal("the notice was kept past the bound")
	}
}

// A frame with a repeated key is rewritten as one object holding each key
// once (the value the decoder keeps), and stays stable on a second pass.
func TestAToolNoticeRewriteWritesARepeatedKeyOnce(t *testing.T) {
	in := json.RawMessage(`{"type":"agent_tool_error","response_metadata":{"tool_run_id":"a","tool_run_id":"b","blocked_notice":{"kind":"tool_denied","host":"x"}},"type":"agent_tool_error"}`)
	out := ProjectToolBlockedNotice(in, false)
	if strings.Count(string(out), `"tool_run_id"`) != 1 || strings.Count(string(out), `"type"`) != 1 || !strings.Contains(string(out), `"tool_run_id":"b"`) {
		t.Fatalf("out = %s", out)
	}
	if again := ProjectToolBlockedNotice(out, false); string(again) != string(out) {
		t.Fatalf("not stable: %s", again)
	}
}

// The node event service admits a tool-call error's notice with `reported`
// read from the organisation's settings, before the frame is stored.
func TestNodeEventServiceStampsTheToolNoticeReported(t *testing.T) {
	for _, reported := range []bool{false, true} {
		frame := validNodeEventFrame()
		frame.BrowserData = toolFrame("agent_tool_error", `{"kind":"approval_rejected","reported":false,"tool":"send_mail"}`)
		projector := &nodeEventProjectorStub{}
		service, err := NewNodeEventService(fenceVerifierStub{expected: &frame.Fence}, projector,
			WithNodeEventNoticeSettings(noticeSettingsStub{settings: platformconfig.SecurityNoticeSettings{Reported: reported}}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.IngestNodeEvent(context.Background(), frame); err != nil {
			t.Fatal(err)
		}
		notice, ok := noticeOfFrame(t, projector.frames[0].BrowserData)
		if !ok || notice["kind"] != "approval_rejected" || notice["reported"] != reported || len(notice) != 2 {
			t.Fatalf("reported %v: notice = %v", reported, notice)
		}
	}
}
