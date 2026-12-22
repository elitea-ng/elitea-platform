// Package reads is the grouped read catalogue of the administration MCP
// endpoint (ADR-0064 decision 3, "Read tools"; decision 7; story M0.6, issue
// 3815).
//
// admin_mcp_reads.yaml is the one committed list of the reads an agent may
// make. A tool is a group of views. A view is ONE GET route of the v2
// contract, with:
//
//   - the registry permission its gate asks for, and the console area;
//   - an explicit decision on personal data (there is no default);
//   - the arguments a caller may send, each one named, typed and bounded;
//   - how the route pages.
//
// The catalogue is closed. A route that the file does not list cannot be
// reached: the dispatcher of the router asks the catalogue for the route and
// refuses the rest. A file that breaks a rule does not load, so a build that
// holds it fails (Load, and the tests of this package).
//
// The output schema of a view is GENERATED from the 200 response of the
// operation in v2.yaml (schema.go) into admin_mcp_reads_schemas.json. The
// generator is deterministic, and a test fails when the committed file is not
// what the contract gives now. The schema is also the allow-list of the
// projection (project.go): a field that the schema does not name is never
// returned, whatever the handler wrote.
package reads

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

//go:embed admin_mcp_reads.yaml
var catalogueFile []byte

//go:embed admin_mcp_reads_schemas.json
var schemasFile []byte

// The budget of the catalogue (ADR-0064 decision 3, test 7).
const (
	MaxTools      = 30
	MaxToolTokens = 12000
)

// The bounds of an answer. They are constants of the binary: a view cannot
// ask for more.
const (
	// DefaultLimit is the page size of a view that does not name one.
	DefaultLimit = 25
	// MaxViewItems is the most items one array of an answer holds.
	MaxViewItems = 200
	// MaxAnswerBytes is the size of the encoded data of an answer.
	MaxAnswerBytes = 32 * 1024
	// MaxStringRunes is the length of any string of an answer.
	MaxStringRunes = 400
	// MaxDepth is the deepest nesting of an answer.
	MaxDepth = 6
)

// Include names a kind of personal field a caller asks for.
const (
	IncludeEmail = "email"
	IncludeIP    = "ip"
)

// ArgumentKind is the type of a view argument.
type ArgumentKind string

// The argument types.
const (
	ArgString  ArgumentKind = "string"
	ArgInteger ArgumentKind = "integer"
	ArgBoolean ArgumentKind = "boolean"
)

// Argument is one argument of a view. It becomes a path parameter or a query
// parameter of the route, and nothing else: a view never forwards a value the
// catalogue does not name.
type Argument struct {
	Name     string       `yaml:"name"`
	In       string       `yaml:"in"` // path or query
	As       string       `yaml:"as"` // the route's own parameter name; Name when empty
	Type     ArgumentKind `yaml:"type"`
	Required bool         `yaml:"required"`
	// MaxLength bounds a string; 64 when absent.
	MaxLength int `yaml:"max_length"`
	// Pattern is the form of a string; the default allows letters, digits and
	// the separators of an identifier or a name.
	Pattern string `yaml:"pattern"`
	// Summary is one short sentence for the tool's input schema.
	Summary string `yaml:"summary"`
}

// Paging says how a route pages.
type Paging struct {
	// Style is offset, cursor or none.
	Style string `yaml:"style"`
	// Limit, Offset and Cursor are the route's own query parameter names.
	Limit  string `yaml:"limit"`
	Offset string `yaml:"offset"`
	Cursor string `yaml:"cursor"`
	// Max is the largest page the route takes.
	Max int `yaml:"max"`
	// Items names the array of the answer that holds the page, Total the
	// number of all rows, Next the cursor of the next page.
	Items string `yaml:"items"`
	Total string `yaml:"total"`
	Next  string `yaml:"next"`
}

// The paging styles.
const (
	PagingNone   = "none"
	PagingOffset = "offset"
	PagingCursor = "cursor"
)

