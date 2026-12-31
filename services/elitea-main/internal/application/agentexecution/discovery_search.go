package agentexecution

import (
	"bytes"
	"encoding/json"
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
)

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
	words := strings.FieldsFunc(strings.ToLower(truncateUTF8Runes(query, maxSearchQueryRunes)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
	terms := distinctTerms(words, func(word string) bool { return len(word) > 1 })
	if len(terms) == 0 {
		terms = distinctTerms(words, func(string) bool { return true })
	}
	return terms
}

func distinctTerms(words []string, keep func(string) bool) []string {
	seen := make(map[string]struct{}, len(words))
	terms := make([]string, 0, min(len(words), MaxSearchTerms))
	for _, word := range words {
		if len(terms) == MaxSearchTerms {
			break
		}
		if !keep(word) {
			continue
		}
		term := cutWordEnding(truncateUTF8Runes(word, MaxSearchTermRunes))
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
// GovernedSearchBytes. A row carries what a pick needs: the version is left out
// (a launch takes the current one) and so are the tags, which the search has
// used already. Lines are shortened before rows are dropped.
func boundSearchRows(items []CapabilityEntry) []CapabilityEntry {
	items = items[:min(len(items), GovernedSearchRows)]
	rows := make([]CapabilityEntry, len(items))
	for _, runes := range governedSummaryRunes {
		for i, item := range items {
			rows[i] = CapabilityEntry{
				ID: item.ID, Kind: item.Kind, Name: item.Name,
				Summary: truncateUTF8Runes(oneLine(item.Summary), runes), Trust: item.Trust,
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
