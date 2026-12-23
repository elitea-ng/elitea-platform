package reads

// What a tool shows a client (its definition) and what it takes (its
// arguments). Both come from the catalogue alone: no platform data, no value
// of the deployment, is ever in a name or a description.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// HasPersonal reports whether a view of the tool returns personal data.
func (t Tool) HasPersonal() bool {
	return slices.ContainsFunc(t.Views, func(v View) bool { return v.Personal() })
}

// Description is the text a client shows for the tool: a fixed sentence per
// view.
func (t Tool) Description() string {
	var b strings.Builder
	b.WriteString(t.Summary)
	b.WriteString(" Pick one view.")
	for _, view := range t.Views {
		b.WriteString(" ")
		b.WriteString(view.Name)
		b.WriteString(": ")
		b.WriteString(strings.TrimSuffix(strings.TrimSpace(view.Summary), "."))
		if view.Personal() {
			b.WriteString(" (personal data)")
		}
		b.WriteString(".")
	}
	return b.String()
}

// InputSchema is the JSON Schema of the tool's arguments: the union of the
// arguments of its views. A view takes only its own; the others are refused
// when the call is prepared.
func (t Tool) InputSchema() json.RawMessage {
	properties := map[string]any{}
	names := make([]string, 0, len(t.Views))
	maxLimit := 0
	for _, view := range t.Views {
		names = append(names, view.Name)
		maxLimit = max(maxLimit, view.Paging.Max)
		for _, arg := range view.Arguments {
			properties[arg.Name] = arg.schema()
		}
	}
	properties["view"] = map[string]any{"type": "string", "enum": names, "description": "The view to read."}
	if maxLimit > 0 {
		properties["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": maxLimit,
			"description": "The page size of a paged view."}
		properties["cursor"] = map[string]any{"type": "string", "maxLength": 512,
			"description": "The next_cursor of the earlier answer."}
	}
	if t.HasPersonal() {
		properties["include"] = map[string]any{"type": "array", "maxItems": 2, "uniqueItems": true,
			"items":       map[string]any{"type": "string", "enum": []string{IncludeEmail, IncludeIP}},
			"description": "E-mail addresses and IP addresses are left out unless you ask here. Personal data views only."}
	}
	encoded, _ := json.Marshal(map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"view"}, "properties": properties,
	})
	return encoded
}

func (a Argument) schema() map[string]any {
	schema := map[string]any{"type": string(a.Type), "description": a.Summary}
	if a.Type == ArgString {
		schema["maxLength"] = a.Length()
		if a.Pattern != "" {
			schema["pattern"] = a.Pattern
		}
	}
	return schema
}

// OutputSchema is the JSON Schema of the structured content of a result: an
// envelope around the generated schema of the views.
func (t Tool) OutputSchema() json.RawMessage {
	names := make([]string, 0, len(t.Views))
	var branches []json.RawMessage
	for _, view := range t.Views {
		names = append(names, view.Name)
		branches = append(branches, view.PublicSchema())
	}
	data := branches[0]
	if len(branches) > 1 {
		encoded, _ := json.Marshal(map[string]any{"anyOf": branches})
		data = encoded
	}
	encoded, _ := json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"view":          map[string]any{"type": "string", "enum": names},
			"data":          json.RawMessage(data),
			"truncated":     map[string]any{"type": "boolean", "description": "True when the answer holds less than the route gave."},
			"next_cursor":   map[string]any{"type": "string", "description": "Send it as cursor to read on."},
			"personal_data": map[string]any{"type": "boolean", "description": "True when the view returns personal data."},
		},
		"required": []string{"view", "data", "truncated"},
	})
	return encoded
}

// ErrArguments is returned for arguments that the tool's input schema
// refuses. It names no value: the caller's text is never echoed.
var ErrArguments = errors.New("the tool arguments are not valid")

// Request is a prepared read.
type Request struct {
	View *View
	// Path holds the value of each path parameter of the route, by the
	// route's own name.
	Path map[string]string
	// Query holds the query parameters of the route.
	Query   url.Values
	Page    Page
	Include []string
}

// Prepare checks the arguments of a call and builds the request of one view.
func (t Tool) Prepare(arguments json.RawMessage) (Request, error) {
	given := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(arguments)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(arguments))
		if err := decoder.Decode(&given); err != nil || decoder.More() {
			return Request{}, ErrArguments
		}
	}
	var name string
	if raw, ok := given["view"]; !ok || json.Unmarshal(raw, &name) != nil {
		return Request{}, ErrArguments
	}
	delete(given, "view")
	view, ok := t.View(name)
	if !ok {
		return Request{}, ErrArguments
	}
	return view.prepare(given)
}

