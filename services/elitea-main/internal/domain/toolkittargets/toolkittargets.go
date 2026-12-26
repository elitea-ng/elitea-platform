// Package toolkittargets is the allowed-targets list of a toolkit (ADR-0044
// amendment 2): the repositories or projects a toolkit may reach inside what
// its credential can reach. An absent or empty list means no restriction on
// top of the credential, as before the list existed.
//
// The list lives in the toolkit's settings under SettingKey. This package
// reads it, checks its form for each family, and answers the two questions the
// rest of Main asks: is a default target inside the list (the save check), and
// what is the list of a toolkit (the delegation grant). The worker has the
// same rules in libs/rust/agent-runtime/src/toolkits/target_scope.rs; both
// sides run the cases of libs/proto/contracts/toolkit-target-cases-v1.json.
//
// The values are names and numbers of the provider (a repository name, an
// Azure DevOps project, a qTest project number). They are not platform object
// ids: id_columns.json says so for the settings path.
package toolkittargets

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/rustonly"
)

// SettingKey is the settings key that holds the list.
const SettingKey = "allowed_targets"

// The bounds of a list and of one entry. A list past them is refused at save
// and never read whole by the worker.
const (
	MaxTargets     = 256
	MaxTargetBytes = 256
)

// Any is the name the list of a toolkit with no restriction is shown by.
const Any = "*"

// ErrInvalid is a list that is not in the form its family reads.
var ErrInvalid = errors.New("toolkit targets: the allowed-targets list is not valid")

// kind is the form of the entries of a family.
type kind int

const (
	ownerAndName         kind = iota + 1 // owner/name or owner/*
	projectOnly                          // an Azure DevOps project
	projectAndRepository                 // an Azure DevOps project, or project/repository
	numbers                              // qTest project numbers
)

var families = map[string]kind{
	"github":     ownerAndName,
	"bitbucket":  ownerAndName,
	"ado_boards": projectOnly,
	"ado_plans":  projectOnly,
	"ado_wiki":   projectOnly,
	"ado_repos":  projectAndRepository,
	"qtest":      numbers,
}

// HasTargets reports whether the toolkit type has an allowed-targets list.
func HasTargets(toolkitType string) bool {
	_, ok := families[toolkitType]
	return ok
}

// WriteCapable reports whether a toolkit type with a list has at least one tool
// of a write category: any category but read (write, delete, external send,
// payment, code execution). The tools are the ones the category contract names
// for the type and the ones only the Rust worker serves; a tool in neither is
// `write` by default, and so is a type with no known tool. It reads the
// contract, so a family changes class when the contract changes and no list
// of families can drift.
func WriteCapable(toolkitType string) bool {
	if !HasTargets(toolkitType) {
		return false
	}
	names := toolcategory.DeclaredTools(toolkitType)
	for name := range rustonly.ToolNames()[toolkitType] {
		names = append(names, name)
	}
	return anyWrite(names, func(tool string) toolcategory.Category {
		return toolcategory.Of(toolkitType, tool)
	})
}

func anyWrite(tools []string, categoryOf func(string) toolcategory.Category) bool {
	if len(tools) == 0 {
		return true
	}
	for _, tool := range tools {
		if categoryOf(tool) != toolcategory.Read {
			return true
		}
	}
	return false
}

// MissingRequired reports whether a toolkit of this type and settings has no
// list although its family can write: the case `toolkit_target_scope:
// required` refuses at save. A list that cannot be read is not judged here (the
// form check refuses it first).
func MissingRequired(toolkitType string, settings map[string]any) bool {
	if !WriteCapable(toolkitType) {
		return false
	}
	list, err := Parse(toolkitType, settings)
	return err == nil && len(list) == 0
}

