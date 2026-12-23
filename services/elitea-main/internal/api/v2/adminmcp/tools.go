package adminmcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// Annotations are the hints of a tool. Every one is stated, so a client never
// falls back to a default of its own.
type Annotations struct {
	ReadOnly    bool `json:"readOnlyHint"`
	Destructive bool `json:"destructiveHint"`
	Idempotent  bool `json:"idempotentHint"`
	// OpenWorld is always false: an administration tool acts on this
	// deployment only. NewTools refuses true.
	OpenWorld bool `json:"openWorldHint"`
}

// Tool is one administration tool.
type Tool struct {
	Name        string
	Title       string
	Description string
	// InputSchema and OutputSchema are JSON Schema objects. Both are
	// mandatory.
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
	Annotations  *Annotations
	// Scope is the minimum scope: without it the tool is not listed and a
	// call is refused. It is a floor, not the authorization: the tool runs
	// the administration gates of each step (adminaccess.Admit).
	Scope string
	// AnyScope opens the tool to a session that holds any scope, and Scope
	// stays empty. It is for the hand-written reads that every session may
	// make (whoami, capabilities, explain_refusal): each still runs the
	// administration gates, and answers only what the person's own set opens.
	AnyScope bool
	// Opens, when set, decides whether granted scopes list and open the tool,
	// in place of Scope. It is for a grouped read tool, whose views sit in
	// different areas: it opens when any one view is open to the scopes. It
	// needs AnyScope, so a tool never has two floors. Every view is still
	// decided again, by the step runner, when it is called.
	Opens func(granted []string) bool
	// Reaches lists the routes of the administration surface that the tool
	// reads or changes, each as "METHOD pattern", as administration_surface.txt
	// writes them. A route that no tool reaches is listed, with its reason, in
	// admin_mcp_not_exposed.txt (ADR-0064 test 4): the list of reached routes
	// is derived from the tools, never written beside them.
	Reaches []string
	// Writes marks a plan tool (the plan verbs and the write tools): listed only
	// while the deployment's writes are on, and refused by its own step when they
	// are off (ADR-0064 section 9, `writes_enabled`).
	Writes bool
	// Declaration is the declaration of a plan tool: the action-table entries its
	// steps can reach and the confirmation each asks for (tooldecl.go). A tool
	// whose name starts with `plan_` has one, and its Reaches are the
	// declaration's.
	Declaration *WriteDecl
	// Run answers the structured content.
	Run func(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error)
}

// Tools is the catalogue. The zero value is empty.
type Tools struct {
	byName map[string]Tool
	names  []string
}

var toolNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// NewTools builds the catalogue. It refuses a tool that leaves out what a
// client or the scope check relies on.
func NewTools(tools ...Tool) (*Tools, error) {
	catalogue := &Tools{byName: map[string]Tool{}}
	for _, tool := range tools {
		if err := tool.validate(); err != nil {
			return nil, fmt.Errorf("admin MCP tool %q: %w", tool.Name, err)
		}
		if _, duplicate := catalogue.byName[tool.Name]; duplicate {
			return nil, fmt.Errorf("admin MCP tool %q is registered twice", tool.Name)
		}
		catalogue.byName[tool.Name] = tool
		catalogue.names = append(catalogue.names, tool.Name)
	}
	slices.Sort(catalogue.names)
	return catalogue, nil
}

