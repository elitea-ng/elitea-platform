package repos

// The tool calls of a run check transcript (#3696).
//
// The check reads only the transcript, and a claim of the agent's that the
// transcript does not show is not_met. A tool that writes something (a skill,
// a file, a ticket) often answers with a name and a link only, so the output
// alone does not show what was written. Each call therefore carries its
// arguments too: the platform's record of what the agent asked the tool to
// do.
//
// The arguments go to a model, so they are redacted and bounded first:
//
//   - a value under a secret-named key (credentialshape.IsSecretKey: token,
//     password, api_key, ...) is replaced whole, whatever it holds;
//   - a string that looks like a credential in plaintext
//     (credentialshape.CredentialValue: the platform secret rules and the
//     common credential prefixes) is replaced whole. It is judged on the head
//     the query reads (transcriptArgReadRunes), which is longer than what is
//     shown, so a value cut at the shown bound is judged before it is cut;
//   - the query reads at most transcriptArgKeys top-level keys and the first
//     transcriptArgReadRunes characters of each string; a non-string value
//     longer than that is omitted;
//   - a string that holds JSON (an object or an array, as a tool that takes
//     its arguments as one encoded string sends them) is parsed and
//     redacted as JSON, so its secret-named keys are found too;
//   - numbers keep their literal form (a 19-digit id is not rounded);
//   - here each string is cut to transcriptArgRunes characters, nesting past
//     transcriptArgDepth and arrays past transcriptArgItems are cut, and the
//     encoded arguments of one call are cut to transcriptArgsBytes.
//
// The output is the tool's answer, which can echo what it saved (the Skills
// Builder echoes the description and the head of the instructions). Each
// word of it that looks like a credential is replaced, so a value the
// arguments redact does not come back through the output.

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
)

const (
	// transcriptArgReadRunes bounds each string argument the query reads,
	// and a non-string argument's encoded size.
	transcriptArgReadRunes = 2000
	// transcriptArgKeys bounds the top-level argument keys the query reads.
	transcriptArgKeys = 32
	// transcriptArgOmitted stands in for an argument that is too large.
	transcriptArgOmitted = "[omitted: too large]"
	// transcriptArgRunes bounds each string argument shown.
	transcriptArgRunes = 500
	// transcriptArgDepth bounds the nesting shown.
	transcriptArgDepth = 4
	// transcriptArgItems bounds the array items shown.
	transcriptArgItems = 10
	// transcriptArgsBytes bounds one call's encoded arguments.
	transcriptArgsBytes = 1500
	// transcriptSecret stands in for a redacted value.
	transcriptSecret = "[redacted]"
	// transcriptGroupToolsBytes bounds the tool calls of one answer.
	transcriptGroupToolsBytes = 8 << 10
	// transcriptRootReserve is the room kept for the root question.
	transcriptRootReserve = 2 << 10
	// transcriptTokenMin is the shortest output word judged as a credential.
	transcriptTokenMin = 12
)

type transcriptToolStep struct {
	Name   string          `json:"name"`
	Args   json.RawMessage `json:"args"`
	Output string          `json:"output"`
}

// transcriptTools renders the query's jsonb array of tool calls, one call
// per line group: `[tool NAME] arguments: {...}` and the output.
func transcriptTools(raw []byte) string {
	var steps []transcriptToolStep
	if len(raw) == 0 || json.Unmarshal(raw, &steps) != nil {
		return ""
	}
	lines := make([]string, 0, len(steps))
	for _, step := range steps {
		var b strings.Builder
		b.WriteString("[tool ")
		b.WriteString(step.Name)
		b.WriteString("]")
		if args := transcriptArgs(step.Args); args != "" {
			b.WriteString(" arguments: ")
			b.WriteString(args)
		}
		if output := redactTranscriptOutput(strings.TrimSpace(step.Output)); output != "" {
			b.WriteString("\n")
			b.WriteString(output)
		}
		lines = append(lines, b.String())
	}
	return strings.Join(lines, "\n")
}

// transcriptArgs is one call's arguments, redacted and bounded, as JSON.
func transcriptArgs(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	value, ok := decodeTranscriptJSON(raw)
	if !ok {
		return ""
	}
	if object, ok := value.(map[string]any); ok && len(object) == 0 {
		return ""
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(redactTranscriptArg("", value, 0)) != nil {
		return ""
	}
	return cutUTF8(strings.TrimSpace(out.String()), transcriptArgsBytes)
}

func redactTranscriptArg(key string, value any, depth int) any {
	if value == nil {
		return nil
	}
	if key != "" && credentialshape.IsSecretKey(key) {
		return transcriptSecret
	}
	switch typed := value.(type) {
	case string:
		if parsed, ok := embeddedJSON(typed); ok {
			return redactTranscriptArg(key, parsed, depth)
		}
		if credentialshape.CredentialValue(typed) {
			return transcriptSecret
		}
		return cutRunes(typed, transcriptArgRunes)
	case map[string]any:
		if depth >= transcriptArgDepth {
			return "{...}"
		}
		out := make(map[string]any, len(typed))
		for k, v := range typed {
			out[k] = redactTranscriptArg(k, v, depth+1)
		}
		return out
	case []any:
		if depth >= transcriptArgDepth {
			return "[...]"
		}
		items := typed
		if len(items) > transcriptArgItems {
			items = items[:transcriptArgItems]
		}
		out := make([]any, 0, len(items)+1)
		for _, item := range items {
			out = append(out, redactTranscriptArg(key, item, depth+1))
		}
		if len(typed) > len(items) {
			out = append(out, "...")
		}
		return out
	default:
		return typed
	}
}

// cutRunes keeps the first limit characters of text, marking a cut.
func cutRunes(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	return string(runes[:limit]) + "..."
}

// cutUTF8 keeps at most limit bytes of text on a rune boundary, marking a
// cut.
func cutUTF8(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := text[:limit]
	for !utf8.ValidString(cut) && cut != "" {
		cut = cut[:len(cut)-1]
	}
	return cut + "..."
}

// decodeTranscriptJSON decodes raw keeping each number's literal form.
func decodeTranscriptJSON(raw []byte) (any, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil || decoder.More() {
		return nil, false
	}
	return value, true
}

// embeddedJSON is text parsed as JSON when it holds an object or an array.
func embeddedJSON(text string) (any, bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, false
	}
	value, ok := decodeTranscriptJSON([]byte(trimmed))
	if !ok {
		return nil, false
	}
	switch value.(type) {
	case map[string]any, []any:
		return value, true
	}
	return nil, false
}

// redactTranscriptOutput replaces each word of a tool output that looks like
// a credential (credentialshape.CredentialValue), keeping the rest.
func redactTranscriptOutput(output string) string {
	if output == "" {
		return output
	}
	for _, word := range strings.Fields(output) {
		core := strings.Trim(word, "\"'`.,;:()[]{}<>")
		if len(core) < transcriptTokenMin || !credentialshape.CredentialValue(core) {
			continue
		}
		output = strings.Replace(output, core, transcriptSecret, 1)
	}
	return output
}

// keepEndUTF8 keeps at most limit bytes of the end of text on a rune
// boundary, marking a cut.
func keepEndUTF8(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := text[len(text)-limit+3:]
	for !utf8.ValidString(cut) && cut != "" {
		cut = cut[1:]
	}
	return "..." + cut
}