// View is one reviewed GET.
type View struct {
	Name    string `yaml:"name"`
	Summary string `yaml:"summary"`
	// Route is the pattern of the route as the administration surface lists
	// it, with its /api/v2 prefix.
	Route string `yaml:"route"`
	// Operation is the operationId in v2.yaml whose 200 response is the
	// view's output.
	Operation string `yaml:"operation"`
	// Permission is the registry permission the route's gate asks for: the
	// narrow name where the gate accepts a narrow and a legacy name.
	Permission string `yaml:"permission"`
	// PersonalData is the decision of ADR-0064 decision 7. It is a pointer so
	// that a view that leaves it out is refused, not read as false.
	PersonalData *bool `yaml:"personal_data"`
	// Path fixes the path parameters that the caller does not choose, as
	// `mode` of a route that has one administration mode.
	Path      map[string]string `yaml:"path"`
	Arguments []Argument        `yaml:"arguments"`
	Paging    Paging            `yaml:"paging"`
	// Omit lists property names that the output schema drops wherever they
	// appear: a field that the vault classes as a secret.
	Omit []string `yaml:"omit"`

	// Tool and Area are set from the tool that holds the view.
	Tool string           `yaml:"-"`
	Area adminaccess.Area `yaml:"-"`
	// Schema is the generated output schema (schemas file).
	Schema json.RawMessage `yaml:"-"`
	node   *node
}

// Personal reports the personal data decision of the view.
func (v View) Personal() bool { return v.PersonalData != nil && *v.PersonalData }

// Key is the stable name of a view across tools.
func (v View) Key() string { return v.Tool + "/" + v.Name }

// Tool is one grouped read tool: a console item's views.
type Tool struct {
	Name    string `yaml:"name"`
	Area    string `yaml:"area"`
	Title   string `yaml:"title"`
	Summary string `yaml:"summary"`
	Views   []View `yaml:"views"`
}

// Catalogue is the loaded and checked list of reads.
type Catalogue struct {
	Tools []Tool

	routes map[string]*View
}

type file struct {
	Version int    `yaml:"version"`
	Tools   []Tool `yaml:"tools"`
}

// Load reads the committed catalogue and its generated schemas, and checks
// every rule. It answers an error that lists every broken rule.
func Load() (*Catalogue, error) { return parse(catalogueFile, schemasFile, true) }

// parse reads the catalogue. The generator reads it before the schemas exist,
// with needSchemas false.
func parse(source, schemas []byte, needSchemas bool) (*Catalogue, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(source))
	decoder.KnownFields(true)
	var f file
	if err := decoder.Decode(&f); err != nil {
		return nil, fmt.Errorf("admin_mcp_reads.yaml: %w", err)
	}
	var generated struct {
		Views map[string]struct {
			Operation string          `json:"operation"`
			Schema    json.RawMessage `json:"schema"`
		} `json:"views"`
	}
	if needSchemas {
		if err := json.Unmarshal(schemas, &generated); err != nil {
			return nil, fmt.Errorf("admin_mcp_reads_schemas.json: %w", err)
		}
	}
	catalogue := &Catalogue{Tools: f.Tools, routes: map[string]*View{}}
	var problems []string
	if f.Version != 1 {
		problems = append(problems, fmt.Sprintf("version %d is not 1", f.Version))
	}
	if len(f.Tools) == 0 || len(f.Tools) > MaxTools {
		problems = append(problems, fmt.Sprintf("%d tools: the catalogue holds 1 to %d", len(f.Tools), MaxTools))
	}
	seenTools := map[string]bool{}
	for i := range catalogue.Tools {
		tool := &catalogue.Tools[i]
		problems = append(problems, tool.check(seenTools)...)
		for j := range tool.Views {
			view := &tool.Views[j]
			view.Tool, view.Area = tool.Name, adminaccess.Area(tool.Area)
			problems = append(problems, view.check()...)
			if needSchemas {
				schema, ok := generated.Views[view.Key()]
				switch {
				case !ok || len(schema.Schema) == 0:
					problems = append(problems, view.Key()+": no generated output schema; run the generator")
				case schema.Operation != view.Operation:
					problems = append(problems, view.Key()+": the generated schema is of another operation; run the generator")
				default:
					view.Schema = schema.Schema
					parsed, err := parseSchema(schema.Schema)
					if err != nil {
						problems = append(problems, view.Key()+": the generated schema: "+err.Error())
					}
					view.node = parsed
				}
			}
			route := view.Route
			if _, dup := catalogue.routes[route]; dup {
				problems = append(problems, view.Key()+": the route "+route+" is in the catalogue twice")
			}
			catalogue.routes[route] = view
		}
	}
	for key := range generated.Views {
		if needSchemas && !catalogue.hasKey(key) {
			problems = append(problems, "the schemas file holds "+key+", which the catalogue does not list")
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return nil, errors.New("admin MCP read catalogue: " + strings.Join(problems, "; "))
	}
	return catalogue, nil
}

