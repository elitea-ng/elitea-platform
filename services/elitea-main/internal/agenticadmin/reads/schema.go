package reads

// The generator of the output schemas (ADR-0064 decision 3: "Each view's
// output schema is generated from the contract's 200 response").
//
// It reads the 200 response of each view's operation in v2.yaml and writes
// admin_mcp_reads_schemas.json. The output is a small JSON Schema of its own
// form, and it is what a view may return, no more:
//
//   - an object keeps the properties the contract names (allOf, oneOf and
//     anyOf branches are merged);
//   - an array keeps its item schema;
//   - a map (additionalProperties with a schema) becomes an array of
//     {key, value} entries, so that no key of the answer is text a person
//     wrote;
//   - a scalar keeps its type;
//   - anything else (a free-form object, a value with no type) is DROPPED:
//     the schema is an allow-list, so what it cannot describe is not returned;
//   - a property that names an e-mail address or an IP address is marked
//     x-personal (personalKind);
//   - a property the vault classes as a secret (credentialshape.IsSecretKey)
//     must be in the view's omit list. Generation fails otherwise, so that a
//     person decides it.
//
// Nothing here reads the clock or iterates a map in a way that shows, so the
// bytes are the same on every run.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
)

// GenerateSchemas builds the content of admin_mcp_reads_schemas.json from the
// contract (v2.yaml) and the catalogue source.
func GenerateSchemas(spec []byte) ([]byte, error) { return generateFrom(catalogueFile, spec) }

func generateFrom(source, spec []byte) ([]byte, error) {
	catalogue, err := parse(source, nil, false)
	if err != nil {
		return nil, err
	}
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData(spec)
	if err != nil {
		return nil, fmt.Errorf("load the contract: %w", err)
	}
	var problems []string
	entries := map[string]json.RawMessage{}
	for _, view := range catalogue.Views() {
		schema, err := schemaOf(doc, view)
		if err != nil {
			problems = append(problems, view.Key()+": "+err.Error())
			continue
		}
		encoded, _ := json.Marshal(map[string]any{"operation": view.Operation, "schema": schema})
		entries[view.Key()] = encoded
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return nil, errors.New("the contract does not give a schema for every view: " + strings.Join(problems, "; "))
	}
	keys := make([]string, 0, len(entries))
	for key := range entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var out bytes.Buffer
	out.WriteString("{\"generated_by\":\"internal/agenticadmin/reads GenerateSchemas from v2.yaml; do not edit; " +
		"UPDATE_GOLDEN=1 go test ./internal/agenticadmin/reads -run TestGeneratedSchemasAreCurrent\",\n\"views\":{\n")
	for i, key := range keys {
		if i > 0 {
			out.WriteString(",\n")
		}
		name, _ := json.Marshal(key)
		out.Write(name)
		out.WriteString(":")
		out.Write(entries[key])
	}
	out.WriteString("\n}}\n")
	return out.Bytes(), nil
}

var braces = regexp.MustCompile(`\{[^}]*\}`)

func shape(path string) string { return braces.ReplaceAllString(path, "{}") }

// operationOf finds the GET operation of the view and checks that it is the
// route of the view and that every argument is a parameter of it.
func operationOf(doc *openapi3.T, view *View) (*openapi3.Operation, error) {
	route := strings.TrimPrefix(view.Route, "/api/v2")
	fixed := route
	for key, value := range view.Path {
		fixed = strings.ReplaceAll(fixed, "{"+key+"}", value)
	}
	for path, item := range doc.Paths.Map() {
		if item.Get == nil || item.Get.OperationID != view.Operation {
			continue
		}
		if shape(path) != shape(route) && shape(path) != shape(fixed) {
			return nil, fmt.Errorf("operation %s is %s, not the route %s", view.Operation, path, view.Route)
		}
		return item.Get, nil
	}
	return nil, fmt.Errorf("the contract has no GET operation %q", view.Operation)
}

// parametersOf lists the parameters of the operation of a view, as
// "in:name", with those of the path item.
func parametersOf(doc *openapi3.T, view *View) map[string]bool {
	found := map[string]bool{}
	for _, item := range doc.Paths.Map() {
		if item.Get == nil || item.Get.OperationID != view.Operation {
			continue
		}
		for _, list := range []openapi3.Parameters{item.Parameters, item.Get.Parameters} {
			for _, ref := range list {
				if ref != nil && ref.Value != nil {
					found[ref.Value.In+":"+ref.Value.Name] = true
				}
			}
		}
	}
	return found
}

