package repos

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
)

func codeResultFrame() outputapp.NodeEventFrame {
	return outputapp.NodeEventFrame{
		Fence: runtimedomain.Fence{
			ExecutionID: "execution-1",
			Generation:  7,
		},
	}
}

func codeResultRunID(execID, gen, activationID string) string {
	hash := sha256.New()
	_, _ = hash.Write([]byte("elitea.graph.code.result.v1\x00"))
	for _, field := range []string{execID, gen, activationID} {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(field)))
		_, _ = hash.Write(size[:])
		_, _ = hash.Write([]byte(field))
	}
	return "code-result-" + hex.EncodeToString(hash.Sum(nil))
}

func validCodeResultCall(status string) currentAgentToolCall {
	activationID := strings.Repeat("a", 64)
	runID := codeResultRunID("execution-1", "7", activationID)
	ts := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	prep := uint64(12)
	exec := uint64(45)
	resultObj := map[string]any{
		"revision":         1,
		"execution_id":     "execution-1",
		"generation":       "7",
		"activation_id":    activationID,
		"node_id":          "Code_1",
		"language":         "python",
		"status":           status,
		"phase_timings_ms": map[string]any{"preparation": prep, "execution": exec},
		"output_keys":      []string{"result"},
		"output_truncated": false,
	}
	if status == "failed" {
		resultObj["phase_error"] = map[string]any{
			"phase":   "execution",
			"code":    "pipeline.code_failed",
			"message": "The Code step could not be completed.",
		}
		resultObj["output_keys"] = []string{}
	}
	md := map[string]any{
		"node_type":      "code",
		"langgraph_node": "Code_1",
		"original_name":  "Code_1",
		"language":       "python",
		"code_result_v1": resultObj,
	}
	entry := map[string]any{
		"run_id":           runID,
		"tool_run_id":      runID,
		"tool_name":        "Code_1 / result",
		"metadata":         md,
		"tool_meta":        map[string]any{"name": "Code_1 / result", "metadata": md},
		"tool_inputs":      map[string]any{},
		"tool_output":      `{"result":42}`,
		"timestamp_start":  ts,
		"timestamp_finish": ts,
		"finish_reason":    "stop",
		"error":            nil,
	}
	if status == "failed" {
		entry["tool_output"] = "{}"
		entry["finish_reason"] = "error"
		entry["error"] = "The Code step could not be completed."
	}
	return currentAgentToolCall{key: runID, entry: entry}
}

