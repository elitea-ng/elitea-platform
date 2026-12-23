package reads

// The projection of an answer (ADR-0064 decisions 3 and 7).
//
// The real handler of the route answers a JSON body. Project turns it into
// what the agent may read, and it only ever REMOVES or SHORTENS:
//
//   - a field that the generated schema does not name is dropped, so a secret
//     or a personal field that a handler adds later never reaches the agent;
//   - a field marked x-personal (an e-mail address or an IP address) is
//     dropped unless the call asked for it and the view is a personal data
//     view;
//   - every string is cleaned of control characters, shortened to
//     MaxStringRunes, and any e-mail address or IP address inside it is
//     replaced, whatever field holds it (a description, a name, a note), unless
//     it is the personal field the call asked for;
//   - a string that looks like a credential is replaced;
//   - an array is cut to MaxViewItems, and the whole answer to MaxAnswerBytes,
//     and the answer says it was cut (Truncated) and where to go on
//     (NextCursor).
//
// Text a person wrote only ever stands as a string VALUE. The keys of an
// answer are the schema's, and a map becomes an array of entries, so no key is
// text of a person either.

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
)

// Options are what a call asks for.
type Options struct {
	// Include lists the personal fields the call asks for ("email", "ip").
	// It has an effect on a personal data view only.
	Include []string
}

// Page is the page a call asked for.
type Page struct {
	Limit  int
	Offset int
}

// Answer is a projected answer.
type Answer struct {
	Data any
	// Truncated is true when the answer holds less than the route gave.
	Truncated bool
	// NextCursor is where to read on, "" when there is no more.
	NextCursor string
	// Items is the number of items of the page, for the audit row.
	Items int
}

// ErrNotJSON is returned for a body that is not one JSON value.
var ErrNotJSON = errors.New("the answer of the route is not JSON")

