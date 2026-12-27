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
