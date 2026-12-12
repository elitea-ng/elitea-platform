package runbrief

import (
	"strings"
	"unicode"
)

// The language guard of a brief (#3473). The small model that writes the
// brief sometimes ignores "write in the language of the request" (an
// English request got a Spanish or a French brief), and the continuation
// then puts that brief in front of the working model, which answers in the
// brief's language. Main cannot read a language, so the guard decides only
// clear cases and never refuses a brief it is unsure about:
//
//   - the writing systems differ (Latin, Cyrillic, Greek, Arabic, Hebrew,
//     Han/kana, Hangul, ...), each holding at least scriptDominance of the
//     text's letters; or
//   - both texts are Latin, and a word count over short lists of common and
//     task words names one of English, Spanish, French or German for each,
//     and the two differ.
//
// Short or mixed text (a code word, a name, a quoted sentence) names no
// language, so it is never a mismatch.

// scriptDominance is the share of a text's letters that one writing system
// must hold for the text to count as written in it.
const scriptDominance = 0.8

// minLanguageHits is the least number of distinct listed words that names
// a language; the named language must also have at least twice the distinct
// words of the next one. A word counts once however often it repeats, so a
// variable name used twice ("y", "y") is never a language.
const minLanguageHits = 2

// languageWords are common and task words that belong to one language only,
// among the four the guard names. Words two of them share ("de", "en", "la",
// "a", "es", "que", "se", "le", "les", "on", "an", "was", "will", "code") are
// left out, and so are short words that also occur in English requests and
// technical text: a variable, a command, a licence or an abbreviation ("y",
// "al", "el", "lo", "su", "del", "con", "uno", "dos", "des", "du", "est",
// "et", "pas", "ce", "au", "aux", "mot", "sur", "das", "mit", "ein", "zu",
// "den", "dem", "ist", "von", "auf").
var languageWords = map[string][]string{
	"en": {
		"the", "and", "of", "to", "is", "are", "with", "for", "that", "this", "it", "you", "your", "my",
		"be", "then", "about", "from", "what", "how", "should", "into", "at", "by", "has", "have",
		"which", "when", "each", "all", "please", "say", "hello", "goodbye", "write", "translate",
		"word", "poem", "line", "lines", "remember", "greet", "user", "answer", "reply", "exactly",
		"two", "eight", "give", "make",
	},
	"es": {
		"los", "las", "una", "por", "para", "sobre", "como", "pero",
		"más", "este", "esta", "sus", "ocho", "decir", "hola", "adiós",
		"escribir", "traducir", "palabra", "poema", "línea", "líneas", "recordar", "recordando",
		"código", "terminar", "saludar", "usuario", "respuesta", "despedirse", "exacta", "indicado",
	},
	"fr": {
		"une", "pour", "avec", "dans",
		"cette", "qui", "sont", "être", "bonjour", "écrire", "traduire",
		"français", "poème", "ligne", "lignes", "rappeler", "saluer", "utilisateur", "réponse",
		"revoir", "huit", "deux",
	},
	"de": {
		"der", "und", "für", "nicht", "eine",
		"sich", "auch", "über", "sagen", "hallo", "schreiben", "übersetzen", "wort", "gedicht",
		"zeile", "zeilen", "erinnern", "begrüßen", "benutzer", "antwort", "acht", "zwei",
	},
}

// wordLanguage is languageWords inverted.
var wordLanguage = func() map[string]string {
	out := map[string]string{}
	for language, words := range languageWords {
		for _, word := range words {
			out[word] = language
		}
	}
	return out
}()

// LanguageMismatch reports whether the brief is plainly written in another
// language than the request.
func LanguageMismatch(request string, brief Brief) bool {
	text := briefText(brief)
	requestScript, briefScript := dominantScript(request), dominantScript(text)
	if requestScript == "" || briefScript == "" {
		return false
	}
	if requestScript != briefScript {
		return true
	}
	if requestScript != "latin" {
		return false
	}
	requestLanguage, briefLanguage := latinLanguage(request), latinLanguage(text)
	return requestLanguage != "" && briefLanguage != "" && requestLanguage != briefLanguage
}

// briefText is every text field of a brief, one per line.
func briefText(brief Brief) string {
	parts := []string{brief.Goal}
	for _, condition := range brief.DoneWhen {
		parts = append(parts, condition.Text)
	}
	parts = append(parts, brief.Constraints...)
	parts = append(parts, brief.Assumptions...)
	return strings.Join(parts, "\n")
}

// dominantScript names the writing system that holds scriptDominance of the
// text's letters, or "" when none does or the text has fewer than two.
func dominantScript(text string) string {
	counts := map[string]int{}
	letters := 0
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		letters++
		counts[scriptOf(r)]++
	}
	if letters < 2 {
		return ""
	}
	for script, count := range counts {
		if script != "other" && float64(count) >= scriptDominance*float64(letters) {
			return script
		}
	}
	return ""
}

func scriptOf(r rune) string {
	switch {
	case unicode.Is(unicode.Latin, r):
		return "latin"
	case unicode.Is(unicode.Cyrillic, r):
		return "cyrillic"
	case unicode.Is(unicode.Greek, r):
		return "greek"
	case unicode.Is(unicode.Arabic, r):
		return "arabic"
	case unicode.Is(unicode.Hebrew, r):
		return "hebrew"
	case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana):
		return "cjk"
	case unicode.Is(unicode.Hangul, r):
		return "hangul"
	case unicode.Is(unicode.Devanagari, r):
		return "devanagari"
	case unicode.Is(unicode.Thai, r):
		return "thai"
	}
	return "other"
}

// latinLanguage names the language of a Latin text by its listed words, or
// "" when no language has minLanguageHits and twice the next one's hits.
func latinLanguage(text string) string {
	hits := map[string]int{}
	seen := map[string]bool{}
	for _, word := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r)
	}) {
		if language, ok := wordLanguage[word]; ok && !seen[word] {
			seen[word] = true
			hits[language]++
		}
	}
	best, bestHits, nextHits := "", 0, 0
	for language, count := range hits {
		switch {
		case count > bestHits:
			best, bestHits, nextHits = language, count, bestHits
		case count > nextHits:
			nextHits = count
		}
	}
	if bestHits < minLanguageHits || bestHits < 2*nextHits {
		return ""
	}
	return best
}
