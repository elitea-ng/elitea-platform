package internaltoolgrpc

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/run"
)

// providerTerminal reads one invocation poll: the result when the invocation
// ended, done=false while it runs.
//
// The status vocabulary is the SPI's (conformance/provider/spi/contract.json)
// as providerhost/run and the web app read it. Unlike run.TerminalOf, an empty
// `Completed` result can end the call: a tool that found nothing answered, and
// polling it for ever would never end. The caller polls it a few more times
// first (providerEmptyGrace). A status this build does not know is not
// terminal.
func providerTerminal(body []byte) (*runtimev1.ProviderToolResultV1, bool) {
	var poll struct {
		Status  string `json:"status"`
		Result  string `json:"result"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &poll); err != nil {
		return nil, false
	}
	switch poll.Status {
	case "Completed":
		text, truncated := boundedResult(answerForModel(poll.Result))
		return &runtimev1.ProviderToolResultV1{Ok: true, Result: text, Truncated: truncated}, true
	case "Error", "Stopped":
		message := poll.Result
		if strings.TrimSpace(message) == "" {
			message = poll.Message
		}
		if strings.TrimSpace(message) == "" {
			message = "The provider ended the request without a result."
		}
		text, truncated := boundedResult(message)
		return &runtimev1.ProviderToolResultV1{Ok: false, Result: text, Truncated: truncated}, true
	default:
		return nil, false
	}
}

// answerForModel is the text a model reads. A JSON object result is kept
// whole: an Inventory `investigate` answer carries its citations beside the
// answer, and a search tool answers a structured list, both of which the
// browser's answer reading (run.AnswerText) would cut down to one field. The
// platform's message array and a bare string read as the browser reads them.
func answerForModel(result string) string {
	trimmed := strings.TrimSpace(result)
	if strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed)) {
		return trimmed
	}
	return run.AnswerText(result)
}

// boundedResult cuts text to maxProviderResultBytes on a rune boundary.
func boundedResult(text string) (string, bool) {
	if len(text) <= maxProviderResultBytes {
		return text, false
	}
	cut := maxProviderResultBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut], true
}
