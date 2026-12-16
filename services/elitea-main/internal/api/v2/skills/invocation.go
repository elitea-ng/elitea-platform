package skills

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// MaxArgumentHintLength bounds the argument hint a skill row carries. It is
// counted in UTF-16 code units, which is how the generated web and mobile
// clients read the schema's maxLength, so a client that validates the row
// never refuses one this server sent.
const MaxArgumentHintLength = 256

// Invocation is what a skill's stored frontmatter says about invoking it from
// the chat composer (issue 3895). UserInvocable is false only when the
// frontmatter says `user-invocable: false`; ArgumentHint is the trimmed
// `argument-hint`, empty when there is none.
type Invocation struct {
	UserInvocable bool
	ArgumentHint  string
}

// InvocationFromFrontmatterJSON reads Invocation from a skill version's
// frontmatter_json column. NULL, a non-object document or a value of the wrong
// type gives the safe default: invocable, no hint. A skill is hidden from the
// menus only when its frontmatter plainly says so.
func InvocationFromFrontmatterJSON(raw []byte) Invocation {
	if len(raw) == 0 {
		return Invocation{UserInvocable: true}
	}
	var fm map[string]any
	if err := json.Unmarshal(raw, &fm); err != nil {
		return Invocation{UserInvocable: true}
	}
	return InvocationFromFrontmatter(fm)
}

// InvocationFromFrontmatter is InvocationFromFrontmatterJSON over a decoded
// frontmatter map. Both the spec spelling (`user-invocable`, `argument-hint`)
// and the underscore spelling are read; the spec spelling wins.
func InvocationFromFrontmatter(fm map[string]any) Invocation {
	out := Invocation{UserInvocable: true}
	if fm == nil {
		return out
	}
	if value, ok := firstPresent(fm, UserInvocationKey, "user_invocable"); ok {
		if flag, isBool := value.(bool); isBool {
			out.UserInvocable = flag
		}
	}
	if value, ok := firstPresent(fm, ArgumentHintKey, "argument_hint"); ok {
		if hint, isString := value.(string); isString {
			out.ArgumentHint = cleanArgumentHint(hint)
		}
	}
	return out
}

func firstPresent(fm map[string]any, keys ...string) (any, bool) {
	for _, key := range keys {
		if value, ok := fm[key]; ok && value != nil {
			return value, true
		}
	}
	return nil, false
}

// cleanArgumentHint makes a hint one line of display text: control characters
// become spaces, runs of whitespace collapse, and a hint longer than
// MaxArgumentHintLength UTF-16 code units is dropped rather than cut mid-word,
// so a generated client validating maxLength never refuses the row.
func cleanArgumentHint(hint string) string {
	if !utf8.ValidString(hint) {
		return ""
	}
	cleaned := strings.Join(strings.FieldsFunc(hint, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if len(utf16.Encode([]rune(cleaned))) > MaxArgumentHintLength {
		return ""
	}
	return cleaned
}

// ApplyInvocation copies Invocation onto a skill row.
func (sk *Skill) ApplyInvocation(inv Invocation) {
	invocable := inv.UserInvocable
	sk.UserInvocable = &invocable
	sk.ArgumentHint = inv.ArgumentHint
}
