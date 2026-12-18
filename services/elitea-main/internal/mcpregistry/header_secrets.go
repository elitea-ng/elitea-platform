package mcpregistry

import (
	"regexp"
	"strings"
)

// HeadersSetting is the settings field of an MCP toolkit that holds the
// static HTTP headers sent with every request to the server (a personal
// token, an API key).
const HeadersSetting = "headers"

// headerSecretReference matches one `{{secret.NAME}}` reference.
var headerSecretReference = regexp.MustCompile(`\{\{secret\.[A-Za-z0-9_]+\}\}`)

// HeaderValueToSeal reports whether a stored header value is typed text that
// belongs in the project vault (#4088, D5): a non-empty string that names no
// `{{secret.NAME}}` reference. Every typed value is sealed, not only one a
// rule recognises as a credential: a header is where a token is put by hand,
// and a name such as `X-Tenant-Key` says nothing about its value.
//
// A value that already names a reference (`{{secret.token}}`,
// `Bearer {{secret.token}}`) is a template the run resolves, and is kept as
// typed. An empty or blank value, a null and a non-string are left alone.
func HeaderValueToSeal(value any) bool {
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) != "" && !headerSecretReference.MatchString(text)
}

// HeaderSealingSchema is the sealing schema of the `headers` object in
// settings: each header whose value HeaderValueToSeal accepts as a password
// field, in the shape configurations.SealCurrentConfigurationSecrets walks
// (`properties` of `format: password` fields). ok is false when settings
// hold no header to seal. The caller's map is never written to.
func HeaderSealingSchema(settings map[string]any) (schema map[string]any, ok bool) {
	headers, isObject := settings[HeadersSetting].(map[string]any)
	if !isObject {
		return nil, false
	}
	properties := map[string]any{}
	for name, value := range headers {
		if HeaderValueToSeal(value) {
			properties[name] = map[string]any{"format": "password"}
		}
	}
	if len(properties) == 0 {
		return nil, false
	}
	return map[string]any{"type": "object", "properties": properties}, true
}

// HeaderTemplateResidue is a header value with its `{{secret.NAME}}`
// references removed: the literal text a template keeps in the row. A value
// with no reference has none (it is sealed whole).
func HeaderTemplateResidue(value string) string {
	if !headerSecretReference.MatchString(value) {
		return ""
	}
	return headerSecretReference.ReplaceAllString(value, "")
}

// HeaderSecretReferences reports whether any header value in headers names
// a `{{secret.NAME}}` reference.
func HeaderSecretReferences(headers map[string]string) bool {
	for _, value := range headers {
		if headerSecretReference.MatchString(value) {
			return true
		}
	}
	return false
}

// ResolveHeaderSecrets replaces every `{{secret.NAME}}` reference in the
// header values with lookup(NAME). The first lookup error stops the walk and
// is returned with the header name (never a value); the caller's map is never
// written to. A header with no reference is copied as it is.
func ResolveHeaderSecrets(headers map[string]string, lookup func(name string) (string, error)) (map[string]string, error) {
	if len(headers) == 0 {
		return headers, nil
	}
	resolved := make(map[string]string, len(headers))
	for header, value := range headers {
		var failure error
		resolved[header] = headerSecretReference.ReplaceAllStringFunc(value, func(reference string) string {
			if failure != nil {
				return reference
			}
			name := strings.TrimSuffix(strings.TrimPrefix(reference, "{{secret."), "}}")
			secret, err := lookup(name)
			if err != nil {
				failure = &HeaderSecretError{Header: header, Secret: name, Err: err}
				return reference
			}
			return secret
		})
		if failure != nil {
			return nil, failure
		}
	}
	return resolved, nil
}

// HeaderSecretError is a header whose `{{secret.NAME}}` reference could not
// be resolved. It names the header and the secret, never a value.
type HeaderSecretError struct {
	Header string
	Secret string
	Err    error
}

func (e *HeaderSecretError) Error() string {
	return "header " + e.Header + ": secret " + e.Secret + ": " + e.Err.Error()
}

func (e *HeaderSecretError) Unwrap() error { return e.Err }