func (v *View) prepare(given map[string]json.RawMessage) (Request, error) {
	request := Request{View: v, Path: map[string]string{}, Query: url.Values{}}
	for key, value := range v.Path {
		request.Path[key] = value
	}
	known := map[string]Argument{}
	for _, arg := range v.Arguments {
		known[arg.Name] = arg
	}
	for key, raw := range given {
		switch key {
		case "limit", "cursor", "include":
			continue
		}
		arg, ok := known[key]
		if !ok {
			return Request{}, ErrArguments
		}
		value, err := arg.value(raw)
		if err != nil {
			return Request{}, err
		}
		if arg.In == "path" {
			request.Path[arg.target()] = value
		} else {
			request.Query.Set(arg.target(), value)
		}
	}
	for _, arg := range v.Arguments {
		if _, ok := given[arg.Name]; !ok && arg.Required {
			return Request{}, ErrArguments
		}
	}
	if err := v.preparePage(&request, given); err != nil {
		return Request{}, err
	}
	if raw, ok := given["include"]; ok {
		var include []string
		if !v.Personal() || json.Unmarshal(raw, &include) != nil || len(include) > 2 {
			return Request{}, ErrArguments
		}
		for _, kind := range include {
			if kind != IncludeEmail && kind != IncludeIP || slices.Contains(request.Include, kind) {
				return Request{}, ErrArguments
			}
			request.Include = append(request.Include, kind)
		}
	}
	return request, nil
}

func (v *View) preparePage(request *Request, given map[string]json.RawMessage) error {
	paging := v.Paging
	limitRaw, hasLimit := given["limit"]
	cursorRaw, hasCursor := given["cursor"]
	if paging.Style == PagingNone {
		if hasLimit || hasCursor {
			return ErrArguments
		}
		return nil
	}
	limit := min(DefaultLimit, paging.Max)
	if hasLimit {
		var n int
		if json.Unmarshal(limitRaw, &n) != nil || n < 1 || n > paging.Max {
			return ErrArguments
		}
		limit = n
	}
	request.Page.Limit = limit
	request.Query.Set(paging.Limit, strconv.Itoa(limit))
	if !hasCursor {
		return nil
	}
	var cursor string
	if json.Unmarshal(cursorRaw, &cursor) != nil {
		return ErrArguments
	}
	switch paging.Style {
	case PagingOffset:
		offset, err := strconv.Atoi(cursor)
		if err != nil || offset < 0 || offset > 1_000_000 || strconv.Itoa(offset) != cursor {
			return ErrArguments
		}
		request.Page.Offset = offset
		request.Query.Set(paging.Offset, cursor)
	case PagingCursor:
		if !CursorPattern.MatchString(cursor) {
			return ErrArguments
		}
		request.Query.Set(paging.Cursor, cursor)
	}
	return nil
}

// value checks one argument value and answers it as the text of the route's
// parameter.
func (a Argument) value(raw json.RawMessage) (string, error) {
	switch a.Type {
	case ArgString:
		var text string
		if json.Unmarshal(raw, &text) != nil || text == "" || !utf8.ValidString(text) ||
			utf8.RuneCountInString(text) > a.Length() || !a.Matcher().MatchString(text) {
			return "", ErrArguments
		}
		return text, nil
	case ArgInteger:
		var number json.Number
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if decoder.Decode(&number) != nil {
			return "", ErrArguments
		}
		n, err := number.Int64()
		if err != nil || n < 0 || n > 1<<53 {
			return "", ErrArguments
		}
		return strconv.FormatInt(n, 10), nil
	case ArgBoolean:
		var flag bool
		if json.Unmarshal(raw, &flag) != nil {
			return "", ErrArguments
		}
		return strconv.FormatBool(flag), nil
	}
	return "", fmt.Errorf("%w: type %q", ErrArguments, a.Type)
}

// Opens reports whether granted scopes open at least one view of the tool for
// reading: the read scope of the area of the view's permission, and for a
// personal data view the personal data scope as well. openScope answers the
// first and personalScope is the name of the second.
func (t Tool) Opens(granted []string, opens func(scopes []string, permission string) bool, personalScope string) bool {
	return slices.ContainsFunc(t.Views, func(v View) bool {
		if v.Personal() && !slices.Contains(granted, personalScope) {
			return false
		}
		return opens(granted, v.Permission)
	})
}