// Types lists the toolkit types that have a list, sorted.
func Types() []string {
	out := make([]string, 0, len(families))
	for name := range families {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Parse reads the list of a toolkit's settings: the entries in canonical form,
// de-duplicated and sorted. A type with no list, an absent key, null and an
// empty array all give an empty list, which is "no restriction". A list that
// is not an array, or has an entry the family does not read, is ErrInvalid.
func Parse(toolkitType string, settings map[string]any) ([]string, error) {
	form, ok := families[toolkitType]
	if !ok {
		return nil, nil
	}
	raw, present := settings[SettingKey]
	if !present || raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		if strs, isStrings := raw.([]string); isStrings {
			items = make([]any, len(strs))
			for i, text := range strs {
				items[i] = text
			}
		} else {
			return nil, fmt.Errorf("%w: it is not a list", ErrInvalid)
		}
	}
	if len(items) > MaxTargets {
		return nil, fmt.Errorf("%w: it holds more than %d entries", ErrInvalid, MaxTargets)
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for index, item := range items {
		entry, err := entryText(toolkitType, form, item)
		if err != nil {
			return nil, fmt.Errorf("%w: entry %d is not in the form of this toolkit", ErrInvalid, index+1)
		}
		key := strings.ToLower(entry)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, entry)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// entryText is one entry in canonical form, or an error when its family does
// not read it.
func entryText(toolkitType string, form kind, item any) (string, error) {
	if form == numbers {
		number, err := projectNumber(item)
		if err != nil {
			return "", err
		}
		return strconv.FormatInt(number, 10), nil
	}
	text, ok := item.(string)
	if !ok {
		return "", ErrInvalid
	}
	text = strings.TrimSpace(text)
	if text == "" || len(text) > MaxTargetBytes {
		return "", ErrInvalid
	}
	for _, r := range text {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return "", ErrInvalid
		}
	}
	parts := strings.Split(text, "/")
	switch form {
	case ownerAndName:
		if len(parts) != 2 || !segment(toolkitType, parts[0]) ||
			(parts[1] != "*" && !segment(toolkitType, parts[1])) {
			return "", ErrInvalid
		}
	case projectOnly:
		if len(parts) != 1 || !projectName(parts[0]) {
			return "", ErrInvalid
		}
	case projectAndRepository:
		if len(parts) > 2 {
			return "", ErrInvalid
		}
		for _, part := range parts {
			if !projectName(part) {
				return "", ErrInvalid
			}
		}
	}
	return text, nil
}

// segment is an owner, workspace, project key or repository name: letters,
// digits and . _ - (and ~ for Bitbucket, whose Cloud workspace may also be a
// {uuid}), not "." or "..".
func segment(toolkitType, value string) bool {
	if value == "" || value == "." || value == ".." || len(value) > MaxTargetBytes {
		return false
	}
	bitbucket := toolkitType == "bitbucket"
	if inner, braced := strings.CutPrefix(value, "{"); braced && bitbucket {
		inner, closed := strings.CutSuffix(inner, "}")
		return closed && inner != "" && strings.Trim(inner, "0123456789abcdefABCDEF-") == ""
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '.', c == '_', c == '-', bitbucket && c == '~':
		default:
			return false
		}
	}
	return true
}

// projectName is an Azure DevOps project or repository name. They may hold
// spaces and non-ASCII letters, never the wildcard.
func projectName(value string) bool {
	return value != "" && !strings.ContainsRune(value, '*') && strings.TrimSpace(value) == value
}

// projectNumber reads a qTest project number from a JSON number or a decimal
// string.
func projectNumber(item any) (int64, error) {
	var number int64
	switch value := item.(type) {
	case float64:
		if value != math.Trunc(value) || value > 1<<53 {
			return 0, ErrInvalid
		}
		number = int64(value)
	case int:
		number = int64(value)
	case int64:
		number = value
	case json.Number:
		parsed, err := strconv.ParseInt(value.String(), 10, 64)
		if err != nil {
			return 0, ErrInvalid
		}
		number = parsed
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return 0, ErrInvalid
		}
		number = parsed
	default:
		return 0, ErrInvalid
	}
	if number <= 0 {
		return 0, ErrInvalid
	}
	return number, nil
}

// Covers reports whether an entry of a list covers a target. The comparison
// ignores case. An entry covers itself, the targets below it (the Azure DevOps
// project `p` covers `p/r`) and, written `owner/*`, every repository of the
// owner.
func Covers(entry, target string) bool {
	entry, target = strings.ToLower(entry), strings.ToLower(target)
	switch {
	case entry == target:
		return true
	case strings.HasSuffix(entry, "/*"):
		// The owner's repositories, not a path below one.
		rest, found := strings.CutPrefix(target, strings.TrimSuffix(entry, "*"))
		return found && !strings.Contains(rest, "/")
	}
	return strings.HasPrefix(target, entry+"/")
}

// Allows reports whether a list allows a target. An empty list allows
// everything.
func Allows(list []string, target string) bool {
	if len(list) == 0 {
		return true
	}
	for _, entry := range list {
		if Covers(entry, target) {
			return true
		}
	}
	return false
}