// Project projects the body of an answer.
func (v *View) Project(body []byte, page Page, opts Options) (Answer, error) {
	if v.node == nil {
		return Answer{}, errors.New("the view has no schema")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var raw any
	if err := decoder.Decode(&raw); err != nil {
		return Answer{}, ErrNotJSON
	}
	if decoder.More() {
		return Answer{}, ErrNotJSON
	}
	p := &projector{allow: map[string]bool{}}
	if v.Personal() {
		for _, kind := range opts.Include {
			p.allow[kind] = true
		}
	}
	data, keep := p.project(raw, v.node, 0)
	if !keep {
		return Answer{}, errors.New("the answer of the route does not have the shape of its schema")
	}
	truncated := p.cut
	rawTotal, rawItems := -1, -1
	if top, ok := raw.(map[string]any); ok && v.Paging.Style != PagingNone {
		if list, ok := top[v.Paging.Items].([]any); ok {
			rawItems = len(list)
		}
		if v.Paging.Total != "" {
			rawTotal = intOf(top[v.Paging.Total])
		}
	}
	data, fitted := fit(data, MaxAnswerBytes)
	truncated = truncated || fitted
	answer := Answer{Data: data, Truncated: truncated}
	if top, ok := data.(map[string]any); ok && v.Paging.Style != PagingNone {
		if list, ok := top[v.Paging.Items].([]any); ok {
			answer.Items = len(list)
		}
	}
	switch v.Paging.Style {
	case PagingOffset:
		next := page.Offset + answer.Items
		more := answer.Items < rawItems || (rawTotal >= 0 && next < rawTotal) || (rawTotal < 0 && rawItems >= page.Limit && page.Limit > 0)
		if more && answer.Items > 0 {
			answer.NextCursor = strconv.Itoa(next)
		}
	case PagingCursor:
		if top, ok := raw.(map[string]any); ok && answer.Items >= rawItems {
			if next, ok := top[v.Paging.Next].(string); ok && CursorPattern.MatchString(next) {
				answer.NextCursor = next
			}
		}
	}
	if answer.NextCursor != "" {
		answer.Truncated = answer.Truncated || answer.Items < rawItems
	}
	return answer, nil
}

// CursorPattern is the form of a cursor the tools take and give.
var CursorPattern = regexp.MustCompile(`^[A-Za-z0-9_.:=+/-]{1,512}$`)

func intOf(v any) int {
	if n, ok := v.(json.Number); ok {
		if i, err := n.Int64(); err == nil && i >= 0 && i < 1<<31 {
			return int(i)
		}
	}
	return -1
}

type projector struct {
	allow map[string]bool
	cut   bool
}

// project returns the projected value and whether it is kept.
func (p *projector) project(value any, n *node, depth int) (any, bool) {
	if depth > MaxDepth+1 {
		return nil, false
	}
	if value == nil {
		return nil, true
	}
	switch n.kind {
	case "object":
		in, ok := value.(map[string]any)
		if !ok {
			return nil, false
		}
		out := map[string]any{}
		for name, child := range n.props {
			raw, present := in[name]
			if !present {
				continue
			}
			if child.personal != "" && !p.allow[child.personal] {
				continue
			}
			if projected, keep := p.project(raw, child, depth+1); keep {
				out[name] = projected
			}
		}
		return out, true
	case "array":
		if n.isMap {
			return p.entries(value, n, depth)
		}
		list, ok := value.([]any)
		if !ok {
			return nil, false
		}
		if len(list) > MaxViewItems {
			list, p.cut = list[:MaxViewItems], true
		}
		out := make([]any, 0, len(list))
		for _, item := range list {
			if projected, keep := p.project(item, n.items, depth+1); keep {
				out = append(out, projected)
			}
		}
		return out, true
	case "string":
		text, ok := value.(string)
		if !ok {
			return nil, false
		}
		return p.text(text, n.personal), true
	case "integer", "number":
		number, ok := value.(json.Number)
		if !ok {
			return nil, false
		}
		if n.kind == "integer" {
			if _, err := number.Int64(); err != nil {
				return nil, false
			}
		}
		return number, true
	case "boolean":
		flag, ok := value.(bool)
		return flag, ok
	}
	return nil, false
}

// entries renders a map as sorted {key, value} entries.
func (p *projector) entries(value any, n *node, depth int) (any, bool) {
	in, ok := value.(map[string]any)
	if !ok {
		return nil, false
	}
	keys := make([]string, 0, len(in))
	for key := range in {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > MaxViewItems {
		keys, p.cut = keys[:MaxViewItems], true
	}
	valueNode := n.items.props["value"]
	out := make([]any, 0, len(keys))
	for _, key := range keys {
		projected, keep := p.project(in[key], valueNode, depth+1)
		if !keep {
			continue
		}
		out = append(out, map[string]any{"key": p.text(key, ""), "value": projected})
	}
	return out, true
}

// text cleans one string. kind is the personal kind of the field that holds it
// ("" for a field that is not personal).
func (p *projector) text(s, kind string) string {
	s = cleanText(s)
	// Check and scrub the whole value first: a cut can leave half an address
	// or half a credential that no pattern would match.
	if credentialshape.CredentialValue(s) {
		return "[removed: a credential]"
	}
	s = ScrubPersonal(s, p.allow[kind] && kind != "", kind)
	if utf8.RuneCountInString(s) > MaxStringRunes {
		s = string([]rune(s)[:MaxStringRunes]) + "…"
		p.cut = true
	}
	return s
}

// cleanText drops the control characters of a string that a person could use
// to shape what an agent reads (a line break stays as a space).
func cleanText(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || !unicode.IsPrint(r) && !unicode.IsSpace(r) }) &&
		!strings.ContainsAny(s, "\n\r\t") {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteRune(' ')
		case unicode.IsControl(r) || (!unicode.IsPrint(r) && !unicode.IsSpace(r)):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

var (
	emailPattern = regexp.MustCompile(`[\p{L}\p{N}._%+'\-]+@[\p{L}\p{N}\-]+(?:\.[\p{L}\p{N}\-]+)*\.\p{L}{2,}`)
	ipv4Pattern  = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	ipv6Pattern  = regexp.MustCompile(`[0-9A-Fa-f:.]{2,45}`)
)

// The words that stand for a removed value.
const (
	RemovedEmail = "[email removed]"
	RemovedIP    = "[ip removed]"
)

// ScrubPersonal replaces the e-mail addresses and the IP addresses inside a
// string. keep names the kind that stays: when keepOwn is true the kind
// `own` is left as it is.
func ScrubPersonal(s string, keepOwn bool, own string) string {
	if (!keepOwn || own != IncludeEmail) && strings.Contains(s, "@") {
		s = emailPattern.ReplaceAllString(s, RemovedEmail)
	}
	if keepOwn && own == IncludeIP {
		return s
	}
	if strings.Contains(s, ".") || strings.Contains(s, ":") {
		s = ipv4Pattern.ReplaceAllStringFunc(s, func(match string) string {
			if addr, err := netip.ParseAddr(match); err == nil && addr.Is4() {
				return RemovedIP
			}
			// Leading zeros are not a valid form for the parser, but a reader
			// still takes four numbers up to 255 for an address.
			for _, part := range strings.Split(match, ".") {
				if n, err := strconv.Atoi(part); err != nil || n > 255 {
					return match
				}
			}
			return RemovedIP
		})
	}
	if strings.Contains(s, ":") {
		s = ipv6Pattern.ReplaceAllStringFunc(s, func(match string) string {
			for _, candidate := range []string{match, strings.TrimRight(match, ".,;:")} {
				if !strings.Contains(candidate, ":") {
					continue
				}
				if _, err := netip.ParseAddr(candidate); err == nil {
					return RemovedIP + match[len(candidate):]
				}
			}
			return match
		})
	}
	return s
}

// fit cuts the arrays of the data until it encodes to no more than max bytes.
// It halves the longest array each time. It answers whether it cut.
func fit(data any, max int) (any, bool) {
	cut := false
	for range 64 {
		encoded, err := json.Marshal(data)
		if err != nil || len(encoded) <= max {
			return data, cut
		}
		var refs []arrayRef
		collect(data, "", &refs)
		if len(refs) == 0 {
			return data, cut
		}
		// The longest array, and the first by path among equals: the same cut
		// for the same answer.
		longest := slices.MaxFunc(refs, func(a, b arrayRef) int {
			if a.size != b.size {
				return a.size - b.size
			}
			return strings.Compare(b.path, a.path)
		})
		if longest.size == 0 {
			return data, cut
		}
		longest.shorten(longest.size / 2)
		cut = true
	}
	return data, cut
}

type arrayRef struct {
	size    int
	path    string
	shorten func(to int)
}

func collect(value any, path string, out *[]arrayRef) {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			child := v[key]
			if list, ok := child.([]any); ok {
				key, list := key, list
				*out = append(*out, arrayRef{size: len(list), path: path + "/" + key, shorten: func(to int) { v[key] = list[:to] }})
			}
			collect(child, path+"/"+key, out)
		}
	case []any:
		for i, child := range v {
			if list, ok := child.([]any); ok {
				i, list := i, list
				*out = append(*out, arrayRef{size: len(list), path: path + "/" + strconv.Itoa(i), shorten: func(to int) { v[i] = list[:to] }})
			}
			collect(child, path+"/"+strconv.Itoa(i), out)
		}
	}
}
