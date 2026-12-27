// Package projectskills holds the agent version setting "Use project skills"
// (ADR-0050 amendment 3, decision 3; issue 3642).
//
// With it on, an agent chat turn may get the skill catalogue: the project
// skills the person the turn runs for can read, which the model lists with
// list_skills and loads with load_skill. The conversation setting "Let the
// model use project skills" must be on too.
//
// The value is the version meta key use_project_skills. A version without the
// key has it off: every version saved before the amendment, and every draft
// made from one, because a new draft copies its source's meta. Only a new
// agent's first draft is given the key, set to true. A republish, a promotion
// and the demotion publish path copy meta from the source and never add the
// key, so they never turn it on. It is part of the version's meta, so the
// version revision (ADR-0040) shows it.
package projectskills

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// MetaKey is the version meta key of "Use project skills".
const MetaKey = "use_project_skills"

// ErrNotBoolean refuses a meta.use_project_skills that is not true or false.
var ErrNotBoolean = errors.New("meta.use_project_skills must be true or false")

// Enabled reads the setting from a version meta: true only when the key holds
// true.
func Enabled(meta map[string]any) bool {
	on, _ := meta[MetaKey].(bool)
	return on
}

// Check refuses a meta whose use_project_skills is present and not a boolean.
func Check(meta map[string]any) error {
	raw, present := meta[MetaKey]
	if !present {
		return nil
	}
	if _, ok := raw.(bool); !ok {
		return ErrNotBoolean
	}
	return nil
}

// DefaultNew sets the setting on for a new agent's first draft, unless the
// body stated it.
func DefaultNew(meta map[string]any) {
	if meta == nil {
		return
	}
	if _, stated := meta[MetaKey]; !stated {
		meta[MetaKey] = true
	}
}

const (
	// SearchMaxHits is how many skills one search answers (#3656). The worker
	// ranks them and holds its own answer to 50 entries and 16 KiB.
	SearchMaxHits = 200
	// SearchScanCap is how many matching skills one search reads before it
	// stops and says the count is "at least".
	SearchScanCap = 1000
	// SearchMaxQueryBytes bounds the query text.
	SearchMaxQueryBytes = 256
	// searchMaxTerms bounds the words one query is matched by.
	searchMaxTerms = 12
	// searchMinTermRunes is the shortest word that matches by itself.
	searchMinTermRunes = 3
)

// SearchHit is one skill a search answers: what list_skills shows of a
// readable, trusted skill.
type SearchHit struct {
	SkillID      objectids.SkillID
	VersionID    objectids.SkillVersionID
	Name         string
	Description  string
	ArgumentHint string
}

// SearchResult is the answer of one search.
type SearchResult struct {
	// Hits are at most SearchMaxHits skills, oldest first.
	Hits []SearchHit
	// Total is how many skills matched: all of them, or, when Capped, at
	// least this many.
	Total  int
	Capped bool
}

// searchStopWords are words too common to tell one skill from another. The
// worker's list_skills ranking keeps the same list.
var searchStopWords = map[string]bool{
	"about": true, "and": true, "for": true, "from": true, "please": true,
	"project": true, "skill": true, "skills": true, "that": true, "the": true,
	"this": true, "use": true, "using": true, "with": true,
}

// SearchTerms are the words a query is matched by: lowercased letters and
// digits of at least three characters, without the stop words, once each.
func SearchTerms(query string) []string {
	words := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	terms := make([]string, 0, len(words))
	seen := make(map[string]bool, len(words))
	for _, word := range words {
		if utf8.RuneCountInString(word) < searchMinTermRunes || searchStopWords[word] || seen[word] {
			continue
		}
		seen[word] = true
		terms = append(terms, word)
		if len(terms) == searchMaxTerms {
			break
		}
	}
	return terms
}