// Default is the target a toolkit's own settings name, when they name a whole
// one: GitHub's `repository`, Bitbucket's project and repository, Azure
// DevOps Repos' project and repository, the project of the other Azure DevOps
// toolkits, qTest's project number. A setting left out, or a form this cannot
// read, gives false: there is no default to check.
func Default(toolkitType string, settings map[string]any) (string, bool) {
	text := func(key string) string {
		value, _ := settings[key].(string)
		return strings.TrimSpace(value)
	}
	switch toolkitType {
	case "github":
		return GitHubRepository(text("repository"))
	case "bitbucket":
		project, repository := text("project"), text("repository")
		if project == "" || repository == "" {
			return "", false
		}
		return project + "/" + repository, true
	case "ado_repos":
		project, repository := text("project"), text("repository_id")
		if project == "" || repository == "" {
			return "", false
		}
		return project + "/" + repository, true
	case "ado_boards", "ado_plans", "ado_wiki":
		project := text("project")
		return project, project != ""
	case "qtest":
		number, err := projectNumber(settings["qtest_project_id"])
		if err != nil {
			return "", false
		}
		return strconv.FormatInt(number, 10), true
	}
	return "", false
}

// GitHubRepository is `owner/name` of a GitHub toolkit's `repository`
// setting, which may also be written as the repository's web or git URL (the
// worker reads the same three forms).
func GitHubRepository(value string) (string, bool) {
	value = strings.TrimSpace(value)
	switch {
	case strings.HasPrefix(value, "http://"), strings.HasPrefix(value, "https://"):
		parsed, err := url.Parse(value)
		if err != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return "", false
		}
		var segments []string
		for _, part := range strings.Split(parsed.Path, "/") {
			if part != "" {
				segments = append(segments, part)
			}
		}
		if len(segments) != 2 {
			return "", false
		}
		value = segments[0] + "/" + segments[1]
	case strings.HasPrefix(value, "git@"):
		_, path, found := strings.Cut(strings.TrimPrefix(value, "git@"), ":")
		if !found {
			return "", false
		}
		value = path
	}
	value = strings.TrimSuffix(value, ".git")
	parts := strings.Split(value, "/")
	if len(parts) != 2 || !segment("github", parts[0]) || !segment("github", parts[1]) {
		return "", false
	}
	return value, true
}

// DefaultOutside reports whether the settings name a default target and a
// non-empty list that does not allow it. It is the save check: a toolkit whose
// own default is outside its list would refuse its own default call.
func DefaultOutside(toolkitType string, settings map[string]any, list []string) bool {
	if len(list) == 0 {
		return false
	}
	target, ok := Default(toolkitType, settings)
	return ok && !Allows(list, target)
}

// WithTarget returns a copy of the settings that name target as the toolkit's
// own default, in the keys Default reads. It is how a run is held to the
// target its index stored: the toolkit's own settings are not changed, only
// the copy that is frozen for the run. The bool is false when the type has no
// targets or the target is not in its form; the settings are then returned
// unchanged.
func WithTarget(toolkitType string, settings map[string]any, target string) (map[string]any, bool) {
	out := make(map[string]any, len(settings)+2)
	for key, value := range settings {
		out[key] = value
	}
	switch toolkitType {
	case "github":
		if _, ok := GitHubRepository(target); !ok {
			return settings, false
		}
		out["repository"] = target
	case "bitbucket", "ado_repos":
		first, second, found := strings.Cut(target, "/")
		if !found || first == "" || second == "" || strings.Contains(second, "/") {
			return settings, false
		}
		out["project"] = first
		if toolkitType == "ado_repos" {
			out["repository_id"] = second
		} else {
			out["repository"] = second
		}
	case "ado_boards", "ado_plans", "ado_wiki":
		if target == "" || strings.Contains(target, "/") {
			return settings, false
		}
		out["project"] = target
	case "qtest":
		number, err := strconv.ParseInt(target, 10, 64)
		if err != nil || number <= 0 {
			return settings, false
		}
		// The same JSON type the toolkit stored: the worker reads both.
		if _, text := settings["qtest_project_id"].(string); text {
			out["qtest_project_id"] = target
		} else {
			out["qtest_project_id"] = number
		}
	default:
		return settings, false
	}
	return out, true
}

// branchSettings is the settings key of the branch a code family indexes when
// the run names none.
var branchSettings = map[string]string{
	"github":    "active_branch",
	"bitbucket": "branch",
	"ado_repos": "active_branch",
}

// Branch is the branch an index run of a code family reads: the `branch`
// argument of the run, else the branch of the toolkit's own settings. It is
// empty for a family with no branch and when neither names one.
func Branch(toolkitType string, settings, arguments map[string]any) string {
	key, ok := branchSettings[toolkitType]
	if !ok {
		return ""
	}
	if text, isText := arguments["branch"].(string); isText && strings.TrimSpace(text) != "" {
		return strings.TrimSpace(text)
	}
	text, _ := settings[key].(string)
	return strings.TrimSpace(text)
}