func (c *Catalogue) hasKey(key string) bool {
	for _, tool := range c.Tools {
		for _, view := range tool.Views {
			if tool.Name+"/"+view.Name == key {
				return true
			}
		}
	}
	return false
}

var (
	namePattern    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)
	argNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	paramPattern   = regexp.MustCompile(`\{([^}/]+)\}`)
	// DefaultPattern is the form of a string argument that names no pattern of
	// its own: no separator that a path or a query could be split on.
	DefaultPattern = regexp.MustCompile(`^[A-Za-z0-9_.:@ -]{1,200}$`)
)

func (t *Tool) check(seen map[string]bool) []string {
	var problems []string
	fail := func(format string, args ...any) {
		problems = append(problems, t.Name+": "+fmt.Sprintf(format, args...))
	}
	switch {
	case !namePattern.MatchString(t.Name):
		fail("the name is not lower snake case")
	case seen[t.Name]:
		fail("the tool is listed twice")
	}
	seen[t.Name] = true
	if !slices.Contains(adminaccess.Areas(), adminaccess.Area(t.Area)) {
		fail("area %q is not a console area", t.Area)
	}
	if strings.TrimSpace(t.Title) == "" || strings.TrimSpace(t.Summary) == "" {
		fail("a tool has a title and a summary")
	}
	if len(t.Views) == 0 {
		fail("a tool has at least one view")
	}
	names := map[string]bool{}
	for _, view := range t.Views {
		if names[view.Name] {
			fail("the view %q is listed twice", view.Name)
		}
		names[view.Name] = true
	}
	return problems
}

// forbiddenRouteWords are the words of a route that is never a read view:
// streams, exports, the gateway request log, re-identification and evidence
// references (ADR-0064 decision 3). TestNoForbiddenRouteIsListed also reads
// the whole administration surface, so a route of such a kind is caught by its
// own name even if this list were to miss it.
var forbiddenRouteWords = []string{
	"stream", "export", "logs", "reidentify", "references", "sealed", "secret", "evidence", "download", "tokens",
}

func (v *View) check() []string {
	var problems []string
	fail := func(format string, args ...any) {
		problems = append(problems, v.Key()+": "+fmt.Sprintf(format, args...))
	}
	if !namePattern.MatchString(v.Name) {
		fail("the view name is not lower snake case")
	}
	if strings.TrimSpace(v.Summary) == "" {
		fail("no summary")
	}
	if v.PersonalData == nil {
		fail("no personal_data decision: write true or false")
	}
	if v.Operation == "" {
		fail("no operation")
	}
	if !slices.Contains(adminaccess.AdministrationSurface(), http.MethodGet+" "+v.Route) {
		fail("GET %s is not a route of the administration surface", v.Route)
	}
	for _, word := range forbiddenRouteWords {
		if strings.Contains(strings.ToLower(v.Route), word) {
			fail("the route %s is of a kind that is never a read view (%s)", v.Route, word)
		}
	}
	for _, entry := range adminaccess.ActionTable().Route(http.MethodGet, v.Route) {
		if entry.Token == adminaccess.TokenNever || entry.Elevation == adminaccess.ElevationDeny {
			fail("the route has an action entry with token: never or elevation: deny")
		}
	}
	permission, ok := adminaccess.Lookup(v.Permission)
	switch {
	case !ok:
		fail("permission %q is not in the registry", v.Permission)
	case !permission.Token:
		fail("permission %q cannot be held by a token, so no scope opens it", v.Permission)
	case string(permission.Area) != string(v.Area):
		fail("permission %q is in area %s, not %s", v.Permission, permission.Area, v.Area)
	}
	problems = append(problems, v.checkArguments()...)
	return problems
}

