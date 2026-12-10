package repos

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
)

const (
	currentAgentCodeResultKey       = "code_result_v1"
	currentAgentCodeResultMaxBytes  = 2048
	currentAgentCodeOutputMaxBytes  = 20 * 1024
	currentAgentCodeMaxOutputKeys   = 64
	currentAgentCodeMaxDurationMs   = 86_400_000
	currentAgentCodeMaxJSONDepth    = 32
	currentAgentCodeMaxJSONNodes    = 2048
	currentAgentCodeErrorMaxMessage = 256
)

var (
	codeResultSafeCodePattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	codeResultExtraSecretRe    = regexp.MustCompile(`(?i)\b(?:elitea_pat_[0-9]+_[A-Za-z0-9_-]{43}|glpat-[A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9]{10,}|github_pat_[A-Za-z0-9_]{10,}|xox[abprs]-[A-Za-z0-9-]{4,}|sk-[A-Za-z0-9_-]{8,}|AIza[0-9A-Za-z_-]{20,}|(?:AKIA|ASIA)[0-9A-Z]{16}|eln(?:at|rt|ac)_[A-Za-z0-9_-]{8,}|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,})\b`)
	codeResultPEMHeaderRe      = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	codeResultCredentialedURI  = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^/\s:@]+:[^/\s@]+@`)
	codeResultKVAssignSecretRe = regexp.MustCompile(`(?i)\b(?:password|passwd|pwd|secret|api[_-]?key|apikey|token|access[_-]?token|refresh[_-]?token|client[_-]?secret|private[_-]?key)\b\s*=\s*(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,;}\]]+)`)
	codeResultAuthBearerHeader = regexp.MustCompile(`(?i)\bauthorization\b\s*:\s*(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{4,}`)
	codeResultLeafKVSecretRe   = regexp.MustCompile(`(?i)\b(?:password|passwd|pwd|secret|api[_-]?key|apikey|token|access[_-]?token|refresh[_-]?token|client[_-]?secret|private[_-]?key)\b\s*[:=]\s*(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,;}\]]+)`)
)

type currentAgentCodePhaseTimings struct {
	Preparation *uint64 `json:"preparation,omitempty"`
	Hydration   *uint64 `json:"hydration,omitempty"`
	Execution   *uint64 `json:"execution,omitempty"`
}

type currentAgentCodePhaseError struct {
	Phase   string `json:"phase"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type currentAgentCodeResult struct {
	Revision        int                          `json:"revision"`
	ExecutionID     string                       `json:"execution_id"`
	Generation      string                       `json:"generation"`
	ActivationID    string                       `json:"activation_id"`
	NodeID          string                       `json:"node_id"`
	Language        string                       `json:"language"`
	Status          string                       `json:"status"`
	PhaseTimingsMs  currentAgentCodePhaseTimings `json:"phase_timings_ms"`
	PhaseError      *currentAgentCodePhaseError  `json:"phase_error,omitempty"`
	OutputKeys      []string                     `json:"output_keys"`
	OutputTruncated bool                         `json:"output_truncated"`
}

func decodeCurrentAgentCodeResult(raw any) (currentAgentCodeResult, error) {
	invalid := errors.New("invalid Code result trace metadata")
	encoded, err := json.Marshal(raw)
	if err != nil || len(encoded) > currentAgentCodeResultMaxBytes {
		return currentAgentCodeResult{}, invalid
	}
	var proof currentAgentCodeResult
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&proof); err != nil {
		return currentAgentCodeResult{}, invalid
	}
	if token, err := decoder.Token(); !errors.Is(err, io.EOF) || token != nil {
		return currentAgentCodeResult{}, invalid
	}
	if err := validateCurrentAgentCodeResultFields(&proof); err != nil {
		return currentAgentCodeResult{}, invalid
	}
	return proof, nil
}