func (t Tool) validate() error {
	switch {
	case !toolNamePattern.MatchString(t.Name):
		return errors.New("the name must be lower snake case")
	case t.Description == "":
		return errors.New("no description")
	case !objectSchema(t.InputSchema):
		return errors.New("the input schema is not an object schema")
	case !objectSchema(t.OutputSchema):
		return errors.New("the output schema is not an object schema")
	case t.Annotations == nil:
		return errors.New("no annotations")
	case t.Annotations.OpenWorld:
		return errors.New("an administration tool is never open world")
	case t.Annotations.ReadOnly && t.Annotations.Destructive:
		return errors.New("a read-only tool cannot be destructive")
	case t.Opens != nil && !t.AnyScope:
		return errors.New("a tool with its own opening rule is open to any scope")
	case t.AnyScope && t.Scope != "":
		return errors.New("a tool open to any scope names no minimum scope")
	case !t.AnyScope && !adminaccess.KnownAgentScope(t.Scope):
		return errors.New("no known minimum scope")
	case t.Run == nil:
		return errors.New("no handler")
	case strings.HasPrefix(t.Name, "plan_") && (t.Declaration == nil || !t.Writes):
		return errors.New("a plan tool is a writes tool with a declaration of the entries it reaches")
	case t.Declaration != nil && (t.Declaration.Tool != t.Name || !t.Writes ||
		!slices.Equal(slices.Sorted(slices.Values(t.Reaches)), t.Declaration.Reaches())):
		return errors.New("the declaration names another tool, or the routes the tool reaches are not its declaration's")
	}
	for _, route := range t.Reaches {
		if method, pattern, ok := strings.Cut(route, " "); !ok || !slices.Contains(routeMethods, method) ||
			!strings.HasPrefix(pattern, "/api/v2/") {
			return fmt.Errorf("the reached route %q is not \"METHOD /api/v2/pattern\"", route)
		}
	}
	return nil
}

var routeMethods = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// Reached answers the routes of the administration surface that a tool of the
// catalogue reaches, each "METHOD pattern", with the names of the tools.
func (t *Tools) Reached() map[string][]string {
	reached := map[string][]string{}
	if t == nil {
		return reached
	}
	for _, name := range t.names {
		for _, route := range t.byName[name].Reaches {
			reached[route] = append(reached[route], name)
		}
	}
	return reached
}

func objectSchema(raw json.RawMessage) bool {
	var schema struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(raw, &schema) == nil && schema.Type == "object"
}

func (t *Tools) lookup(name string) (Tool, bool) {
	if t == nil {
		return Tool{}, false
	}
	tool, ok := t.byName[name]
	return tool, ok
}

// visible lists the definitions the granted scopes open, without the plan
// tools.
func (t *Tools) visible(scopes []string) []map[string]any { return t.listed(scopes, false) }

// listed lists the definitions the granted scopes open, and the plan tools when
// the deployment's writes are on.
func (t *Tools) listed(scopes []string, writes bool) []map[string]any {
	listed := []map[string]any{}
	if t == nil {
		return listed
	}
	for _, name := range t.names {
		if tool := t.byName[name]; tool.openTo(scopes) && (writes || !tool.Writes) {
			listed = append(listed, tool.definition())
		}
	}
	return listed
}

// openTo reports whether granted scopes open the tool.
func (t Tool) openTo(granted []string) bool {
	if t.Opens != nil {
		return t.Opens(granted)
	}
	if t.AnyScope {
		return len(granted) > 0
	}
	return slices.Contains(granted, t.Scope)
}

func (t Tool) definition() map[string]any {
	definition := map[string]any{
		"name": t.Name, "description": t.Description, "inputSchema": t.InputSchema,
		"outputSchema": t.OutputSchema, "annotations": t.Annotations,
	}
	if t.Title != "" {
		definition["title"] = t.Title
	}
	return definition
}

// Version identifies the catalogue: it changes when a definition or a minimum
// scope does. It covers every tool, not the caller's list, and names none.
func (t *Tools) Version() string {
	hash := sha256.New()
	if t != nil {
		for _, name := range t.names {
			tool := t.byName[name]
			encoded, _ := json.Marshal([]any{tool.definition(), tool.Scope, tool.AnyScope})
			hash.Write(append(encoded, '\n'))
		}
	}
	return "catalogue-" + hex.EncodeToString(hash.Sum(nil))[:12]
}
