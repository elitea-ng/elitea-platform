// Package toolcategory is the ADR-0041 tool category (decision 5): what a
// tool does, for the approval policy. There is one definition of the
// category set (Category) and one declaration of the built-in tools'
// categories: the shared contract libs/proto/contracts/tool-categories-v1.json.
// The Rust worker compiles that file in (agent-runtime tool_category.rs);
// this package embeds a copy that TestContractCopyIsCurrent holds equal to
// it, because a Go module cannot embed a file outside its own directory.
//
// A tool that the contract does not list is `write`. That is safe (a write
// needs an approval wherever a write does) but noisy, so a toolkit port
// declares its tools in the contract.
//
// The contract also lists, per toolkit type, the tools that stay undeclared on
// purpose (`asks_by_design`, ADR-0080): a tool that notifies people, publishes,
// removes something, takes a raw request or calls a model. The list is data;
// no approval decision reads it, and a test fails when a served tool is
// neither declared nor on it.
package toolcategory

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// Category is an ADR-0041 tool category.
type Category string

const (
	Read          Category = "read"
	Write         Category = "write"
	Delete        Category = "delete"
	ExternalSend  Category = "external_send"
	Payment       Category = "payment"
	CodeExecution Category = "code_execution"
)

// All lists the categories in the ADR's order.
var All = []Category{Read, Write, Delete, ExternalSend, Payment, CodeExecution}

// Default is the category of a tool that declares none.
const Default = Write

// Valid reports whether c is a known category.
func (c Category) Valid() bool {
	for _, known := range All {
		if c == known {
			return true
		}
	}
	return false
}

// Strings lists the category names in the ADR's order.
func Strings() []string {
	out := make([]string, 0, len(All))
	for _, category := range All {
		out = append(out, string(category))
	}
	return out
}

//go:embed tool-categories-v1.json
var contractJSON []byte

// ContractJSON is the embedded copy of the shared contract.
func ContractJSON() []byte { return append([]byte(nil), contractJSON...) }

type contract struct {
	Contract        string                         `json:"contract"`
	Categories      []Category                     `json:"categories"`
	DefaultCategory Category                       `json:"default_category"`
	Toolkits        map[string]map[string]Category `json:"toolkits"`
	AsksByDesign    map[string][]string            `json:"asks_by_design"`
}

// declared maps a canonical toolkit type to its tools' categories, by
// canonical tool name.
var declared = mustLoad(contractJSON)

func mustLoad(raw []byte) map[string]map[string]Category {
	declarations, err := load(raw)
	if err != nil {
		panic(err)
	}
	return declarations
}

func load(raw []byte) (map[string]map[string]Category, error) {
	var document contract
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("toolcategory: the contract does not decode: %w", err)
	}
	if document.Contract != "elitea.tool-categories.v1" || document.DefaultCategory != Default {
		return nil, fmt.Errorf("toolcategory: the contract is %q with default %q", document.Contract, document.DefaultCategory)
	}
	out := make(map[string]map[string]Category, len(document.Toolkits))
	for toolkit, tools := range document.Toolkits {
		key := CanonicalKey(toolkit)
		if key == "" || out[key] != nil {
			return nil, fmt.Errorf("toolcategory: toolkit %q is empty or listed twice", toolkit)
		}
		entries := make(map[string]Category, len(tools))
		for tool, category := range tools {
			name := CanonicalKey(tool)
			if name == "" || !category.Valid() {
				return nil, fmt.Errorf("toolcategory: %s.%s has category %q", toolkit, tool, category)
			}
			if _, twice := entries[name]; twice {
				return nil, fmt.Errorf("toolcategory: %s.%s is listed twice", toolkit, tool)
			}
			entries[name] = category
		}
		out[key] = entries
	}
	if _, err := loadAsksByDesign(document.AsksByDesign, out); err != nil {
		return nil, err
	}
	return out, nil
}

// loadAsksByDesign checks the list of tools that stay undeclared on purpose
// and answers it by canonical toolkit type and tool name: a toolkit type is
// listed once, a tool once, and no tool is also declared.
func loadAsksByDesign(listed map[string][]string, declarations map[string]map[string]Category) (map[string]map[string]bool, error) {
	out := make(map[string]map[string]bool, len(listed))
	for toolkit, tools := range listed {
		key := CanonicalKey(toolkit)
		if key == "" || out[key] != nil {
			return nil, fmt.Errorf("toolcategory: asks_by_design lists toolkit %q empty or twice", toolkit)
		}
		entries := make(map[string]bool, len(tools))
		for _, tool := range tools {
			name := CanonicalKey(tool)
			if name == "" || entries[name] {
				return nil, fmt.Errorf("toolcategory: asks_by_design lists %s.%s empty or twice", toolkit, tool)
			}
			if _, isDeclared := declarations[key][name]; isDeclared {
				return nil, fmt.Errorf("toolcategory: %s.%s is both declared and in asks_by_design", toolkit, tool)
			}
			entries[name] = true
		}
		out[key] = entries
	}
	return out, nil
}

