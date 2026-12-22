// Package savedvalue is the one rule for a credential value that a save keeps
// without the person entering it again: the value stays with the address it
// was entered for. Toolkits, saved configurations and
// model providers share it.
package savedvalue

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Mark stands in a read or an export in the place of a value. It is never a
// value itself.
const Mark = "{{secret.withheld_on_export}}"

// ReentryCode is the stable code of a save that must carry the values again.
const ReentryCode = "secret_reentry_required"

const (
	// AddressChanged is the sentence for a kept value and a new address.
	AddressChanged = "The address changed. Enter this value again."
	// SavedElsewhere is the sentence for a value sealed for something else.
	SavedElsewhere = "This value was saved for another address. Enter it again."
)

// sealed is a reference to a value that a save moved into the project vault.
// It belongs to the row it was typed into, unlike a project secret that a
// person named. The closing braces are not required: the rule accepts every
// form that a reader of the vault accepts.
var sealed = regexp.MustCompile(`\{\{secret\.([0-9a-f]{32})(?:[^0-9A-Za-z_]|$)`)

// IsSealed reports a text that holds a sealed reference.
func IsSealed(value any) bool {
	text, ok := value.(string)
	return ok && sealed.MatchString(text)
}

// Reference is one sealed reference and the field that holds it.
type Reference struct{ Path, Name string }

// References lists the sealed references of a value, in path order.
func References(value any, path string) []Reference {
	var out []Reference
	switch typed := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(typed)) {
			out = append(out, References(typed[key], join(path, key))...)
		}
	case []any:
		for _, item := range typed {
			out = append(out, References(item, path)...)
		}
	case string:
		for _, match := range sealed.FindAllStringSubmatch(typed, -1) {
			out = append(out, Reference{Path: path, Name: match[1]})
		}
	}
	return out
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// Refusal names the first field a save must carry again, and why.
type Refusal struct{ Field, Message string }

// Judge compares a save with the row it replaces: each sealed reference of
// after must be one that before holds, and must keep its address. typeChanged
// counts as a new address. A create has no before. A Mark is refused. nil
// accepts the save.
func Judge(before, after, properties map[string]any, typeChanged bool) *Refusal {
	if field, marked := markedField(after, ""); marked {
		return &Refusal{Field: field, Message: SavedElsewhere}
	}
	kept := References(after, "")
	if len(kept) == 0 {
		return nil
	}
	held := map[string]bool{}
	for _, reference := range References(before, "") {
		held[reference.Name] = true
	}
	for _, reference := range kept {
		if !held[reference.Name] {
			return &Refusal{Field: reference.Path, Message: SavedElsewhere}
		}
	}
	if typeChanged || !SameAddress(before, after, properties, nil) {
		return &Refusal{Field: kept[0].Path, Message: AddressChanged}
	}
	return nil
}

func markedField(value any, path string) (string, bool) {
	switch typed := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(typed)) {
			if field, marked := markedField(typed[key], join(path, key)); marked {
				return field, true
			}
		}
	case []any:
		for _, item := range typed {
			if field, marked := markedField(item, path); marked {
				return field, true
			}
		}
	case string:
		return path, strings.Contains(typed, Mark)
	}
	return "", false
}

// SameAddress compares where two versions of one row connect. A field that is
// absent on one side equals the schema's default on the other: a save fills
// defaults that an older row does not hold. skip names top-level or nested
// keys that never decide an address.
func SameAddress(before, after, properties map[string]any, skip map[string]bool) bool {
	return maps.Equal(
		Address(withDefaults(before, properties), skip), Address(withDefaults(after, properties), skip))
}

func withDefaults(settings, properties map[string]any) map[string]any {
	out := make(map[string]any, len(settings))
	maps.Copy(out, settings)
	for name, raw := range properties {
		if value, present := out[name]; present && value != nil && value != "" {
			continue
		}
		property, _ := raw.(map[string]any)
		if fallback, ok := property["default"]; ok && fallback != nil {
			out[name] = fallback
		}
	}
	return out
}

// addressWords are the words of a setting's name, in the singular, that say
// where, as whom or how safely a credential is sent.
var addressWords = map[string]bool{
	"account": true, "address": true, "base": true, "cloud": true, "cluster": true, "company": true,
	"compatible": true, "domain": true, "endpoint": true, "environment": true, "follow": true,
	"gateway": true, "host": true, "hosting": true, "hostname": true, "hub": true, "insecure": true,
	"instance": true, "link": true, "location": true, "node": true, "organization": true, "origin": true,
	"port": true, "protocol": true, "proxy": true, "realm": true, "redirect": true, "region": true,
	"server": true, "site": true, "ssl": true, "subdomain": true, "suburl": true, "tenant": true,
	"tls": true, "upstream": true, "uri": true, "url": true, "verify": true,
}

var (
	nameWord = regexp.MustCompile(`[A-Z]?[a-z]+|[A-Z]+`)
	// hostLike is a text that is a host: a dotted name (a trailing dot and a
	// punycode ending too), an IPv4 or bracketed IPv6 address, name:port, or
	// the user@host:path form of a repository.
	hostLike = regexp.MustCompile(`(?i)^(?:(?:[a-z0-9_-]+\.)+(?:[a-z]{2,}|xn--[a-z0-9-]+)\.?|\d+\.\d+\.\d+\.\d+|` +
		`\[[0-9a-f:.]+\]|[a-z0-9_.-]+:\d+)(?::\d+)?(?:/\S*)?$|^[^\s@/]+@[^\s@/:]+:\S+$`)
)

// Address collects what decides where a row sends its credentials: each
// setting whose name says so, each text that holds an address, and each saved
// configuration it points at (its address is there). Two rows with an equal
// Address send a credential to the same place.
//
// The rule leans to more: a setting counted here by mistake asks the person
// to enter a value again.
func Address(settings map[string]any, skip map[string]bool) map[string]string {
	out := map[string]string{}
	collect(settings, "", false, skip, out)
	return out
}

func collect(value any, path string, counted bool, skip map[string]bool, out map[string]string) {
	switch typed := value.(type) {
	case map[string]any:
		for key, nested := range typed {
			if skip[key] {
				continue
			}
			reference, isObject := nested.(map[string]any)
			collect(nested, path+"."+key, counted || namesAddress(key) ||
				isObject && NamesConfiguration(key, reference), skip, out)
		}
	case []any:
		for index, item := range typed {
			collect(item, path+"."+strconv.Itoa(index), counted, skip, out)
		}
	case nil:
	case string:
		text := strings.TrimSpace(typed)
		if text != "" && text != "-" && (counted || strings.Contains(text, "://") || hostLike.MatchString(text)) {
			out[path] = text
		}
	default:
		if counted {
			encoded, _ := json.Marshal(typed)
			out[path] = string(encoded)
		}
	}
}

// notAddress are the names that hold an address word and still leave a
// credential where it is: this switch picks a path on the same host.
var notAddress = map[string]bool{"use_anthropic_endpoints": true}

func namesAddress(key string) bool {
	if notAddress[key] {
		return false
	}
	for _, word := range nameWord.FindAllString(key, -1) {
		word = strings.ToLower(word)
		if addressWords[word] || addressWords[strings.TrimSuffix(word, "s")] || addressWords[strings.TrimSuffix(word, "es")] {
			return true
		}
	}
	return false
}

// NamesConfiguration reports an object that points at a saved configuration.
func NamesConfiguration(key string, value map[string]any) bool {
	if strings.HasSuffix(key, "_configuration") {
		return true
	}
	_, titled := value["elitea_title"]
	_, identified := value["configuration_uuid"]
	return titled || identified
}
