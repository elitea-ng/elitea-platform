package agentexecution

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits of the governed search (ADR-0080): the search by words that the modes
// after legacy use.
const (
	// GovernedSearchRows is the most rows one search answers.
	GovernedSearchRows = 8
	// GovernedSearchBytes is the most bytes of the rows as the model reads them.
	GovernedSearchBytes = 2 * 1024
	// MaxSearchTerms and MaxSearchTermRunes bound the query, which is text a
	// model wrote. Words after the last one are left out.
	MaxSearchTerms     = 16
	MaxSearchTermRunes = 64
	// maxSearchQueryRunes is the most of the query that is read at all.
	maxSearchQueryRunes = 1024

	// SimilarWordRunes: two words are similar when they begin with the same
	// SimilarWordRunes letters or more, and with 60% or more of the shorter
	// word. That is one rule for the forms of a word and for compounds that
	// begin with it, in any language that writes words with spaces and with no
	// dictionary. With five letters "colleague" and "collects" were similar.
	SimilarWordRunes = 6
	// similarWordsMark starts the line of a row that has only similar words, so
	// that a loose match is not taken for a fit.
	similarWordsMark = "Similar words only."

	// ProjectNamesShown is the most names in the note of a search that found
	// nothing, and projectNamesBytes the most bytes they take together.
	ProjectNamesShown = 20
	projectNamesBytes = 1000
)

// projectNameRunes are the lengths a name of the note is cut to, the longest
// that fits projectNamesBytes first.
var projectNameRunes = [...]int{60, 40, 25}

// governedSummaryRunes are the lengths a row's line is cut to, the longest that
// fits GovernedSearchBytes first: a short line for each of 8 items helps more
// than a long one for 4.
var governedSummaryRunes = [...]int{MaxCapabilitySummaryChars, 120, 80, 40, 0}

// SearchTerms reads a query as words: runs of letters, digits and combining
// marks, in lower case, each once, at most MaxSearchTerms. The end of a longer
// word is cut (one letter from five, two from seven) because every word is
// matched as the start of a word: "invoices" then finds "Invoice Checker" and
// "classify" finds "Classifier", in any language and with no dictionary. A
// single ASCII letter or digit says nothing and is dropped unless the query has
// nothing else. Any input is valid; one with no word gives no term.
func SearchTerms(query string) []string {
	words := queryWords(query)
	terms := distinctTerms(words, cutWordEnding, func(word string) bool { return len(word) > 1 })
	if len(terms) == 0 {
		terms = distinctTerms(words, cutWordEnding, func(string) bool { return true })
	}
	return terms
}

// SimilarWords are the whole words of a query for the second pass of the
// search: the ones with SimilarWordRunes letters or more, each once, at most
// MaxSearchTerms.
func SimilarWords(query string) []string {
	return distinctTerms(queryWords(query), func(word string) string { return word },
		func(word string) bool { return utf8.RuneCountInString(word) >= SimilarWordRunes })
}

func queryWords(query string) []string {
	return strings.FieldsFunc(strings.ToLower(truncateUTF8Runes(query, maxSearchQueryRunes)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
}

func distinctTerms(words []string, cut func(string) string, keep func(string) bool) []string {
	seen := make(map[string]struct{}, len(words))
	terms := make([]string, 0, min(len(words), MaxSearchTerms))
	for _, word := range words {
		if len(terms) == MaxSearchTerms {
			break
		}
		if !keep(word) {
			continue
		}
		term := cut(truncateUTF8Runes(word, MaxSearchTermRunes))
		if _, ok := seen[term]; ok {
			continue
		}
		seen[term] = struct{}{}
		terms = append(terms, term)
	}
	return terms
}

func cutWordEnding(word string) string {
	switch runes := utf8.RuneCountInString(word); {
	case runes >= 7:
		return truncateUTF8Runes(word, runes-2)
	case runes >= 5:
		return truncateUTF8Runes(word, runes-1)
	default:
		return word
	}
}

// governedSearchRow is one row as the model reads it.
type governedSearchRow struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Summary string `json:"summary,omitempty"`
	Trust   string `json:"trust,omitempty"`
}

// boundSearchRows makes the rows fit GovernedSearchRows and
// GovernedSearchBytes. A row carries what a pick needs, so the tags, which the
// search has used already, are left out. The worker keeps the version for the
// launch and does not show it, so it does not count. Lines are shortened before
// rows are dropped.
func boundSearchRows(items []CapabilityEntry) []CapabilityEntry {
	items = items[:min(len(items), GovernedSearchRows)]
	rows := make([]CapabilityEntry, len(items))
	for _, runes := range governedSummaryRunes {
		for i, item := range items {
			line := truncateUTF8Runes(oneLine(item.Summary), runes)
			if item.Kind == "toolkit" {
				line = strings.TrimSuffix(toolkitEntryKind(item)+": "+line, ": ")
			}
			rows[i] = CapabilityEntry{
				ID: item.ID, VersionID: item.VersionID, Kind: item.Kind, Name: item.Name,
				Summary: line, Trust: item.Trust,
			}
			if item.Similar {
				rows[i].Summary = strings.TrimSpace(similarWordsMark + " " + rows[i].Summary)
			}
		}
		if searchRowsBytes(rows) <= GovernedSearchBytes {
			return rows
		}
	}
	for len(rows) > 0 && searchRowsBytes(rows) > GovernedSearchBytes {
		rows = rows[:len(rows)-1]
	}
	return rows
}

// nothingFoundNote tells the model what the project has when a search found
// nothing: a model that searched in another language than the names are written
// in sees that. It is empty for a project with no item. kinds names what is
// counted.
func nothingFoundNote(items int, names []string, kinds string) string {
	if items == 0 {
		return ""
	}
	var shown []string
	for _, runes := range projectNameRunes {
		shown = shown[:0]
		for _, name := range names {
			shown = append(shown, truncateUTF8Runes(oneLine(name), runes))
		}
		if len(strings.Join(shown, "; ")) <= projectNamesBytes {
			break
		}
	}
	for len(strings.Join(shown, "; ")) > projectNamesBytes {
		shown = shown[:len(shown)-1]
	}
	return fmt.Sprintf("Nothing has these words or similar ones. If you have not done so, search with the words of the request as the person wrote them, or in the language of these names. The project has %d %s, for example: %s",
		items, kinds, strings.Join(shown, "; "))
}

func searchRowsBytes(rows []CapabilityEntry) int {
	shown := make([]governedSearchRow, 0, len(rows))
	for _, row := range rows {
		trust := ""
		if row.Trust == "untrusted" {
			trust = row.Trust
		}
		shown = append(shown, governedSearchRow{
			ID: row.ID.String(), Kind: row.Kind, Name: escapeCapabilityText(row.Name),
			Summary: escapeCapabilityText(row.Summary), Trust: trust,
		})
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(shown); err != nil {
		return GovernedSearchBytes + 1
	}
	return out.Len()
}

// capabilityTextEscaper escapes as the worker does (escape_xml_text), so a name
// or a description cannot close or forge a tag of the prompt.
var capabilityTextEscaper = strings.NewReplacer(
	"&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;",
)

func escapeCapabilityText(text string) string { return capabilityTextEscaper.Replace(text) }

// oneLine is the text on one line: a control character, a line break and a run
// of spaces each become one space.
func oneLine(text string) string {
	return strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
}