func TestCodeResultValidationAndBounds(t *testing.T) {
	okCall := validCodeResultCall("completed")
	if err := validateCurrentAgentCodeResultDelta(currentAgentTraceDelta{toolCalls: []currentAgentToolCall{okCall}}, codeResultFrame()); err != nil {
		t.Fatalf("valid completed code_result_v1 rejected: %v", err)
	}
	failedCall := validCodeResultCall("failed")
	if err := validateCurrentAgentCodeResultDelta(currentAgentTraceDelta{toolCalls: []currentAgentToolCall{failedCall}}, codeResultFrame()); err != nil {
		t.Fatalf("valid failed code_result_v1 rejected: %v", err)
	}

	t.Run("rejects unknown fields via DisallowUnknownFields", func(t *testing.T) {
		call := validCodeResultCall("completed")
		for _, md := range []map[string]any{
			currentAgentMap(call.entry, "metadata"),
			currentAgentMap(currentAgentMap(call.entry, "tool_meta"), "metadata"),
		} {
			cr := md["code_result_v1"].(map[string]any)
			cr["unexpected"] = true
		}
		if err := validateCurrentAgentCodeResultDelta(currentAgentTraceDelta{toolCalls: []currentAgentToolCall{call}}, codeResultFrame()); err == nil {
			t.Fatal("expected unknown field in code_result_v1 to fail")
		}
	})

	t.Run("rejects mismatched signed execution identity", func(t *testing.T) {
		call := validCodeResultCall("completed")
		badFrame := codeResultFrame()
		badFrame.Fence.ExecutionID = "execution-other"
		if err := validateCurrentAgentCodeResultDelta(currentAgentTraceDelta{toolCalls: []currentAgentToolCall{call}}, badFrame); err == nil {
			t.Fatal("expected execution_id mismatch to fail")
		}
		badGen := codeResultFrame()
		badGen.Fence.Generation = 99
		if err := validateCurrentAgentCodeResultDelta(currentAgentTraceDelta{toolCalls: []currentAgentToolCall{call}}, badGen); err == nil {
			t.Fatal("expected generation mismatch to fail")
		}
	})

	t.Run("rejects metadata exceeding 2048 bytes", func(t *testing.T) {
		call := validCodeResultCall("completed")
		keys := make([]string, 0, 64)
		for i := 0; i < 64; i++ {
			keys = append(keys, strings.Repeat("k", 40)+string(rune('a'+(i%26))))
		}
		for _, md := range []map[string]any{
			currentAgentMap(call.entry, "metadata"),
			currentAgentMap(currentAgentMap(call.entry, "tool_meta"), "metadata"),
		} {
			md["code_result_v1"].(map[string]any)["output_keys"] = keys
		}
		if err := validateCurrentAgentCodeResultDelta(currentAgentTraceDelta{toolCalls: []currentAgentToolCall{call}}, codeResultFrame()); err == nil {
			t.Fatal("expected >2048B metadata to fail")
		}
	})

	t.Run("rejects unredacted secret or oversized tool_output or amplification", func(t *testing.T) {
		secretCall := validCodeResultCall("completed")
		secretCall.entry["tool_output"] = `{"api_key":"sk-proj-secret1234567890"}`
		if err := validateCurrentAgentCodeResultDelta(currentAgentTraceDelta{toolCalls: []currentAgentToolCall{secretCall}}, codeResultFrame()); err == nil {
			t.Fatal("expected unredacted secret in tool_output to fail")
		}

		oversizedCall := validCodeResultCall("completed")
		oversizedCall.entry["tool_output"] = `{"data":"` + strings.Repeat("a", 21*1024) + `"}`
		if err := validateCurrentAgentCodeResultDelta(currentAgentTraceDelta{toolCalls: []currentAgentToolCall{oversizedCall}}, codeResultFrame()); err == nil {
			t.Fatal("expected >20KiB tool_output to fail")
		}

		deepCall := validCodeResultCall("completed")
		deep := `"leaf"`
		for i := 0; i < 40; i++ {
			deep = `{"n":` + deep + `}`
		}
		deepCall.entry["tool_output"] = deep
		if err := validateCurrentAgentCodeResultDelta(currentAgentTraceDelta{toolCalls: []currentAgentToolCall{deepCall}}, codeResultFrame()); err == nil {
			t.Fatal("expected deep JSON amplification to fail")
		}

		internalKeyCall := validCodeResultCall("completed")
		internalKeyCall.entry["tool_output"] = `{"__elitea_secret":"leaked"}`
		if err := validateCurrentAgentCodeResultDelta(currentAgentTraceDelta{toolCalls: []currentAgentToolCall{internalKeyCall}}, codeResultFrame()); err == nil {
			t.Fatal("expected internal __elitea_* key in tool_output to fail")
		}
	})

	t.Run("merge rejects status flip on replay", func(t *testing.T) {
		completed := validCodeResultCall("completed")
		failed := validCodeResultCall("failed")
		if _, err := mergeCurrentAgentCodeResult(completed.entry, failed.entry); err == nil {
			t.Fatal("expected status flip on replay to fail")
		}
		if merged, err := mergeCurrentAgentCodeResult(completed.entry, completed.entry); err != nil || merged == nil {
			t.Fatalf("idempotent replay failed: %v", err)
		}
		encoded, _ := json.Marshal(completed.entry["metadata"])
		if len(encoded) > currentAgentCodeResultMaxBytes {
			t.Fatalf("expected valid metadata <= 2048B, got %d", len(encoded))
		}
	})

	t.Run("shared cross-language secret vectors rejected in tool_output", func(t *testing.T) {
		vectors := []struct {
			name string
			val  string
		}{
			{"uncred_pg", `{"note":"postgres://db.internal:5432/app"}`},
			{"uncred_mongo", `{"note":"mongodb+srv://cluster.internal/prod"}`},
			{"cred_uri", `{"note":"https://alice:hunter2@db.internal/prod"}`},
			{"sk_short", `{"note":"sk-short123"}`},
			{"ghp", `{"note":"ghp_1234567890"}`},
			{"ghs", `{"note":"ghs_1234567890"}`},
			{"github_pat", `{"note":"github_pat_0123456789"}`},
			{"glpat", `{"note":"glpat-abcd1234"}`},
			{"xoxb", `{"note":"xoxb-1234-abcd"}`},
			{"aiza", `{"note":"AIza0123456789abcdefghij"}`},
			{"akia", `{"note":"AKIAIOSFODNN7EXAMPLE"}`},
			{"asia", `{"note":"ASIAIOSFODNN7EXAMPLE"}`},
			{"elnat", `{"note":"elnat_01234567"}`},
			{"elitea_pat", `{"note":"elitea_pat_42_q3Vt0bJx8yK2pZ5cR7nL1wE9sF4hD6gA0mT3vU8iO2k"}`},
			{"jwt", `{"note":"eyJhbGciOiJub25lIn0.eyJzdWIiOiIxMjM0In0.sig1"}`},
			{"kv_pwd", `{"note":"password=hunter2"}`},
			{"kv_tok", `{"note":"token=abc123"}`},
			{"kv_sec", `{"note":"secret=mysecret"}`},
			{"kv_api", `{"note":"api_key=val123"}`},
			{"kv_auth", `{"note":"authorization: bearer tok1234"}`},
			{"pem_header", `{"note":"-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAK"}`},
		}
		for _, tc := range vectors {
			call := validCodeResultCall("completed")
			call.entry["tool_output"] = tc.val
			if err := validateCurrentAgentCodeResultDelta(currentAgentTraceDelta{toolCalls: []currentAgentToolCall{call}}, codeResultFrame()); err == nil {
				t.Fatalf("expected secret vector %s to be refused", tc.name)
			}
		}
		// Redacted placeholder remains allowed.
		okCall := validCodeResultCall("completed")
		okCall.entry["tool_output"] = `{"api_key":"[REDACTED]","token":"[REDACTED]"}`
		if err := validateCurrentAgentCodeResultDelta(currentAgentTraceDelta{toolCalls: []currentAgentToolCall{okCall}}, codeResultFrame()); err != nil {
			t.Fatalf("expected [REDACTED] values to be allowed, got: %v", err)
		}
	})
}
