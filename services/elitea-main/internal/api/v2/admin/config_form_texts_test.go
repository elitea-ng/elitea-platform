package admin

import (
	"regexp"
	"strings"
	"testing"
)

var sentenceEnd = regexp.MustCompile(`[.!?]\s+["A-Z]`)

func sentenceCount(text string) int { return 1 + len(sentenceEnd.FindAllString(text, -1)) }

// Every field the page serves has its text in config_form_texts.go, and every
// text follows the rules written there.
func TestFormTextsFollowTheRules(t *testing.T) {
	t.Parallel()
	for _, section := range configSections() {
		id, _ := section["id"].(string)
		title, _ := section["title"].(string)
		text, ok := formTexts[id]
		if !ok {
			t.Errorf("section %q has no entry in formTexts", id)
			continue
		}
		if n := sentenceCount(text.description); n > 2 {
			t.Errorf("section %q description has %d sentences", id, n)
		}
		fields, _ := section["fields"].([]map[string]any)
		seen := map[string]bool{}
		for _, field := range fields {
			key, _ := field["key"].(string)
			seen[key] = true
			ft, found := text.fields[key]
			if !found {
				t.Errorf("section %q field %q has no entry in formTexts", id, key)
				continue
			}
			if field["title"] != ft.title || field["description"] != ft.description {
				t.Errorf("section %q field %q does not carry its text", id, key)
			}
			if words := len(strings.Fields(ft.title)); words < 1 || words > 4 {
				t.Errorf("section %q field %q label %q has %d words", id, key, ft.title, words)
			}
			if strings.HasPrefix(strings.ToLower(ft.title), strings.ToLower(title)+" ") {
				t.Errorf("section %q field %q label repeats the section title", id, key)
			}
			if n := sentenceCount(ft.description); n > 2 {
				t.Errorf("section %q field %q help has %d sentences", id, key, n)
			}
			for _, banned := range []string{"`", "map of", "key '", "Not in force"} {
				if strings.Contains(ft.description, banned) {
					t.Errorf("section %q field %q help contains %q", id, key, banned)
				}
			}
			if len(fields) > 5 && ft.group == "" {
				t.Errorf("section %q has more than five fields and field %q has no group", id, key)
			}
		}
		for key := range text.fields {
			if !seen[key] {
				t.Errorf("formTexts has %q for section %q, which has no such field", key, id)
			}
		}
	}
}

func enumValues(raw any) []string {
	switch values := raw.(type) {
	case []string:
		return values
	case []any:
		out := make([]string, 0, len(values))
		for _, value := range values {
			if text, ok := value.(string); ok {
				out = append(out, text)
			}
		}
		return out
	}
	return nil
}

// A field whose values come from a closed set names every value, so the form
// never shows the stored word; the names only name values the set holds.
func TestClosedSetsNameEveryValue(t *testing.T) {
	t.Parallel()
	named := map[string]bool{}
	for _, section := range configSections() {
		id, _ := section["id"].(string)
		fields, _ := section["fields"].([]map[string]any)
		for _, field := range fields {
			key, _ := field["key"].(string)
			values := enumValues(field["enum"])
			if items, ok := field["items"].(map[string]any); ok && len(values) == 0 {
				values = enumValues(items["enum"])
			}
			if len(values) == 0 {
				continue
			}
			named[id+"."+key] = true
			choice, ok := formChoices[id+"."+key]
			if !ok {
				if id+"."+key != "ai_disclosure.opt_out_toolkit_types" {
					t.Errorf("%s.%s draws from a closed set and names none of its values", id, key)
				}
				continue
			}
			for _, value := range values {
				if _, found := choice.labels[value]; !found {
					t.Errorf("%s.%s does not name the value %q", id, key, value)
				}
			}
			for value := range choice.locked {
				if _, found := choice.labels[value]; !found {
					t.Errorf("%s.%s locks the value %q, which it does not name", id, key, value)
				}
			}
		}
	}
	for key := range formChoices {
		if !named[key] {
			t.Errorf("formChoices names %q, which is not a closed set of a section", key)
		}
	}
}

// The help of a field with a closed set speaks the shown names. It does not use
// a stored word that the form shows as something else (the text would name a
// choice the person cannot find).
func TestHelpUsesTheShownNames(t *testing.T) {
	t.Parallel()
	for _, section := range configSections() {
		id, _ := section["id"].(string)
		fields, _ := section["fields"].([]map[string]any)
		for _, field := range fields {
			key, _ := field["key"].(string)
			choice, ok := formChoices[id+"."+key]
			if !ok {
				continue
			}
			help, _ := field["description"].(string)
			rest := help
			for _, label := range choice.labels {
				rest = regexp.MustCompile(`(?i)`+regexp.QuoteMeta(label)).ReplaceAllString(rest, " ")
			}
			for value, label := range choice.labels {
				words := strings.NewReplacer("_", " ", "-", " ").Replace(strings.ToLower(value))
				if strings.Contains(strings.ToLower(strings.ReplaceAll(label, "-", " ")), words) {
					continue
				}
				pattern := regexp.MustCompile(`(?i)(^|[^A-Za-z])` + strings.NewReplacer(" ", `[_ -]`).Replace(regexp.QuoteMeta(words)) + `([^A-Za-z]|$)`)
				if pattern.MatchString(rest) {
					t.Errorf("%s.%s help names the stored word %q, which the form shows as %q", id, key, value, label)
				}
			}
		}
	}
}

// The circuit breaker's limits are one table: a row for each rule, a column for
// each risk tier, the help of a rule on its row, and no note that 0 turns a
// rule off over the choice row.
func TestCircuitBreakerIsOneTable(t *testing.T) {
	t.Parallel()
	for _, section := range configSections() {
		if section["id"] != "circuit_breaker" {
			continue
		}
		fields, _ := section["fields"].([]map[string]any)
		cells := 0
		for _, field := range fields {
			table, ok := field["table"].(map[string]any)
			if !ok {
				continue
			}
			cells++
			if table["name"] != "Limits by risk tier" || table["row"] == "" || table["column"] == "" {
				t.Errorf("field %v has an incomplete table entry %v", field["key"], table)
			}
			if help, _ := table["help"].(string); help == "" {
				t.Errorf("field %v: its rule has no help line", field["key"])
			}
			if _, has := table["note"]; has {
				t.Errorf("field %v carries a table note, which would stand over the choice row", field["key"])
			}
		}
		if want := len(circuitBreakerRows) * len(riskTiers); cells != want {
			t.Errorf("the circuit breaker table has %d cells, want %d", cells, want)
		}
		return
	}
	t.Fatal("no circuit_breaker section")
}

// Configuration lists its sections in the order people use them.
func TestConfigurationOrder(t *testing.T) {
	t.Parallel()
	var seen []string
	for _, section := range configSections() {
		id, _ := section["id"].(string)
		for _, want := range configurationOrder {
			if id == want {
				seen = append(seen, id)
			}
		}
	}
	if strings.Join(seen, ",") != strings.Join(configurationOrder, ",") {
		t.Errorf("configuration sections come as %v, want %v", seen, configurationOrder)
	}
}
