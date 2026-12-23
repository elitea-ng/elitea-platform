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
}

// personStep answers a step in the one form the caller's version has
// (ADR-0064 decision 1):
//
//   - 2026-07-28: an `input_required` result with a URL elicitation, when the
//     client declared that it can show one; the console link otherwise. NEVER
//     -32042, which that version does not have.
//   - 2025-11-25: the error -32042 that names the page.
//   - 2025-06-18: the console link.
//
// A version this switch does not name gets the console link: the form every
// client can show.
func (c *call) personStep(step PersonStep) mcpwire.Response {
	link := toolResult("Open this page to continue: "+step.URL+"\n"+step.Message, nil, false)
	switch c.version {
	case Version20260728:
		if !declaresURLElicitation(c.capabilities) {
			return c.result(link)
		}
		return c.resultOfType("input_required", map[string]any{
			"inputRequests": map[string]any{
				step.ID: map[string]any{
					"method": "elicitation/create",
					"params": map[string]any{
						"mode": "url", "elicitationId": step.ID, "url": step.URL, "message": step.Message,
					},
				},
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

func declaresURLElicitation(capabilities json.RawMessage) bool {
	var declared struct {
		Elicitation struct {
			URL *struct{} `json:"url"`
		} `json:"elicitation"`
	}
	return json.Unmarshal(capabilities, &declared) == nil && declared.Elicitation.URL != nil
}
