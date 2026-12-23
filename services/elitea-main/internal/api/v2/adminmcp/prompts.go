package adminmcp

// The prompts of the endpoint (ADR-0064 decision 2 and decision 5, "Prompt
// injection", layer 1; story M0.7, issue 3817): setup playbooks the person
// picks. A prompt only frames a conversation.
//
//   - It grants nothing: it holds no token, no scope and no permission, and
//     naming a tool in it does not open the tool.
//   - It holds no platform data. The only values in its text are the product
//     name of the deployment's brand, a link built from the configured public
//     origin and, for the refusal prompt, the request id the person typed, which
//     must be the 32 hex characters of one.
//   - It never asks the model to leave out a confirmation: every one stays
//     with the person (TestNoPromptAsksToSkipAConfirmation).

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcpwire"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The names of the prompts.
const (
	PromptSSO     = "set_up_single_sign_on"
	PromptLLM     = "add_an_llm_provider"
	PromptTeam    = "onboard_a_team"
	PromptRefused = "why_was_this_request_refused"
)

// promptArgument is one argument of a prompt.
type promptArgument struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
}

// prompt is the definition of one prompt.
type prompt struct {
	Name        string
	Title       string
	Description string
	Arguments   []promptArgument
	// Guide is the guide the prompt points to; "" for none.
	Guide string
	// Body is the text of the message; {product} and {guide} are replaced.
	Body string
}

func (p prompt) definition() map[string]any {
	definition := map[string]any{"name": p.Name, "title": p.Title, "description": p.Description}
	if len(p.Arguments) > 0 {
		definition["arguments"] = p.Arguments
	}
	return definition
}

// confirmationsStay closes every prompt. It states the rule in the positive:
// the prompts hold no word that a model could read as leave a step out.
const confirmationsStay = "You act only within what this person's own permissions allow. " +
	"Reading changes nothing. A change is only ever prepared as a plan, and the administrator confirms it " +
	"on a page of this deployment; every confirmation stays with the person, so wait for it and tell them what " +
	"they are being asked to confirm. If a tool that prepares changes is not listed, " +
	"describe each change for the administrator to make in the console."

var prompts = []prompt{
	{
		Name: PromptSSO, Title: "Set up single sign-on",
		Description: "Walks an administrator through connecting an identity provider.",
		Guide:       ResourceGuideSSO,
		Body: "You are helping an administrator of {product} set up single sign-on. " +
			"Start with the whoami and capabilities tools to see what this session may read, then read the current " +
			"identity settings with the read tools that are listed. Ask the administrator for what you need: the kind " +
			"of identity provider, its metadata or discovery address, the claim that carries the e-mail address, and " +
			"the groups to bind to roles. Say which steps are made in the console, such as who is trusted to sign people " +
			"in and which groups hold administrator roles. The setup guide is at {guide}. " + confirmationsStay,
	},
	{
		Name: PromptLLM, Title: "Add an LLM provider",
		Description: "Walks an administrator through adding a model provider.",
		Guide:       ResourceGuideLLM,
		Body: "You are helping an administrator of {product} add an LLM provider. " +
			"Start with the whoami and capabilities tools to see what this session may read. Ask for the provider, its " +
			"endpoint, the models to offer and their prices, and which model should be the default. The provider's key is " +
			"never typed into this conversation: the administrator puts it in the secret slot on the page of this " +
			"deployment. The setup guide is at {guide}. " + confirmationsStay,
	},
	{
		Name: PromptTeam, Title: "Onboard a team",
		Description: "Walks an administrator through bringing a team into a project.",
		Guide:       ResourceGuideTeam,
		Body: "You are helping an administrator of {product} onboard a team. " +
			"Start with the whoami and capabilities tools to see what this session may read. Ask for the project name, " +
			"the people to invite, the project role of each and, if there is one, a budget. Invitations and roles give " +
			"access, so say plainly what each one grants. The setup guide is at {guide}. " + confirmationsStay,
	},
	{
		Name: PromptRefused, Title: "Why was this request refused?",
		Description: "Explains a refused call from its request id.",
		Arguments: []promptArgument{{
			Name: "request_id", Required: false,
			Description: "The request id the refusal answered with: 32 lowercase hexadecimal characters.",
		}},
		Body: "You are helping an administrator of {product} understand a refused request. " +
			"{request} Call the explain_refusal tool with that request id, then explain in plain words the refusal code, " +
			"what would allow the call (the permission, the scope and the roles that hold it) and what the administrator " +
			"can do next. Name roles, never people. " + confirmationsStay,
	},
}

func (h *Handler) listPrompts(scopes []string) []map[string]any {
	listed := []map[string]any{}
	if len(scopes) == 0 {
		return listed
	}
	for _, item := range prompts {
		listed = append(listed, item.definition())
	}
	return listed
}

func promptUnknown(status int) *rejection {
	return &rejection{status: status, code: mcpwire.CodeInvalidParams, fault: faults.AdminMcpPromptUnknown}
}

func (h *Handler) getPrompt(w http.ResponseWriter, r *http.Request, user auth.User, c *call) {
	status := http.StatusOK
	if c.version == Version20260728 {
		status = http.StatusBadRequest
	}
	var chosen *prompt
	for i := range prompts {
		if prompts[i].Name == c.params.Name {
			chosen = &prompts[i]
		}
	}
	if chosen == nil || len(h.listScopes(r.Context(), user)) == 0 {
		writeRejection(w, c.message.ID, promptUnknown(status))
		return
	}
	text, ok := h.promptText(r.Context(), *chosen, c.params.Arguments)
	if !ok {
		writeRejection(w, c.message.ID, promptUnknown(status))
		return
	}
	mcpwire.Write(w, http.StatusOK, c.result(map[string]any{
		"description": chosen.Description,
		"messages": []any{map[string]any{
			"role": "user", "content": map[string]any{"type": "text", "text": text},
		}},
	}))
}

// promptText builds the text of a prompt. ok is false for an argument that the
// prompt does not name or that is not of its form.
func (h *Handler) promptText(ctx context.Context, p prompt, raw json.RawMessage) (string, bool) {
	given := map[string]string{}
	if len(raw) > 0 && string(raw) != "null" && json.Unmarshal(raw, &given) != nil {
		return "", false
	}
	for name := range given {
		if len(p.Arguments) == 0 || name != p.Arguments[0].Name {
			return "", false
		}
	}
	request := "The administrator will tell you the request id."
	if id, present := given["request_id"]; present {
		if !requestIDPattern.MatchString(id) {
			return "", false
		}
		request = "The request id is " + id + "."
	}
	guide := ""
	for _, g := range Guides {
		if g.URI == p.Guide {
			guide = link(h.cfg.PublicOrigin, g.Page)
		}
	}
	replacer := strings.NewReplacer("{product}", h.productName(ctx), "{guide}", guide, "{request}", request)
	return replacer.Replace(p.Body), true
}