func (v *View) checkArguments() []string {
	var problems []string
	fail := func(format string, args ...any) {
		problems = append(problems, v.Key()+": "+fmt.Sprintf(format, args...))
	}
	bound := map[string]bool{}
	names := map[string]bool{}
	for key := range v.Path {
		bound[key] = true
	}
	for i, arg := range v.Arguments {
		switch {
		case !argNamePattern.MatchString(arg.Name):
			fail("argument %d: the name is not lower snake case", i)
		case names[arg.Name]:
			fail("argument %q is listed twice", arg.Name)
		case slices.Contains(ReservedArguments, arg.Name):
			fail("argument %q is reserved", arg.Name)
		}
		names[arg.Name] = true
		switch arg.In {
		case "path":
			bound[arg.target()] = true
			if !arg.Required {
				fail("path argument %q is required", arg.Name)
			}
		case "query":
		default:
			fail("argument %q: in is path or query", arg.Name)
		}
		switch arg.Type {
		case ArgString, ArgInteger, ArgBoolean:
		default:
			fail("argument %q: type is string, integer or boolean", arg.Name)
		}
		if arg.Pattern != "" {
			if _, err := regexp.Compile(arg.Pattern); err != nil {
				fail("argument %q: pattern: %v", arg.Name, err)
			}
		}
		if arg.Summary == "" {
			fail("argument %q: no summary", arg.Name)
		}
	}
	for _, match := range paramPattern.FindAllStringSubmatch(v.Route, -1) {
		if !bound[match[1]] {
			fail("path parameter {%s} is neither fixed nor an argument", match[1])
		}
	}
	for key := range bound {
		if !strings.Contains(v.Route, "{"+key+"}") {
			fail("%q is bound but is not a parameter of the route", key)
		}
	}
	switch v.Paging.Style {
	case PagingNone:
	case PagingOffset:
		if v.Paging.Limit == "" || v.Paging.Offset == "" || v.Paging.Items == "" || v.Paging.Max <= 0 || v.Paging.Max > MaxViewItems {
			fail("offset paging names limit, offset, items and a max up to %d", MaxViewItems)
		}
	case PagingCursor:
		if v.Paging.Limit == "" || v.Paging.Cursor == "" || v.Paging.Items == "" || v.Paging.Next == "" ||
			v.Paging.Max <= 0 || v.Paging.Max > MaxViewItems {
			fail("cursor paging names limit, cursor, items, next and a max up to %d", MaxViewItems)
		}
	default:
		fail("paging style is none, offset or cursor")
	}
	return problems
}

// ReservedArguments are the argument names every tool takes itself.
var ReservedArguments = []string{"view", "limit", "cursor", "include"}

func (a Argument) target() string {
	if a.As != "" {
		return a.As
	}
	return a.Name
}

// Target is the route's own parameter name of the argument.
func (a Argument) Target() string { return a.target() }

// Length is the longest value of a string argument.
func (a Argument) Length() int {
	if a.MaxLength > 0 {
		return a.MaxLength
	}
	return 64
}

// Matcher answers the pattern a string value must match.
func (a Argument) Matcher() *regexp.Regexp {
	if a.Pattern != "" {
		return regexp.MustCompile(a.Pattern)
	}
	return DefaultPattern
}

// Tool answers the tool of a name.
func (c *Catalogue) Tool(name string) (Tool, bool) {
	for _, tool := range c.Tools {
		if tool.Name == name {
			return tool, true
		}
	}
	return Tool{}, false
}

// View answers a view of a tool.
func (t Tool) View(name string) (*View, bool) {
	for i := range t.Views {
		if t.Views[i].Name == name {
			return &t.Views[i], true
		}
	}
	return nil, false
}

// Route answers the view of a route pattern, and false for a route that the
// catalogue does not list.
func (c *Catalogue) Route(pattern string) (*View, bool) {
	view, ok := c.routes[pattern]
	return view, ok
}

// Views lists every view, tool by tool.
func (c *Catalogue) Views() []*View {
	var views []*View
	for i := range c.Tools {
		for j := range c.Tools[i].Views {
			views = append(views, &c.Tools[i].Views[j])
		}
	}
	return views
}
