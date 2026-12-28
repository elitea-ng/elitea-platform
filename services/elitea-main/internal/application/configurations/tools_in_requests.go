package configurations

import "errors"

// tools_in_requests.go — "Tools in requests" of a model (ADR-0073, issue 4812).
//
// The worker sends the model a short index of an agent's tools and reads a
// definition on request, when the definitions are large for the model. The
// person who manages a model knows whether it can work that way, so the choice
// is a field of the model's configuration, like its context window:
//
//   - automatic (the default, and what an absent value means): the worker
//     decides for each request;
//   - send_all: every definition is sent in each request to this model, for
//     every agent that uses it, and "Keep ready" has no effect.
//
// The value is read when a run starts and goes to the worker with the model's
// limits, so a change holds from the next run. It rides on the model
// configuration routes, so the permission, the audit event and the folder rules
// of the neighbouring model settings apply to it unchanged.

// ToolsInRequestsField is the llm_model `data` key.
const ToolsInRequestsField = "tools_in_requests"

// The two values.
const (
	ToolsInRequestsAutomatic = "automatic"
	ToolsInRequestsSendAll   = "send_all"
)

// ErrInvalidToolsInRequests refuses a data.tools_in_requests that is neither
// of the two values.
var ErrInvalidToolsInRequests = errors.New("data.tools_in_requests must be automatic or send_all")

// IsToolsInRequests reports whether value is one of the two accepted values.
func IsToolsInRequests(value string) bool {
	return value == ToolsInRequestsAutomatic || value == ToolsInRequestsSendAll
}

// ValidateLLMModelToolsInRequests checks `data.tools_in_requests` of an
// llm_model row. A missing or null value is Automatic.
func ValidateLLMModelToolsInRequests(data map[string]any) error {
	raw, present := data[ToolsInRequestsField]
	if !present || raw == nil {
		return nil
	}
	value, isString := raw.(string)
	if !isString || !IsToolsInRequests(value) {
		return ErrInvalidToolsInRequests
	}
	return nil
}