func validateCurrentAgentCodeResultFields(proof *currentAgentCodeResult) error {
	invalid := errors.New("invalid Code result trace fields")
	if proof.Revision != 1 ||
		!codeTraceIdentity(proof.ExecutionID, 256) ||
		!codeTraceDecimal(proof.Generation, true) ||
		!codeTraceNodeID(proof.NodeID) ||
		len(proof.ActivationID) != 64 ||
		strings.Trim(proof.ActivationID, "0123456789abcdef") != "" ||
		!isValidCodeTraceLanguage(proof.Language) ||
		(proof.Status != "completed" && proof.Status != "failed") {
		return invalid
	}
	for _, timing := range []*uint64{
		proof.PhaseTimingsMs.Preparation,
		proof.PhaseTimingsMs.Hydration,
		proof.PhaseTimingsMs.Execution,
	} {
		if timing != nil && *timing > currentAgentCodeMaxDurationMs {
			return invalid
		}
	}
	if proof.Status == "completed" && proof.PhaseError != nil {
		return invalid
	}
	if proof.PhaseError != nil {
		if !isValidCodeTracePhase(proof.PhaseError.Phase) ||
			!codeResultSafeCodePattern.MatchString(proof.PhaseError.Code) ||
			!codeTraceIdentity(proof.PhaseError.Message, currentAgentCodeErrorMaxMessage) ||
			containsRawCodeSecret(proof.PhaseError.Message) {
			return invalid
		}
	}
	if proof.OutputKeys == nil || len(proof.OutputKeys) > currentAgentCodeMaxOutputKeys {
		return invalid
	}
	for _, key := range proof.OutputKeys {
		if !codeTraceIdentity(key, 128) || isOmittedPipelineStateKey(key) {
			return invalid
		}
	}
	return nil
}

func isValidCodeTraceLanguage(language string) bool {
	return language == "python" || language == "javascript" || language == "typescript" || language == "rust"
}

func isValidCodeTracePhase(phase string) bool {
	return phase == "preparation" || phase == "hydration" || phase == "execution"
}

func isOmittedPipelineStateKey(key string) bool {
	return strings.HasPrefix(key, "__elitea_") || key == "messages" || key == "chat_history"
}

func (proof currentAgentCodeResult) runID() string {
	hash := sha256.New()
	_, _ = hash.Write([]byte("elitea.graph.code.result.v1\x00"))
	for _, field := range []string{proof.ExecutionID, proof.Generation, proof.ActivationID} {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(field)))
		_, _ = hash.Write(size[:])
		_, _ = hash.Write([]byte(field))
	}
	return "code-result-" + hex.EncodeToString(hash.Sum(nil))
}

func currentAgentCodeResultProof(entry map[string]any) (currentAgentCodeResult, bool, error) {
	metadata := currentAgentMap(entry, "metadata")
	raw, present := metadata[currentAgentCodeResultKey]
	toolMetadata := currentAgentMap(currentAgentMap(entry, "tool_meta"), "metadata")
	alternate, otherPresent := toolMetadata[currentAgentCodeResultKey]
	if !present && !otherPresent {
		return currentAgentCodeResult{}, false, nil
	}
	if !present || !otherPresent {
		return currentAgentCodeResult{}, true, errors.New("conflicting Code result trace metadata")
	}
	proof, err := decodeCurrentAgentCodeResult(raw)
	other, otherErr := decodeCurrentAgentCodeResult(alternate)
	if err != nil || otherErr != nil || !reflect.DeepEqual(proof, other) {
		return currentAgentCodeResult{}, true, errors.New("conflicting Code result trace metadata")
	}
	for _, values := range []map[string]any{metadata, toolMetadata} {
		encoded, marshalErr := json.Marshal(values)
		if marshalErr != nil || len(encoded) > currentAgentCodeResultMaxBytes {
			return currentAgentCodeResult{}, true, errors.New("code result metadata exceeds 2048 bytes")
		}
		if values["langgraph_node"] != proof.NodeID || values["original_name"] != proof.NodeID ||
			values["node_type"] != "code" || values["language"] != proof.Language {
			return currentAgentCodeResult{}, true, errors.New("conflicting Code result node metadata")
		}
	}
	return proof, true, nil
}

func validateCurrentAgentCodeResultDelta(delta currentAgentTraceDelta, frame outputapp.NodeEventFrame) error {
	for _, call := range delta.toolCalls {
		proof, present, err := currentAgentCodeResultProof(call.entry)
		if err != nil {
			return err
		}
		if !present {
			continue
		}
		if proof.ExecutionID != frame.Fence.ExecutionID || proof.Generation != strconv.FormatUint(frame.Fence.Generation, 10) {
			return errors.New("code result trace conflicts with signed execution identity")
		}
		if err := validateCurrentAgentCodeResultEntry(call.key, call.entry, proof); err != nil {
			return err
		}
	}
	return nil
}

