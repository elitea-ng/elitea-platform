package guidswitch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// The scopes of the list.
const (
	ScopeShared     = "shared"
	ScopeProject    = "project"
	ScopeAgentState = "agentstate"
)

// The values of on_deleted.
const (
	OnRemoveRow     = "remove-row"
	OnSetEmpty      = "set-empty"
	OnRemoveElement = "remove-element"
	OnKeepNumber    = "keep-number"
	OnNone          = "none"
)

// Entry is one line of id_columns.json.
type Entry struct {
	Scope     string `json:"scope"`
	Table     string `json:"table"`
	Column    string `json:"column"`
	Path      string `json:"path,omitempty"`
	Type      string `json:"type"`
	Object    string `json:"object"`
	Decision  string `json:"decision"`
	OnDeleted string `json:"on_deleted"`
	// Provider names the service that owns the table with its own migrations
	// (ProviderDeepWiki, ProviderInventory). Its tables are in the main database
	// only when the service shares it, and the service creates them when its own
	// migrations run, so the table may be missing: the line then does nothing.
	// When the service has a database of its own, the upgrade converts that
	// database with the lines of its name (ConvertProvider).
	Provider string `json:"provider,omitempty"`
	// Encoded says that the text at Path is not an id but a document in another
	// form, and Inner is the path of the ids inside that document. The only form
	// is EncodedBase64JSON: the standard base64 of a JSON document, as Go writes a
	// byte slice into JSON. A text that is not that form stops the switch.
	Encoded string `json:"encoded,omitempty"`
	Inner   string `json:"inner,omitempty"`
}

// EncodedBase64JSON is the value of Entry.Encoded for the base64 of a JSON
// document.
const EncodedBase64JSON = "base64-json"

// The services that own tables with their own migrations.
const (
	ProviderDeepWiki  = "deepwiki"
	ProviderInventory = "inventory"
)

// Key names the column the way the list does.
func (e Entry) Key() string {
	if e.Path != "" {
		return e.Scope + " " + e.Table + "." + e.Column + " " + e.Path
	}
	return e.Scope + " " + e.Table + "." + e.Column
}

// FromProvider reports that the table belongs to a service and may be missing.
func (e Entry) FromProvider() bool { return e.Provider != "" }

// Moves reports that the column or path becomes a GUID.
func (e Entry) Moves() bool { return e.Decision == "moves" }

// LoadList reads and validates the list.
func LoadList(raw []byte) ([]Entry, error) {
	var entries []Entry
	// The list carries "note" and "unsure" for people, and the marker
	// "internal" (why a row is not an object); they are not data.
	var loose []map[string]any
	if err := json.Unmarshal(raw, &loose); err != nil {
		return nil, fmt.Errorf("guidswitch: read the list: %w", err)
	}
	for _, line := range loose {
		delete(line, "note")
		delete(line, "unsure")
		delete(line, "internal")
	}
	cleaned, err := json.Marshal(loose)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(cleaned))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&entries); err != nil {
		return nil, fmt.Errorf("guidswitch: read the list: %w", err)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		switch e.Scope {
		case ScopeShared, ScopeProject, ScopeAgentState:
		default:
			return nil, fmt.Errorf("guidswitch: the list has the scope %q at %s", e.Scope, e.Key())
		}
		switch e.Provider {
		case "", ProviderDeepWiki, ProviderInventory:
		default:
			return nil, fmt.Errorf("guidswitch: the list has the provider %q at %s", e.Provider, e.Key())
		}
		if e.Provider != "" && e.Scope != ScopeShared {
			return nil, fmt.Errorf("guidswitch: the line of a provider table is in the scope %q at %s: only shared tables have providers", e.Scope, e.Key())
		}
		if e.Decision != "moves" && e.Decision != "stays" {
			return nil, fmt.Errorf("guidswitch: the list has the decision %q at %s", e.Decision, e.Key())
		}
		switch e.OnDeleted {
		case OnRemoveRow, OnSetEmpty, OnRemoveElement, OnKeepNumber, OnNone:
		default:
			return nil, fmt.Errorf("guidswitch: the list has on_deleted %q at %s", e.OnDeleted, e.Key())
		}
		// A path that stays is only a note for people (it may say "$.*").
		if e.Path != "" && e.Moves() {
			if _, err := ParsePath(e.Path); err != nil {
				return nil, fmt.Errorf("guidswitch: %s: %w", e.Key(), err)
			}
		}
		if err := validEncoding(e); err != nil {
			return nil, err
		}
		if seen[e.Key()] {
			return nil, fmt.Errorf("guidswitch: the list has %s twice", e.Key())
		}
		seen[e.Key()] = true
	}
	return entries, nil
}

// validEncoding checks the two fields of an encoded path: both or neither, only
// on a path that moves, and an inner path that parses.
func validEncoding(e Entry) error {
	if e.Encoded == "" && e.Inner == "" {
		return nil
	}
	if e.Encoded != EncodedBase64JSON || e.Inner == "" || e.Path == "" || !e.Moves() {
		return fmt.Errorf("guidswitch: %s: encoded is %q and inner is %q; an encoded path needs a moving path, encoded %q and an inner path", e.Key(), e.Encoded, e.Inner, EncodedBase64JSON)
	}
	if _, err := ParsePath(e.Inner); err != nil {
		return fmt.Errorf("guidswitch: %s: inner: %w", e.Key(), err)
	}
	return nil
}

