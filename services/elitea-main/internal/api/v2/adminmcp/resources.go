package adminmcp

// The resources of the endpoint (ADR-0064 decision 2, story M0.7, issue 3817):
// read-only reference that helps the person and grants nothing.
//
//   - the caller's capability document and the current posture are the answers
//     of the tools capabilities and read_access (view posture), run as the same
//     step, by the same code, as a call of the tool: one audit row, the same
//     gates, the same answer. A resource is a second way to ask, never a
//     second path to the data;
//   - the setup guides are a short summary and a link to the page of the
//     deployment's own bundled documentation. Nothing of the documentation is
//     embedded in the binary, and the link is built from the configured public
//     origin: never from the Host header of the request.
//
// A resource holds no platform data beyond what the caller may already read
// through those tools.

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcpwire"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The addresses of the resources.
const (
	ResourceCapabilities = "admin://capabilities"
	ResourcePosture      = "admin://posture"
	ResourceGuideSSO     = "admin://guides/single-sign-on"
	ResourceGuideLLM     = "admin://guides/llm-provider"
	ResourceGuideTeam    = "admin://guides/onboard-team"
)

// DocsPath is where the deployment serves its bundled documentation, under the
// public origin (the web edge relays /docs).
const DocsPath = "/docs/"

// DefaultProductName is the name a text uses when the deployment's brand names
// none.
const DefaultProductName = "Elitea AI"

// postureRoute is the route of the posture view of read_access.
const postureRoute = "/api/v2/console/access/posture"

const (
	mimeJSON     = "application/json"
	mimeMarkdown = "text/markdown"
)

// Guide is one setup guide: a short summary and the page of the bundled
// documentation it points to.
type Guide struct {
	URI   string
	Name  string
	Title string
	// Description is the one sentence of the resource list.
	Description string
	// Page is the path of the guide under DocsPath, with its trailing slash.
	Page string
	// Summary is what the guide covers; {product} is the name of the product
	// of this deployment.
	Summary string
}

// Guides are the setup guides, in the order they are listed. Each page is a
// playbook of apps/elitea-docs/src/content/docs/how-tos/administration.
var Guides = []Guide{
	{
		URI: ResourceGuideSSO, Name: "guide_single_sign_on", Title: "Guide: set up single sign-on",
		Description: "A summary of how to connect an identity provider, and the page of the documentation that has the steps.",
		Page:        "how-tos/administration/set-up-single-sign-on/",
		Summary: "Single sign-on lets people sign in to {product} with the account their organization already has. " +
			"You register the identity provider, test a sign-in, and then bind its groups to roles. " +
			"The steps that change who is trusted to sign people in, and the steps that give out administrator roles, " +
			"are made in the console by an administrator.",
	},
	{
		URI: ResourceGuideLLM, Name: "guide_llm_provider", Title: "Guide: add an LLM provider",
		Description: "A summary of how to add a model provider, and the page of the documentation that has the steps.",
		Page:        "how-tos/administration/add-an-llm-provider/",
		Summary: "A provider is the endpoint and the credential that {product} calls models through. " +
			"You add the provider, give it a credential in a secret slot (a key is never typed into a chat), " +
			"list its models with their prices, and choose a default model. " +
			"A new provider is an outside endpoint, so an administrator confirms it.",
	},
	{
		URI: ResourceGuideTeam, Name: "guide_onboard_team", Title: "Guide: onboard a team",
		Description: "A summary of how to bring a team into a project, and the page of the documentation that has the steps.",
		Page:        "how-tos/administration/onboard-a-team/",
		Summary: "Onboarding a team in {product} creates a project, invites the people, gives each a project role, " +
			"and may set a budget. Invitations and roles give access, so an administrator confirms them.",
	},
}

// link is the address of a page of the bundled documentation on the public
// origin of the deployment. The endpoint answers 404 while no public origin is
// configured (Handler.enabled), so the origin is never empty here.
func link(origin, page string) string {
	return strings.TrimRight(origin, "/") + DocsPath + page
}

// maxProductNameRunes bounds the product name that reaches a model.
const maxProductNameRunes = 64

// productName is the name of the product of this deployment, from the brand. It
// is text that an administrator typed and a model reads, so it is one line of
// at most maxProductNameRunes characters: whitespace runs collapse, control
// characters go.
func (h *Handler) productName(ctx context.Context) string {
	if h.cfg.ProductName != nil {
		var name []rune
		for _, character := range strings.Join(strings.Fields(h.cfg.ProductName(ctx)), " ") {
			if !unicode.IsControl(character) && len(name) < maxProductNameRunes {
				name = append(name, character)
			}
		}
		if trimmed := strings.TrimSpace(string(name)); trimmed != "" {
			return trimmed
		}
	}
	return DefaultProductName
}

func (g Guide) text(origin, product string) string {
	return "# " + strings.TrimPrefix(g.Title, "Guide: ") + "\n\n" +
		strings.ReplaceAll(g.Summary, "{product}", product) + "\n\n" +
		"The steps are in the documentation of this deployment: " + link(origin, g.Page) + "\n"
}

// resource is the definition of one resource, as the list shows it.
type resource struct {
	URI, Name, Title, Description, MimeType string
}

func (r resource) definition() map[string]any {
	return map[string]any{
		"uri": r.URI, "name": r.Name, "title": r.Title, "description": r.Description, "mimeType": r.MimeType,
	}
}