// CanonicalKey is the guardrails match key: lower case, letters and digits
// only. Toolkit types and tool names are compared on it, as the sensitive
// tool rules are.
func CanonicalKey(value string) string {
	var builder strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(value)) {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

// storedTypes maps a stored toolkit type to the type the contract lists.
var storedTypes = map[string]string{"k8s": "kubernetes"}

// Of answers the declared category of a built-in tool, or Default. A tool
// name with a routing prefix (`toolkit___tool`, `server:tool`) is matched
// as the worker matches sensitive tools: the whole name first, then the
// name with each prefix removed.
func Of(toolkitType, toolName string) Category {
	category, _ := lookup(toolkitType, toolName)
	return category
}

// Declared answers whether the contract lists the tool.
func Declared(toolkitType, toolName string) bool {
	_, ok := lookup(toolkitType, toolName)
	return ok
}

func lookup(toolkitType, toolName string) (Category, bool) {
	key := CanonicalKey(toolkitType)
	if alias, ok := storedTypes[key]; ok {
		key = alias
	}
	tools := declared[key]
	if tools == nil {
		return Default, false
	}
	current := strings.ToLower(strings.TrimSpace(toolName))
	for current != "" {
		if category, ok := tools[CanonicalKey(current)]; ok {
			return category, true
		}
		reduced := current
		if _, suffix, found := strings.Cut(reduced, "___"); found {
			reduced = strings.TrimSpace(suffix)
		}
		if _, suffix, found := strings.Cut(reduced, ":"); found {
			reduced = strings.TrimSpace(suffix)
		}
		if reduced == "" || reduced == current {
			break
		}
		current = reduced
	}
	return Default, false
}

// asksByDesign maps a canonical toolkit type to the canonical names of its
// tools that stay undeclared on purpose.
var asksByDesign = mustLoadAsks(contractJSON)

func mustLoadAsks(raw []byte) map[string]map[string]bool {
	var document contract
	if err := json.Unmarshal(raw, &document); err != nil {
		panic(err)
	}
	asks, err := loadAsksByDesign(document.AsksByDesign, declared)
	if err != nil {
		panic(err)
	}
	return asks
}

// AsksByDesign answers whether the contract lists the tool as one that stays
// undeclared on purpose: it notifies people, publishes, removes something,
// takes a raw request or calls a model. It is data only: the tool is still
// `write` for the approval policy, and no decision reads this answer. A tool
// name with a routing prefix is matched as Of matches it.
func AsksByDesign(toolkitType, toolName string) bool {
	key := CanonicalKey(toolkitType)
	if alias, ok := storedTypes[key]; ok {
		key = alias
	}
	tools := asksByDesign[key]
	if tools == nil {
		return false
	}
	current := strings.ToLower(strings.TrimSpace(toolName))
	for current != "" {
		if tools[CanonicalKey(current)] {
			return true
		}
		reduced := current
		if _, suffix, found := strings.Cut(reduced, "___"); found {
			reduced = strings.TrimSpace(suffix)
		}
		if _, suffix, found := strings.Cut(reduced, ":"); found {
			reduced = strings.TrimSpace(suffix)
		}
		if reduced == "" || reduced == current {
			break
		}
		current = reduced
	}
	return false
}

// Parse answers the category a value names, and whether it names one.
func Parse(value string) (Category, bool) {
	category := Category(strings.TrimSpace(value))
	return category, category.Valid()
}

// declaredNames maps a canonical toolkit type to the tool names the contract
// lists for it, as written there and sorted.
var declaredNames = mustLoadNames(contractJSON)

func mustLoadNames(raw []byte) map[string][]string {
	var document contract
	if err := json.Unmarshal(raw, &document); err != nil {
		panic(err)
	}
	out := make(map[string][]string, len(document.Toolkits))
	for toolkit, tools := range document.Toolkits {
		names := make([]string, 0, len(tools))
		for name := range tools {
			names = append(names, name)
		}
		sort.Strings(names)
		out[CanonicalKey(toolkit)] = names
	}
	return out
}

// DeclaredTools lists the tools the contract names for a toolkit type, as the
// contract writes them. A type the contract does not list answers nothing: its
// tools are not known here.
func DeclaredTools(toolkitType string) []string {
	key := CanonicalKey(toolkitType)
	if alias, ok := storedTypes[key]; ok {
		key = alias
	}
	return append([]string(nil), declaredNames[key]...)
}