func schemaOf(doc *openapi3.T, view *View) (json.RawMessage, error) {
	operation, err := operationOf(doc, view)
	if err != nil {
		return nil, err
	}
	params := parametersOf(doc, view)
	for _, arg := range view.Arguments {
		if !params[arg.In+":"+arg.target()] {
			return nil, fmt.Errorf("argument %q: the operation has no %s parameter %q", arg.Name, arg.In, arg.target())
		}
	}
	for _, name := range []string{view.Paging.Limit, view.Paging.Offset, view.Paging.Cursor} {
		if name != "" && !params["query:"+name] {
			return nil, fmt.Errorf("paging: the operation has no query parameter %q", name)
		}
	}
	response := operation.Responses.Value("200")
	if response == nil || response.Value == nil {
		return nil, errors.New("the operation has no 200 response")
	}
	media := response.Value.Content.Get("application/json")
	if media == nil || media.Schema == nil {
		return nil, errors.New("the 200 response has no JSON schema")
	}
	omit := map[string]bool{}
	for _, name := range view.Omit {
		omit[name] = true
	}
	g := &generator{omit: omit}
	built := g.convert(media.Schema, 0)
	if built == nil {
		return nil, errors.New("the 200 response schema gives nothing a view may return")
	}
	if len(g.secrets) > 0 {
		slices.Sort(g.secrets)
		return nil, fmt.Errorf("the response has properties the vault classes as secret: %s; add them to omit",
			strings.Join(slices.Compact(g.secrets), ", "))
	}
	if built["type"] == "array" && view.Paging.Style != PagingNone {
		return nil, errors.New("a paged view answers an object that names its items")
	}
	if view.Paging.Style != PagingNone {
		props, _ := built["properties"].(map[string]any)
		if _, ok := props[view.Paging.Items]; !ok {
			return nil, fmt.Errorf("the response has no %q array for the page", view.Paging.Items)
		}
	}
	encoded, err := json.Marshal(built)
	return encoded, err
}

type generator struct {
	omit    map[string]bool
	secrets []string
}

// convert builds the output schema of one contract schema, or nil when it
// describes nothing a view may return.
func (g *generator) convert(ref *openapi3.SchemaRef, depth int) map[string]any {
	if ref == nil || ref.Value == nil || depth > MaxDepth {
		return nil
	}
	s := ref.Value
	props := map[string]*openapi3.SchemaRef{}
	var items *openapi3.SchemaRef
	var additional *openapi3.SchemaRef
	var scalar string
	var visit func(*openapi3.Schema, int)
	visit = func(s *openapi3.Schema, level int) {
		if s == nil || level > 4 {
			return
		}
		for name, p := range s.Properties {
			if _, taken := props[name]; !taken {
				props[name] = p
			}
		}
		if items == nil && s.Items != nil {
			items = s.Items
		}
		if additional == nil && s.AdditionalProperties.Schema != nil {
			additional = s.AdditionalProperties.Schema
		}
		if scalar == "" && s.Type != nil {
			for _, kind := range []string{"string", "integer", "number", "boolean"} {
				if s.Type.Is(kind) {
					scalar = kind
				}
			}
		}
		for _, branch := range [][]*openapi3.SchemaRef{s.AllOf, s.OneOf, s.AnyOf} {
			for _, sub := range branch {
				if sub != nil {
					visit(sub.Value, level+1)
				}
			}
		}
	}
	visit(s, 0)
	switch {
	case len(props) > 0:
		properties := map[string]any{}
		names := make([]string, 0, len(props))
		for name := range props {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if g.omit[name] {
				continue
			}
			if credentialshape.IsSecretKey(name) {
				g.secrets = append(g.secrets, name)
				continue
			}
			child := g.convert(props[name], depth+1)
			if child == nil {
				continue
			}
			if kind := personalKind(name); kind != "" {
				child["x-personal"] = kind
			}
			properties[name] = child
		}
		return map[string]any{"type": "object", "properties": properties}
	case items != nil:
		child := g.convert(items, depth+1)
		if child == nil {
			return nil
		}
		return map[string]any{"type": "array", "items": child}
	case additional != nil:
		child := g.convert(additional, depth+1)
		if child == nil {
			return nil
		}
		return map[string]any{
			"type": "array", "x-map": true,
			"items": map[string]any{"type": "object", "properties": map[string]any{
				"key": map[string]any{"type": "string"}, "value": child,
			}},
		}
	case scalar != "":
		return map[string]any{"type": scalar}
	}
	return nil
}