// resourceList is every resource, in the order it is listed.
func resourceList() []resource {
	list := []resource{
		{
			ResourceCapabilities, "capabilities", "Your capabilities",
			"The console capability document of this person: the areas and items they can open, at read or write. " +
				"The same answer as the capabilities tool.",
			mimeJSON,
		},
		{
			ResourcePosture, "posture", "Access posture",
			"The access posture checks and their state. The same answer as the posture view of the read_access tool.",
			mimeJSON,
		},
	}
	for _, guide := range Guides {
		list = append(list, resource{guide.URI, guide.Name, guide.Title, guide.Description, mimeMarkdown})
	}
	return list
}

// resourceTools names the tool a resource is the answer of, and its arguments.
var resourceTools = map[string]struct {
	tool      string
	arguments string
}{
	ResourceCapabilities: {ToolCapabilities, `{}`},
	ResourcePosture:      {"read_access", `{"view":"posture"}`},
}

// resourceOpen reports whether granted scopes open the resource. A guide
// opens to any session that holds a scope; a tool's answer opens exactly when
// the tool's own rule does, and for the posture the rule of its view.
func (h *Handler) resourceOpen(uri string, granted []string) bool {
	if len(granted) == 0 {
		return false
	}
	backing, isTool := resourceTools[uri]
	if !isTool {
		return h.isGuide(uri)
	}
	tool, known := h.cfg.Tools.lookup(backing.tool)
	if !known || !tool.openTo(granted) {
		return false
	}
	if uri != ResourcePosture || h.cfg.Reads == nil {
		return true
	}
	view, listed := h.cfg.Reads.Route(postureRoute)
	if !listed {
		return false
	}
	if view.Personal() && !hasScope(granted, adminaccess.AgentScopePersonalData) {
		return false
	}
	return adminaccess.AgentScopeOpens(granted, view.Permission, adminaccess.ScopeRead)
}

func hasScope(granted []string, scope string) bool {
	for _, held := range granted {
		if held == scope {
			return true
		}
	}
	return false
}

func (h *Handler) isGuide(uri string) bool {
	for _, guide := range Guides {
		if guide.URI == uri {
			return true
		}
	}
	return false
}

// listScopes are the scopes a list shows to the caller: none when the person
// may be offered no tool.
func (h *Handler) listScopes(ctx context.Context, user auth.User) []string {
	if h.cfg.ToolAccess != nil && !h.cfg.ToolAccess(ctx, user) {
		return nil
	}
	return user.CredentialScopes
}

func (h *Handler) listResources(scopes []string) []map[string]any {
	listed := []map[string]any{}
	for _, item := range resourceList() {
		if h.resourceOpen(item.URI, scopes) {
			listed = append(listed, item.definition())
		}
	}
	return listed
}

func resourceUnknown(status int) *rejection {
	return &rejection{status: status, code: mcpwire.CodeInvalidParams, fault: faults.AdminMcpResourceUnknown}
}

func (h *Handler) readResource(w http.ResponseWriter, r *http.Request, user auth.User, c *call) {
	status := http.StatusOK
	if c.version == Version20260728 {
		status = http.StatusBadRequest
	}
	uri := c.params.URI
	var item resource
	for _, candidate := range resourceList() {
		if candidate.URI == uri {
			item = candidate
		}
	}
	// A resource that is not listed for this caller answers as one that does
	// not exist.
	if item.URI == "" || !h.resourceOpen(uri, h.listScopes(r.Context(), user)) {
		writeRejection(w, c.message.ID, resourceUnknown(status))
		return
	}
	text, failed := h.resourceText(r.Context(), user, item)
	var step *StepRequired
	if errors.As(failed, &step) {
		// A tool that waits for the person is answered as tools/call answers it.
		mcpwire.Write(w, http.StatusOK, c.personStep(step.Step))
		return
	}
	if failed != nil {
		h.writeResourceFailure(w, r, c, failed)
		return
	}
	mcpwire.Write(w, http.StatusOK, c.result(map[string]any{
		"contents": []any{map[string]any{"uri": item.URI, "mimeType": item.MimeType, "text": text}},
	}))
}

// resourceText answers the text of a resource.
func (h *Handler) resourceText(ctx context.Context, user auth.User, item resource) (string, error) {
	if backing, isTool := resourceTools[item.URI]; isTool {
		tool, _ := h.cfg.Tools.lookup(backing.tool)
		value, err := tool.Run(ctx, user, json.RawMessage(backing.arguments))
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(value)
		return string(encoded), err
	}
	for _, guide := range Guides {
		if guide.URI == item.URI {
			return guide.text(h.cfg.PublicOrigin, h.productName(ctx)), nil
		}
	}
	return "", errors.New("adminmcp: a resource with no text")
}

// writeResourceFailure answers a failed read of a tool-backed resource: the
// registered code of a refusal, and for any other failure the generic one.
func (h *Handler) writeResourceFailure(w http.ResponseWriter, r *http.Request, c *call, err error) {
	var refused *steprunner.Refused
	if errors.As(err, &refused) && faults.Code(refused.Code).Sentence() != "" {
		rejected := &rejection{
			status: refused.Status, code: mcpwire.CodeInvalidRequest, fault: faults.Code(refused.Code),
			data: map[string]any{"reason": refused.Reason},
		}
		if refused.RequestID != "" {
			rejected.data["request_id"] = refused.RequestID
		}
		if refused.RetryAfter > 0 {
			seconds := int(math.Ceil(refused.RetryAfter.Seconds()))
			rejected.data["retry_after_seconds"] = seconds
			w.Header().Set("Retry-After", strconv.Itoa(seconds))
		}
		writeRejection(w, c.message.ID, rejected)
		return
	}
	code := faults.AdminMcpToolFailed
	logToolFailure(r.Context(), "resources/read", code, err)
	writeRejection(w, c.message.ID, &rejection{status: http.StatusOK, code: mcpwire.CodeInternalError, fault: code})
}
