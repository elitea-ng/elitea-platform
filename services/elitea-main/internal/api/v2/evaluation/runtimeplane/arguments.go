package runtimeplane

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/excerpt/mask"
)

// The masking of a tool call's arguments before a copy is stored with an
// evaluation result (issue 4147).
//
// A tool that needs no approval gets its arguments recorded as the model wrote
// them, and a copy in an evaluation result outlives the run evidence, so the
// copy is masked here whatever the worker did. Nothing in this file is a new
// rule. It applies three existing ones, in this order:
//
//  1. a value under a secret-named key is replaced whole
//     (credentialshape.IsSecretKey, the rule of the run check transcript, and
//     mcp.RedactSecretFields, the rule of the MCP trace);
//  2. a value, or a word of a value, that is a credential in plaintext is
//     replaced (credentialshape.CredentialValue, mcp.RedactSecretFields);
//  3. every other secret and all personal data in the text is replaced by its
//     token (mask.Mask, the rule of the security excerpts).
//
// It fails closed: arguments that are not JSON, or nest too deep, are not kept.

const (
	// maxArgumentDepth bounds the nesting that is read.
	maxArgumentDepth = 16
	// minCredentialWord is the shortest word judged as a credential, as in the
	// run check transcript.
	minCredentialWord = 12
)

// maskArguments is the masked JSON of a tool call's arguments, or "" when there
// is nothing that can be kept safely. The caller truncates the result
// (evaluation.BuildTrajectory), so masking always reads the whole value.
func maskArguments(raw []byte) string {
	value, ok := decodeArguments(raw)
	if !ok || value == nil {
		return ""
	}
	if object, isObject := value.(map[string]any); isObject && len(object) == 0 {
		return ""
	}
	masked, ok := maskNames("", value, 0)
	if !ok {
		return ""
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(maskText(mcp.RedactSecretFields(masked))) != nil {
		return ""
	}
	return strings.TrimSpace(out.String())
}

// maskNames replaces the values of secret-named keys, and reads a string that
// holds JSON as JSON, so the keys inside it are found too.
func maskNames(key string, value any, depth int) (any, bool) {
	if depth > maxArgumentDepth {
		return nil, false
	}
	if value != nil && credentialshape.IsSecretKey(key) {
		return mask.TokenSecret, true
	}
	switch typed := value.(type) {
	case string:
		trimmed := strings.TrimSpace(typed)
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			if parsed, ok := decodeArguments([]byte(trimmed)); ok {
				return maskNames(key, parsed, depth+1)
			}
		}
		return typed, true
	case map[string]any:
		out := make(map[string]any, len(typed))
		for name, nested := range typed {
			masked, ok := maskNames(name, nested, depth+1)
			if !ok {
				return nil, false
			}
			out[name] = masked
		}
		return out, true
	case []any:
		out := make([]any, len(typed))
		for index, nested := range typed {
			masked, ok := maskNames(key, nested, depth+1)
			if !ok {
				return nil, false
			}
			out[index] = masked
		}
		return out, true
	default:
		return typed, true
	}
}

// maskText masks the text of every string, key and number. maskNames bounded
// the depth.
func maskText(value any) any {
	switch typed := value.(type) {
	case string:
		return maskString(typed)
	case json.Number:
		// A card or phone number can be a number too.
		if masked, found := mask.Mask(typed.String()); found {
			return masked
		}
		return typed
	case map[string]any:
		out := make(map[string]any, len(typed))
		for name, nested := range typed {
			out[maskString(name)] = maskText(nested)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, nested := range typed {
			out[index] = maskText(nested)
		}
		return out
	default:
		return typed
	}
}

func maskString(text string) string {
	if credentialshape.CredentialValue(text) {
		// The whole value can be one credential, or a text that quotes one.
		// One word is replaced whole; a text keeps its other words.
		if len(strings.Fields(text)) <= 1 {
			return mask.TokenSecret
		}
	}
	for _, word := range strings.Fields(text) {
		core := strings.Trim(word, "\"'`.,;:()[]{}<>")
		if len(core) >= minCredentialWord && credentialshape.CredentialValue(core) {
			text = strings.ReplaceAll(text, core, mask.TokenSecret)
		}
	}
	masked, _ := mask.Mask(text)
	return masked
}

// decodeArguments decodes one JSON value, keeping each number's literal form.
func decodeArguments(raw []byte) (any, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil || decoder.More() {
		return nil, false
	}
	return value, true
}
