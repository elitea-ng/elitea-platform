package toolkitexport

import (
	"net/url"
	"regexp"
	"strings"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/savedvalue"
)

// FormSettings returns a copy of a toolkit's settings as the toolkit's own
// project reads them: the edit form, the list and the platform's services.
//
// It is the rule of Settings with two differences. An ordinary value stays
// also when the schema does not declare its field, because the project's own
// screens and services read it. An address keeps its host: only the part that
// identifies the caller is replaced, `https://{{secret.withheld_on_export}}@host`.
//
// A save that sends a mark back unchanged keeps the stored value
// (toolkits.keepStoredSettings), so the form can save what it read.
func FormSettings(settings, properties map[string]any) map[string]any {
	out := make(map[string]any, len(settings))
	for key, value := range settings {
		if key == configurationapp.RetiredPgvectorToolkitSetting {
			continue
		}
		schema, declared := properties[key].(map[string]any)
		if _, isText := value.(string); isText && !declared && credentialshape.IsSecretKey(key) &&
			!credentialshape.IsSecretReference(value.(string)) {
			// The form shows no field for it, and a save would refuse it.
			continue
		}
		out[key] = formValue(key, value, schema, 0)
	}
	return out
}

func formValue(key string, value any, schema map[string]any, depth int) any {
	if holdsNothing(value) || platformSettings[key] {
		return value
	}
	if depth > maxDepth {
		return Withheld
	}
	text, isText := value.(string)
	if isText && credentialshape.IsSecretReference(text) {
		return value
	}
	if isHeaderSetting(key) {
		return Variables(value)
	}
	if declaresSecret(schema) || isSecretName(key) && !accountSettings[key] {
		return Withheld
	}
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		properties := schemaProperties(schema)
		for name, nested := range typed {
			property, _ := properties[name].(map[string]any)
			if _, plain := nested.(string); plain && name == "value" && namesSecret(typed) {
				out[name] = formValue("secret", nested, property, depth+1)
				continue
			}
			out[name] = formValue(name, nested, property, depth+1)
		}
		return out
	case []any:
		items := schemaItems(schema)
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = formValue("", item, items, depth+1)
		}
		return out
	case string:
		return formText(typed)
	default:
		return value
	}
}

var addressUserPart = regexp.MustCompile(`^(\s*[A-Za-z][A-Za-z0-9+.-]*://)([^\s/"'?#@]+)@`)

// ShownAddress is an address as a form shows it.
func ShownAddress(address string) string { return formText(address) }

var privateKeyBlock = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY`)

// formText is one text of the form. A document of several lines stays, as the
// person edits it as a whole, unless it holds a private key.
func formText(text string) string {
	if privateKeyBlock.MatchString(text) {
		return Withheld
	}
	if strings.ContainsAny(strings.TrimSpace(text), "\r\n") {
		return text
	}
	masked := text
	if match := addressUserPart.FindStringSubmatch(text); match != nil && urlUserHoldsCredential(match[1]+match[2]+"@") {
		masked = match[1] + Withheld + "@" + text[len(match[0]):]
	}
	if strings.Contains(masked, "://") {
		masked = maskParameters(masked)
	}
	probe := strings.ReplaceAll(strings.Replace(masked, Withheld+"@", "", 1), "="+Withheld, "=")
	if holdsCredentialOutsidePath(probe) {
		return Withheld
	}
	return masked
}

func maskParameters(address string) string {
	start := strings.IndexAny(address, "?#")
	if start < 0 {
		return address
	}
	var out strings.Builder
	out.WriteString(address[:start])
	rest := address[start:]
	for rest != "" {
		separator := rest[:1]
		rest = rest[1:]
		end := strings.IndexAny(rest, "?#&;")
		if end < 0 {
			end = len(rest)
		}
		part := rest[:end]
		rest = rest[end:]
		if name, value, found := strings.Cut(part, "="); found && value != "" && !isReferenceStart(value) {
			plainName, nameErr := url.QueryUnescape(name)
			plainValue, valueErr := url.QueryUnescape(value)
			if nameErr != nil || valueErr != nil || parameterHoldsCredential(plainName, plainValue) {
				part = name + "=" + Withheld
			}
		}
		out.WriteString(separator + part)
	}
	return out.String()
}

// SameAddress reports whether two settings of a toolkit connect to the same
// place (savedvalue.SameAddress). The platform's own keys decide nothing.
func SameAddress(before, after, properties map[string]any) bool {
	return savedvalue.SameAddress(before, after, properties, platformSettings)
}
