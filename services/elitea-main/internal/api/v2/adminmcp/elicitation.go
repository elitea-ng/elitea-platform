package adminmcp

import (
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcpwire"
)

// PersonStep is a step only the person can take, on a page of Main: an
// approval, a secret, or a sign-in.
type PersonStep struct {
	// ID identifies the step across a retry of the call.
	ID string
	// Message tells the person what the page is for.
	Message string
	// URL is the page: the public origin and a path of Main.
	URL string
	// State is the sealed state of a stateless retry (`2026-07-28` only). It
	// is opaque to the client and must be authenticated by its reader.
	State string
	// Form is the schema of a form the client shows instead of a page
	// (`2026-07-28` only). It never asks for a secret.
	Form map[string]any
	// Link is the structured answer for a client that is given the console link.
	// Empty answers the address and the message as text.
	Link json.RawMessage
}

// personStep answers a step in the one form the caller's version has
// (ADR-0064 decision 1):
//
//   - 2026-07-28: an `input_required` result with a form or a URL elicitation,
//     when the client declared that it can show one; the console link otherwise.
//     NEVER -32042, which that version does not have.
//   - 2025-11-25: the error -32042 that names the page.
//   - 2025-06-18: the console link.
//
// A version this switch does not name gets the console link: the form every
// client can show.
func (c *call) personStep(step PersonStep) mcpwire.Response {
	link := toolResult("Open this page to continue: "+step.URL+"\n"+step.Message, nil, false)
	if len(step.Link) > 0 {
		link = toolResult(string(step.Link), step.Link, false)
	}
	switch c.version {
	case Version20260728:
		var params map[string]any
		switch {
		case step.Form != nil && declaresFormElicitation(c.capabilities):
			params = map[string]any{"mode": "form", "message": step.Message, "requestedSchema": step.Form}
		case step.Form == nil && declaresURLElicitation(c.capabilities):
			params = map[string]any{"mode": "url", "elicitationId": step.ID, "url": step.URL, "message": step.Message}
		default:
			return c.result(link)
		}
		return c.resultOfType("input_required", map[string]any{
			"inputRequests": map[string]any{
				step.ID: map[string]any{"method": "elicitation/create", "params": params},
			},
			"requestState": step.State,
		})
	case Version20251125:
		response := mcpwire.NewError(c.message.ID, codeURLElicitationNeeds, step.Message)
		response.Error.Data = map[string]any{"elicitations": []any{map[string]any{
			"mode": "url", "elicitationId": step.ID, "url": step.URL, "message": step.Message,
		}}}
		return response
	default:
		return c.result(link)
	}
}

// declaredElicitation reads the elicitation modes a client declared. ok is false
// when it declared none.
func declaredElicitation(capabilities json.RawMessage) (modes map[string]json.RawMessage, ok bool) {
	var declared struct {
		Elicitation map[string]json.RawMessage `json:"elicitation"`
	}
	if json.Unmarshal(capabilities, &declared) != nil || declared.Elicitation == nil {
		return nil, false
	}
	return declared.Elicitation, true
}

func declaresURLElicitation(capabilities json.RawMessage) bool {
	modes, _ := declaredElicitation(capabilities)
	return isObject(modes["url"])
}

// declaresFormElicitation: an empty `elicitation` object declares form mode, by
// the specification.
func declaresFormElicitation(capabilities json.RawMessage) bool {
	modes, ok := declaredElicitation(capabilities)
	return ok && (len(modes) == 0 || isObject(modes["form"]))
}

func isObject(raw json.RawMessage) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && object != nil
}
