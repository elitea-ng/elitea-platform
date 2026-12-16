package configurations

import (
	"regexp"
	"strings"
)

// pemArmor finds a PEM block's armour lines and what lies between them, in a
// value whose line breaks may be gone.
var pemArmor = regexp.MustCompile(`(?s)^-----BEGIN ([A-Z0-9 ]+)-----(.*)-----END ([A-Z0-9 ]+)-----$`)

// pemLineWidth is the body line width RFC 7468 asks a writer to use.
const pemLineWidth = 64

// pemEscapedBreaks turns the escaped line breaks a value picks up on its way
// through a JSON string, a shell variable or a YAML scalar back into the
// whitespace they stood for. None of these characters is in the base64
// alphabet, so a body never contains one for any other reason.
var pemEscapedBreaks = strings.NewReplacer(`\r\n`, "\n", `\n`, "\n", `\r`, "\n")

// normalizePEM rebuilds a PEM block whose line breaks were lost, so a GitHub
// App key pasted through a single-line control (#3900) still decodes.
//
// A single-line browser input drops every line break of a pasted .pem, which
// leaves the header, the base64 body and the footer run together, or joined
// by spaces. pem.Decode needs each armour line on its own line, so such a
// value never decoded. This keeps the block type, strips every whitespace
// character from the body (base64 has none of its own), wraps it at 64
// columns and puts the armour back on its own lines.
//
// A value that is not one armoured block, whose BEGIN and END types differ,
// or whose body holds more than base64 and whitespace (a second block's
// armour, an encrypted key's Proc-Type/DEK-Info headers), is returned
// unchanged for pem.Decode to read or refuse as it always has. Nothing here
// reports on the input: it returns a value or the value it was given.
func normalizePEM(value string) string {
	trimmed := strings.TrimSpace(pemEscapedBreaks.Replace(value))
	match := pemArmor.FindStringSubmatch(trimmed)
	if match == nil || match[1] != match[3] || strings.ContainsAny(match[2], "-:") {
		return value
	}
	body := strings.Join(strings.Fields(match[2]), "")
	if body == "" {
		return value
	}
	var rebuilt strings.Builder
	rebuilt.Grow(len(body) + len(body)/pemLineWidth + 2*len(match[1]) + 40)
	rebuilt.WriteString("-----BEGIN " + match[1] + "-----\n")
	for start := 0; start < len(body); start += pemLineWidth {
		end := min(start+pemLineWidth, len(body))
		rebuilt.WriteString(body[start:end])
		rebuilt.WriteByte('\n')
	}
	rebuilt.WriteString("-----END " + match[1] + "-----\n")
	return rebuilt.String()
}