func validateCurrentAgentCodeResultEntry(key string, entry map[string]any, proof currentAgentCodeResult) error {
	invalid := errors.New("invalid Code result trace entry")
	if key != proof.runID() || entry["run_id"] != key || entry["tool_run_id"] != key ||
		entry["tool_name"] != proof.NodeID+" / result" {
		return invalid
	}
	if inputs, ok := entry["tool_inputs"].(map[string]any); !ok || len(inputs) != 0 {
		return invalid
	}
	started := parseCurrentAgentTime(entry["timestamp_start"])
	finished := parseCurrentAgentTime(entry["timestamp_finish"])
	if started == nil || finished == nil || finished.Before(*started) {
		return invalid
	}
	toolOutput, ok := entry["tool_output"].(string)
	if !ok || !validateBoundedSafeTraceOutput(toolOutput, currentAgentCodeOutputMaxBytes) {
		return invalid
	}
	if proof.Status == "completed" {
		if currentAgentTruthy(entry["error"]) || entry["finish_reason"] != "stop" {
			return invalid
		}
	} else {
		errText, ok := entry["error"].(string)
		if !ok || !codeTraceIdentity(errText, currentAgentCodeErrorMaxMessage) ||
			containsRawCodeSecret(errText) || entry["finish_reason"] != "error" {
			return invalid
		}
	}
	return nil
}

func mergeCurrentAgentCodeResult(previous, incoming map[string]any) (map[string]any, error) {
	old, oldPresent, err := currentAgentCodeResultProof(previous)
	if err != nil {
		return nil, err
	}
	next, nextPresent, err := currentAgentCodeResultProof(incoming)
	if err != nil {
		return nil, err
	}
	if !oldPresent && !nextPresent {
		return incoming, nil
	}
	if !nextPresent {
		return nil, errors.New("code result trace cannot change kind")
	}
	if !oldPresent {
		if previous != nil {
			return nil, errors.New("code result trace cannot replace another trace")
		}
		return incoming, nil
	}
	if old.ExecutionID != next.ExecutionID || old.Generation != next.Generation ||
		old.ActivationID != next.ActivationID || old.NodeID != next.NodeID ||
		old.Language != next.Language || old.Status != next.Status {
		return nil, errors.New("code result replay identity conflicts")
	}
	return previous, nil
}

func normalizedCurrentAgentCodeResult(raw any) (any, bool) {
	proof, err := decodeCurrentAgentCodeResult(raw)
	if err != nil {
		return nil, false
	}
	encoded, _ := json.Marshal(proof)
	normalized, err := decodeCurrentAgentJSONValue(encoded)
	return normalized, err == nil
}

func containsRawCodeSecret(text string) bool {
	return codeResultPEMHeaderRe.MatchString(text) ||
		toolErrorPEMPattern.MatchString(text) ||
		toolErrorDSNPattern.MatchString(text) ||
		codeResultCredentialedURI.MatchString(text) ||
		toolErrorBearerPattern.MatchString(text) ||
		toolErrorTokenPrefixPattern.MatchString(text) ||
		codeResultExtraSecretRe.MatchString(text) ||
		codeResultKVAssignSecretRe.MatchString(text) ||
		codeResultAuthBearerHeader.MatchString(text)
}

func containsLeafCodeSecret(text string) bool {
	if text == "[REDACTED]" || text == "...[truncated]" {
		return false
	}
	return containsRawCodeSecret(text) || codeResultLeafKVSecretRe.MatchString(text)
}

func validateBoundedSafeTraceOutput(raw string, maxBytes int) bool {
	if len(raw) > maxBytes || !utf8.ValidString(raw) || strings.ContainsRune(raw, '\x00') {
		return false
	}
	if containsRawCodeSecret(raw) {
		return false
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return true
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		decoder := json.NewDecoder(strings.NewReader(trimmed))
		decoder.UseNumber()
		var parsed any
		if err := decoder.Decode(&parsed); err != nil {
			return false
		}
		if token, err := decoder.Token(); !errors.Is(err, io.EOF) || token != nil {
			return false
		}
		nodesLeft := currentAgentCodeMaxJSONNodes
		if !checkTraceOutputStructure(parsed, 0, &nodesLeft) {
			return false
		}
	}
	return true
}

func checkTraceOutputStructure(value any, depth int, nodesLeft *int) bool {
	if *nodesLeft <= 0 || depth > currentAgentCodeMaxJSONDepth {
		return false
	}
	*nodesLeft--
	switch typed := value.(type) {
	case map[string]any:
		if len(typed) > *nodesLeft {
			return false
		}
		for k, v := range typed {
			if isOmittedPipelineStateKey(k) {
				return false
			}
			if !checkTraceOutputStructure(v, depth+1, nodesLeft) {
				return false
			}
		}
	case []any:
		if len(typed) > *nodesLeft {
			return false
		}
		for _, item := range typed {
			if !checkTraceOutputStructure(item, depth+1, nodesLeft) {
				return false
			}
		}
	case string:
		if containsLeafCodeSecret(typed) {
			return false
		}
	}
	return true
}