// personalKind says whether a property name holds an e-mail address ("email")
// or an IP address ("ip"), by the words of the name.
func personalKind(name string) string {
	words := splitWords(name)
	for _, word := range words {
		switch word {
		case "email", "emails", "mail", "mails", "e-mail":
			return IncludeEmail
		}
	}
	joined := strings.Join(words, "")
	for _, word := range words {
		switch word {
		case "ip", "ips", "ipv4", "ipv6", "addr", "ipaddress", "forwarded":
			return IncludeIP
		}
	}
	if strings.Contains(joined, "ipaddress") || strings.Contains(joined, "remoteaddr") {
		return IncludeIP
	}
	return ""
}

// splitWords splits a name on separators and camelCase boundaries.
func splitWords(name string) []string {
	var words []string
	var current []rune
	flush := func() {
		if len(current) > 0 {
			words = append(words, strings.ToLower(string(current)))
			current = current[:0]
		}
	}
	runes := []rune(name)
	for i, r := range runes {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			current = append(current, r)
		case r >= 'A' && r <= 'Z':
			if i > 0 && ((runes[i-1] >= 'a' && runes[i-1] <= 'z') || (runes[i-1] >= '0' && runes[i-1] <= '9')) {
				flush()
			}
			current = append(current, r)
		default:
			flush()
		}
	}
	flush()
	return words
}

// node is the parsed form of an output schema, which the projection walks.
type node struct {
	kind     string // object, array, string, integer, number, boolean
	props    map[string]*node
	items    *node
	isMap    bool
	personal string
}

func parseSchema(raw json.RawMessage) (*node, error) {
	var generic any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&generic); err != nil {
		return nil, err
	}
	return nodeOf(generic, 0)
}

func nodeOf(v any, depth int) (*node, error) {
	m, ok := v.(map[string]any)
	if !ok || depth > MaxDepth+3 {
		return nil, errors.New("not a schema object")
	}
	kind, _ := m["type"].(string)
	n := &node{kind: kind}
	n.personal, _ = m["x-personal"].(string)
	n.isMap, _ = m["x-map"].(bool)
	switch kind {
	case "object":
		n.props = map[string]*node{}
		props, _ := m["properties"].(map[string]any)
		for name, child := range props {
			c, err := nodeOf(child, depth+1)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			n.props[name] = c
		}
	case "array":
		c, err := nodeOf(m["items"], depth+1)
		if err != nil {
			return nil, err
		}
		n.items = c
	case "string", "integer", "number", "boolean":
	default:
		return nil, fmt.Errorf("type %q", kind)
	}
	return n, nil
}

// PublicSchema is the output schema of a view as a client sees it: the
// generated schema without the keywords of this package.
func (v *View) PublicSchema() json.RawMessage {
	var generic any
	if err := json.Unmarshal(v.Schema, &generic); err != nil {
		return nil
	}
	encoded, _ := json.Marshal(stripExtensions(generic))
	return encoded
}

func stripExtensions(v any) any {
	switch value := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(value))
		for key, child := range value {
			if strings.HasPrefix(key, "x-") {
				continue
			}
			out[key] = stripExtensions(child)
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, child := range value {
			out[i] = stripExtensions(child)
		}
		return out
	}
	return v
}

// Walk visits every property name of the generated schema of the view.
func (v *View) Walk(visit func(name string, personal string)) {
	var walk func(*node)
	walk = func(n *node) {
		if n == nil {
			return
		}
		names := make([]string, 0, len(n.props))
		for name := range n.props {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			visit(name, n.props[name].personal)
			walk(n.props[name])
		}
		walk(n.items)
	}
	walk(v.node)
}
