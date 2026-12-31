package chatdiscovery

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MinDescriptionRunes is the shortest description that can say what an item
// does.
const MinDescriptionRunes = 20

// placeholderWords are the words of a description that somebody typed to fill
// the field.
const placeholderWords = " a an the this is my new some just for of and with to " +
	"agent agents pipeline pipelines assistant helper bot toolkit workflow " +
	"general generic simple basic default sample example demo draft copy untitled " +
	"test testing tests todo tbd misc temp temporary placeholder description " +
	"asdf qwerty foo bar baz lorem ipsum dolor sit amet na none xxx "

// WeakDescription is true for a description that does not tell what the item
// does: empty, under 20 characters, the name again, or placeholder words only.
// Such an item stays out of the list in the prompt and is found by search.
func WeakDescription(name, description string) bool {
	text := strings.TrimSpace(description)
	if utf8.RuneCountInString(text) < MinDescriptionRunes || strings.EqualFold(text, strings.TrimSpace(name)) {
		return true
	}
	for word := range strings.FieldsFuncSeq(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	}) {
		if !strings.Contains(placeholderWords, " "+word+" ") {
			return false
		}
	}
	return true
}
