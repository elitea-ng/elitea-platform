package output

// The blocked notice of a refused tool call on its way to the browser
// (ADR-0058 decision 10, story E6.9, issue 2681).
//
// The component that refuses a tool call (the worker for its in-process
// controls) may put `blocked_notice` into the `response_metadata` of the
// call's `agent_tool_error` frame. Main does not trust it: before the frame
// is stored for replay, ProjectToolBlockedNotice rebuilds the member from a
// closed set and drops anything that does not fit:
//
//   - only an `agent_tool_error` frame may carry one; on any other frame
//     type the member is removed;
//   - `kind` must be one of the three tool-level kinds (tool_denied,
//     approval_rejected, egress_refused); any other value drops the member
//     (a run-level kind belongs on the terminal failure frame, which Main
//     writes itself);
//   - `reference` is kept only as 32 lower-case hex characters;
//   - `reported` is Main's, never the worker's: it is true exactly when the
//     organisation shows a sign-in security notice (the same rule as every
//     other notice Main sends);
//   - every other field (a stage, a policy, a retry_after, a tool or host
//     name, a scope) is dropped, so the notice names the kind and nothing a
//     person could use to tune an attack.
//
// The rewrite is a pure function of the frame, so a redelivered frame is
// rewritten to the same bytes and replay stays idempotent. A frame whose
// JSON cannot be read is passed through unchanged: the codec already
// validated it, and a notice is never a reason to refuse the run's output.

import (
	"bytes"
	"encoding/json"
)

// The tool-level kinds of a blocked notice (the BlockedNotice `kind` enum;
// securitysignal.NoticeKind holds the whole set).
const (
	NoticeKindToolDenied       = "tool_denied"
	NoticeKindApprovalRejected = "approval_rejected"
	NoticeKindEgressRefused    = "egress_refused"
)

// toolNoticeKinds are the kinds a tool-call error frame may carry.
var toolNoticeKinds = map[string]bool{
	NoticeKindToolDenied:       true,
	NoticeKindApprovalRejected: true,
	NoticeKindEgressRefused:    true,
}

// ToolNoticeKinds are the kinds ProjectToolBlockedNotice keeps, for tests
// and docs.
func ToolNoticeKinds() []string {
	return []string{NoticeKindToolDenied, NoticeKindApprovalRejected, NoticeKindEgressRefused}
}

const (
	toolErrorFrameType   = "agent_tool_error"
	blockedNoticeMember  = "blocked_notice"
	noticeReferenceBytes = 32
)

// toolNoticeIn is what is read of a frame's notice.
type toolNoticeIn struct {
	Kind      json.RawMessage `json:"kind"`
	Reference json.RawMessage `json:"reference"`
}

// ProjectToolBlockedNotice answers the browser data with the frame's
// `response_metadata.blocked_notice` admitted or removed (see above), with
// `reported` set to reported. The data is returned unchanged when it has no
// such member, and when it cannot be read as a frame.
func ProjectToolBlockedNotice(data json.RawMessage, reported bool) json.RawMessage {
	if !bytes.Contains(data, []byte(`"`+blockedNoticeMember+`"`)) {
		return data
	}
	var frame map[string]json.RawMessage
	if json.Unmarshal(data, &frame) != nil {
		return data
	}
	var metadata map[string]json.RawMessage
	if raw, ok := frame["response_metadata"]; !ok || json.Unmarshal(raw, &metadata) != nil || metadata == nil {
		return data
	}
	raw, ok := metadata[blockedNoticeMember]
	if !ok {
		return data
	}
	var frameType string
	_ = json.Unmarshal(frame["type"], &frameType)
	notice, keep := admitToolNotice(frameType, raw, reported)
	if keep {
		metadata[blockedNoticeMember] = notice
		if out := rewrite(data, frame, metadata); len(out) <= MaxNodeEventOutputBytes {
			return out
		}
		// The admitted notice would push the frame past its bound: the
		// frame goes without it, as the generic tool error it was.
	}
	delete(metadata, blockedNoticeMember)
	return rewrite(data, frame, metadata)
}

// rewrite answers data with its response_metadata re-encoded from
// metadata, else data unchanged.
func rewrite(data json.RawMessage, frame, metadata map[string]json.RawMessage) json.RawMessage {
	encodedMetadata, err := marshalOrdered(frame["response_metadata"], metadata)
	if err != nil {
		return data
	}
	return replaceMember(data, frame, "response_metadata", encodedMetadata)
}

// admitToolNotice rebuilds the notice of a frame of frameType, or false
// when it must be removed.
func admitToolNotice(frameType string, raw json.RawMessage, reported bool) (json.RawMessage, bool) {
	if frameType != toolErrorFrameType {
		return nil, false
	}
	var in toolNoticeIn
	if json.Unmarshal(raw, &in) != nil {
		return nil, false
	}
	var kind string
	if json.Unmarshal(in.Kind, &kind) != nil || !toolNoticeKinds[kind] {
		return nil, false
	}
	out := BlockedNotice{Kind: kind, Reported: reported}
	var reference string
	if json.Unmarshal(in.Reference, &reference) == nil && validNoticeReference(reference) {
		out.Reference = reference
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, false
	}
	return encoded, true
}

// validNoticeReference: 32 lower-case hex characters.
func validNoticeReference(reference string) bool {
	if len(reference) != noticeReferenceBytes {
		return false
	}
	for i := range len(reference) {
		c := reference[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// marshalOrdered encodes members in the key order of original (the order
// the worker wrote), so the frame changes only where the notice changed.
// A key that original does not hold is not written.
func marshalOrdered(original json.RawMessage, members map[string]json.RawMessage) (json.RawMessage, error) {
	keys, err := objectKeys(original)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	for _, key := range keys {
		value, ok := members[key]
		if !ok {
			continue
		}
		if !first {
			buf.WriteByte(',')
		}
		first = false
		name, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		buf.Write(name)
		buf.WriteByte(':')
		buf.Write(value)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// replaceMember answers data with member's value replaced by value, keeping
// every other member's bytes and the key order.
func replaceMember(data json.RawMessage, frame map[string]json.RawMessage, member string, value json.RawMessage) json.RawMessage {
	frame[member] = value
	encoded, err := marshalOrdered(data, frame)
	if err != nil {
		return data
	}
	return encoded
}

// objectKeys answers the top-level keys of one JSON object, in order.
func objectKeys(raw json.RawMessage) ([]string, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	var keys []string
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, _ := token.(string)
		// A repeated key is written once, with the value the decoder kept
		// (the last one), so the rewrite is one faithful object.
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
		var skip json.RawMessage
		if err := decoder.Decode(&skip); err != nil {
			return nil, err
		}
	}
	return keys, nil
}