// ListHash is the SHA-256 of the list as it was read.
func ListHash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

/* ── JSON paths ────────────────────────────────────────────────────────── */

// Seg is one step of a JSON path: ".name", "..name", "[*]", ".*" or ".~".
type Seg struct {
	Name string
	Deep bool // "..name": the key at any depth below
	Each bool // "[*]": every element of an array
	// WhereKey and WhereValue narrow Each to the objects whose key has that text
	// ("[*kind=user]"): a list of grantees holds users and groups in one array,
	// and each kind is a line of its own.
	WhereKey, WhereValue string
	Any                  bool // ".*": the value of every key of an object
	// Keys is ".~", the last step: the keys of the object are ids themselves
	// (the schedules of an index, one per user). A key that is not a number has
	// a meaning of its own ("-1", the schedule of the project) and stays.
	Keys bool
}

// JSONPath is a path of the list. Key is set for the form "$ (key = NAME)", where
// the row is chosen by its key column and the path starts at its value.
type JSONPath struct {
	Segs []Seg
	Key  string
}

// ParsePath reads the small path language of the list.
func ParsePath(text string) (JSONPath, error) {
	var path JSONPath
	rest, ok := strings.CutPrefix(text, "$")
	if !ok {
		return path, fmt.Errorf("the path %q does not start with $", text)
	}
	if head, key, found := strings.Cut(rest, " (key = "); found {
		name, closed := strings.CutSuffix(key, ")")
		if !closed || head != "" || name == "" {
			return path, fmt.Errorf("the path %q is not understood", text)
		}
		path.Key = name
		return path, nil
	}
	for rest != "" {
		switch {
		case strings.HasPrefix(rest, "[*]"):
			path.Segs = append(path.Segs, Seg{Each: true})
			rest = rest[3:]
		case strings.HasPrefix(rest, "[*"):
			end := strings.Index(rest, "]")
			key, value, found := strings.Cut(rest[2:max(end, 2)], "=")
			if end < 0 || !found || key == "" || value == "" || strings.ContainsAny(key+value, " \"'*[") {
				return path, fmt.Errorf("the path %q is not understood", text)
			}
			path.Segs = append(path.Segs, Seg{Each: true, WhereKey: key, WhereValue: value})
			rest = rest[end+1:]
		case strings.HasPrefix(rest, ".."), strings.HasPrefix(rest, "."):
			deep := strings.HasPrefix(rest, "..")
			rest = strings.TrimPrefix(strings.TrimPrefix(rest, "."), ".")
			end := strings.IndexAny(rest, ".[")
			if end < 0 {
				end = len(rest)
			}
			name := rest[:end]
			if !deep && name == "*" {
				path.Segs = append(path.Segs, Seg{Any: true})
				rest = rest[end:]
				continue
			}
			if !deep && name == "~" && end == len(rest) {
				path.Segs = append(path.Segs, Seg{Keys: true})
				rest = ""
				continue
			}
			if name == "" || strings.ContainsAny(name, " \"'*~") {
				return path, fmt.Errorf("the path %q is not understood", text)
			}
			path.Segs = append(path.Segs, Seg{Name: name, Deep: deep})
			rest = rest[end:]
		default:
			return path, fmt.Errorf("the path %q is not understood", text)
		}
	}
	return path, nil
}

// SQL is the path as jsonpath text, with a filter that matches the values that
// are still numbers: a JSON number, or a string of digits. It is a second
// reading of the path, made by PostgreSQL and not by the code that rewrites.
func (p JSONPath) SQL() string {
	var b strings.Builder
	b.WriteString("$")
	for _, seg := range p.Segs {
		switch {
		case seg.Each && seg.WhereKey != "":
			fmt.Fprintf(&b, `[*] ? (@.%s == "%s")`, seg.WhereKey, seg.WhereValue)
		case seg.Each:
			b.WriteString("[*]")
		case seg.Deep:
			b.WriteString(".**." + seg.Name)
		case seg.Any:
			b.WriteString(".*")
		case seg.Keys:
			b.WriteString(` ? (@.type() == "object").keyvalue() ? (@.key like_regex "^[0-9]+$")`)
			return b.String()
		default:
			b.WriteString("." + seg.Name)
		}
	}
	// A value that is an array of ids is read element by element; in lax mode
	// [*] on a value that is not an array reads the value itself.
	b.WriteString(`[*] ? (@.type() == "number" || (@.type() == "string" && @ like_regex "^[0-9]+$"))`)
	return b.String()
}

// String is the path as the list writes it.
func (p JSONPath) String() string {
	if p.Key != "" {
		return "$ (key = " + p.Key + ")"
	}
	var b strings.Builder
	b.WriteString("$")
	for _, seg := range p.Segs {
		switch {
		case seg.Each && seg.WhereKey != "":
			b.WriteString("[*" + seg.WhereKey + "=" + seg.WhereValue + "]")
		case seg.Each:
			b.WriteString("[*]")
		case seg.Deep:
			b.WriteString(".." + seg.Name)
		case seg.Any:
			b.WriteString(".*")
		case seg.Keys:
			b.WriteString(".~")
		default:
			b.WriteString("." + seg.Name)
		}
	}
	return b.String()
}
