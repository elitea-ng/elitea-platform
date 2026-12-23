package platformconfig

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5/pgxpool"
)

// SectionCodePackages is the platform's Code package allowlist (#2969): which
// third-party packages a Code node's dependency preparation may resolve.
//
//   - `mode`: `open` admits any package (the behaviour before this setting,
//     and the default of a deployment that never saved it); `allowlist`
//     admits only the packages `allow` names; `mirror` (#3490, #3491)
//     resolves packages only from the operator's mirror registries, and a
//     non-empty `allow` list narrows it further.
//   - `npm_registry`, `jsr_registry`, `crates_registry`: the mirror
//     registries of `mirror` mode (`https://<host>/<path>/`, crates
//     `sparse+https://<host>/<path>/`). An ecosystem without one admits no
//     package in that mode.
//   - `pyodide_registry`, `pypi_registry` (#3666): the Python mirrors of
//     `mirror` mode (`https://<host>/<path>/`). Native CPython requires only
//     `pypi_registry`; Pyodide profiles still require both `pyodide_registry`
//     and `pypi_registry`.
//   - `allow`: entries `<ecosystem>:<name>` or `<ecosystem>:<name>@<spec>`,
//     the ecosystem one of npm, jsr, pypi and crates. An entry without a spec
//     admits the package with any declared version. An entry with a spec
//     admits only a declaration whose version text is exactly that spec: no
//     version range is evaluated.
//
// Main sends the section on every agent execution command
// (WorkerCommandV1.code_packages) once an administrator saved it; a run
// pinned to the governed credential profile always carries `allowlist`. The
// worker refuses an unlisted package before any preparation job starts.
const SectionCodePackages = "code_packages"

// Field keys of SectionCodePackages.
const (
	KeyCodePackagesMode           = "mode"
	KeyCodePackagesAllow          = "allow"
	KeyCodePackagesNpmRegistry    = "npm_registry"
	KeyCodePackagesJsrRegistry    = "jsr_registry"
	KeyCodePackagesCratesRegistry = "crates_registry"
	// #3666: the Python mirrors, a pair.
	KeyCodePackagesPyodideRegistry = "pyodide_registry"
	KeyCodePackagesPypiRegistry    = "pypi_registry"
)

// codePackageRegistryKeys are the mirror registry keys, in the order the
// administrator sees them.
var codePackageRegistryKeys = []string{
	KeyCodePackagesNpmRegistry, KeyCodePackagesJsrRegistry, KeyCodePackagesCratesRegistry,
	KeyCodePackagesPyodideRegistry, KeyCodePackagesPypiRegistry,
}

// MaxCodePackageRegistryBytes bounds a mirror registry URL; the worker
// refuses a longer one.
const MaxCodePackageRegistryBytes = 256

// CodePackageMode is the mode of the section.
type CodePackageMode string

const (
	CodePackagesOpen      CodePackageMode = "open"
	CodePackagesAllowlist CodePackageMode = "allowlist"
	CodePackagesMirror    CodePackageMode = "mirror"
)

// CodePackagesSettingsTTL is how long a replica keeps the section: a save
// reaches new commands within it.
const CodePackagesSettingsTTL = 5 * time.Second

// MaxCodePackageEntries bounds the list; the worker refuses a longer one.
const MaxCodePackageEntries = 256

// MaxCodePackageEntryBytes bounds one entry; the worker refuses a longer one.
const MaxCodePackageEntryBytes = 256

// CodePackageSettings is the section as Main applies it.
type CodePackageSettings struct {
	// Stored is true once a row of the section exists. Until then commands
	// carry no field, so they stay byte-identical for earlier workers.
	Stored bool
	Mode   CodePackageMode
	// Allow are the stored entries that parse, in canonical form, sorted,
	// without duplicates. An entry that does not parse is dropped: it can
	// only have arrived by hand, and dropping it narrows the list.
	Allow []string
	// NpmRegistry, JsrRegistry and CratesRegistry are the mirror registries
	// of `mirror` mode; empty when not set or not valid.
	NpmRegistry    string
	JsrRegistry    string
	CratesRegistry string
	// PyodideRegistry and PypiRegistry are the Python mirrors (#3666):
	// PypiRegistry may be set alone for native CPython; PyodideRegistry
	// requires PypiRegistry.
	PyodideRegistry string
	PypiRegistry    string
}

// DefaultCodePackageSettings is a deployment that never saved the section.
func DefaultCodePackageSettings() CodePackageSettings {
	return CodePackageSettings{Mode: CodePackagesOpen, Allow: []string{}}
}

// CodePackageSettingsFromValues is the overlay of the stored rows on the
// default. A mode row that is neither `open` nor a usable `mirror` reads as
// `allowlist`: a misspelt hand-written row narrows, never widens. A `mirror`
// row without one valid registry reads as `allowlist` too.
func CodePackageSettingsFromValues(values Values) CodePackageSettings {
	settings := DefaultCodePackageSettings()
	settings.Stored = len(values) > 0
	registry := func(key string, sparse bool) string {
		raw, _ := values[key].(string)
		if raw == "" || CodePackageRegistryHost(raw, sparse) == "" {
			return ""
		}
		return raw
	}
	settings.NpmRegistry = registry(KeyCodePackagesNpmRegistry, false)
	settings.JsrRegistry = registry(KeyCodePackagesJsrRegistry, false)
	settings.CratesRegistry = registry(KeyCodePackagesCratesRegistry, true)
	// Native CPython mirror mode needs only `pypi_registry`; Pyodide still
	// requires `pyodide_registry` alongside `pypi_registry`.
	pyodide := registry(KeyCodePackagesPyodideRegistry, false)
	pypi := registry(KeyCodePackagesPypiRegistry, false)
	if pypi != "" {
		settings.PypiRegistry = pypi
		settings.PyodideRegistry = pyodide
	}
	if raw, present := values[KeyCodePackagesMode]; present {
		mode, _ := raw.(string)
		switch CodePackageMode(strings.TrimSpace(mode)) {
		case CodePackagesOpen:
		case CodePackagesMirror:
			settings.Mode = CodePackagesMirror
			if !settings.HasRegistry() {
				settings.Mode = CodePackagesAllowlist
			}
		default:
			settings.Mode = CodePackagesAllowlist
		}
	}
	seen := map[string]bool{}
	for _, raw := range values.Strings(KeyCodePackagesAllow) {
		entry, err := CanonicalCodePackageEntry(raw)
		if err != nil || seen[entry] || len(settings.Allow) >= MaxCodePackageEntries {
			continue
		}
		seen[entry] = true
		settings.Allow = append(settings.Allow, entry)
	}
	sort.Strings(settings.Allow)
	return settings
}

// HasRegistry is whether a mirror registry is set.
func (s CodePackageSettings) HasRegistry() bool {
	return s.NpmRegistry != "" || s.JsrRegistry != "" || s.CratesRegistry != "" || s.PypiRegistry != ""
}

// LoadCodePackageSettings reads the section. A database without the table
// never saved it: the default, no error.
func LoadCodePackageSettings(ctx context.Context, pool *pgxpool.Pool) (CodePackageSettings, error) {
	if pool == nil {
		return DefaultCodePackageSettings(), nil
	}
	values, err := Load(ctx, pool, SectionCodePackages)
	if UndefinedTable(err) {
		return DefaultCodePackageSettings(), nil
	}
	if err != nil {
		return DefaultCodePackageSettings(), err
	}
	return CodePackageSettingsFromValues(values), nil
}

// ValidateCodePackageValues checks a save of the section. It answers the
// sentence the administrator is shown, "" when the save may be stored.
func ValidateCodePackageValues(values map[string]any) string {
	if raw, present := values[KeyCodePackagesMode]; present {
		mode, _ := raw.(string)
		switch CodePackageMode(mode) {
		case CodePackagesOpen, CodePackagesAllowlist:
		case CodePackagesMirror:
			if message := validateCodePackageMirror(values); message != "" {
				return message
			}
		default:
			return fmt.Sprintf("%q must be open, allowlist or mirror", KeyCodePackagesMode)
		}
	}
	for _, key := range codePackageRegistryKeys {
		raw, present := values[key]
		if !present {
			continue
		}
		url, ok := raw.(string)
		if !ok {
			return fmt.Sprintf("%q must be a string", key)
		}
		if url != "" && CodePackageRegistryHost(url, key == KeyCodePackagesCratesRegistry) == "" {
			return codePackageRegistryMessage(key)
		}
	}
	raw, present := values[KeyCodePackagesAllow]
	if !present {
		return ""
	}
	items, ok := raw.([]any)
	if !ok {
		return fmt.Sprintf("%q must be a list of packages", KeyCodePackagesAllow)
	}
	if len(items) > MaxCodePackageEntries {
		return fmt.Sprintf("%q lists %d packages; the limit is %d", KeyCodePackagesAllow, len(items), MaxCodePackageEntries)
	}
	for index, item := range items {
		entry, ok := item.(string)
		if !ok {
			return fmt.Sprintf("%q[%d] must be a string", KeyCodePackagesAllow, index)
		}
		if _, err := CanonicalCodePackageEntry(entry); err != nil {
			return fmt.Sprintf("%q[%d]: %v", KeyCodePackagesAllow, index, err)
		}
	}
	return ""
}

// validateCodePackageMirror refuses a save of `mirror` mode that clears
// every registry. A save is a per-key upsert, so a save that leaves a
// registry key out keeps the stored value and is not judged here; the
// overlay reads `mirror` with no usable registry as `allowlist` (narrows).
func validateCodePackageMirror(values map[string]any) string {
	for _, key := range codePackageRegistryKeys {
		url, present := values[key].(string)
		if _, given := values[key]; !given || present && url != "" {
			return ""
		}
	}
	return codePackageMirrorNeedsRegistryMessage()
}

func codePackageMirrorNeedsRegistryMessage() string {
	return fmt.Sprintf("%q mode needs at least one mirror: %q, %q, %q, or %q (with optional %q for Pyodide)", CodePackagesMirror,
		KeyCodePackagesNpmRegistry, KeyCodePackagesJsrRegistry, KeyCodePackagesCratesRegistry,
		KeyCodePackagesPypiRegistry, KeyCodePackagesPyodideRegistry)
}

// ValidateCodePackageMirrorResult checks the section as a save leaves it
// (the stored values overlaid with the save): `mirror` mode needs at least
// one usable registry. It answers the sentence the administrator is shown,
// "" when the result may be stored.
func ValidateCodePackageMirrorResult(stored, save map[string]any) string {
	merged := Values{}
	for key, value := range stored {
		merged[key] = value
	}
	for key, value := range save {
		merged[key] = value
	}
	// Native CPython mirror mode accepts `pypi_registry` without
	// `pyodide_registry`; setting `pyodide_registry` still requires
	// `pypi_registry`. Only a save that writes a Python mirror key is judged.
	_, savesPyodide := save[KeyCodePackagesPyodideRegistry]
	_, savesPypi := save[KeyCodePackagesPypiRegistry]
	pyodide, _ := merged[KeyCodePackagesPyodideRegistry].(string)
	pypi, _ := merged[KeyCodePackagesPypiRegistry].(string)
	if (savesPyodide || savesPypi) && pyodide != "" && pypi == "" {
		return fmt.Sprintf("%q requires %q to be set", KeyCodePackagesPyodideRegistry,
			KeyCodePackagesPypiRegistry)
	}
	mode, _ := merged[KeyCodePackagesMode].(string)
	if CodePackageMode(mode) != CodePackagesMirror {
		return ""
	}
	if CodePackageSettingsFromValues(merged).Mode == CodePackagesMirror {
		return ""
	}
	return codePackageMirrorNeedsRegistryMessage()
}

func codePackageRegistryMessage(key string) string {
	scheme := "https://"
	if key == KeyCodePackagesCratesRegistry {
		scheme = "sparse+https://"
	}
	return fmt.Sprintf("%q must be %s<host>/<path>/: a lower-case DNS host on port 443, no user name, "+
		"query or fragment, ending with /, at most %d characters", key, scheme, MaxCodePackageRegistryBytes)
}

// CodePackageRegistryHost is the host of a mirror registry URL, or "" when
// the URL is not `https://<host>/<path>/` (`sparse+https://...` when
// sparse). The grammar is the worker's registry_host
// (services/elitea-worker-rust/src/sandbox/code_packages.rs): a lower-case
// DNS host that is not an IP literal, the default port, no user
// information, query or fragment, no empty, `.` or `..` path segment, and a
// trailing `/`.
func CodePackageRegistryHost(url string, sparse bool) string {
	if len(url) > MaxCodePackageRegistryBytes || !strings.HasSuffix(url, "/") {
		return ""
	}
	scheme := "https://"
	if sparse {
		scheme = "sparse+https://"
	}
	rest, ok := strings.CutPrefix(url, scheme)
	if !ok {
		return ""
	}
	host, path, found := strings.Cut(rest, "/")
	if !found || !codePackageDNSHost(host) {
		return ""
	}
	if path != "" {
		for _, segment := range strings.Split(strings.TrimSuffix(path, "/"), "/") {
			if segment == "" || segment == "." || segment == ".." {
				return ""
			}
			for i := 0; i < len(segment); i++ {
				c := segment[i]
				alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
				if !alnum && !strings.ContainsRune("-._~", rune(c)) {
					return ""
				}
			}
		}
	}
	return host
}

func codePackageDNSHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return strings.Trim(labels[len(labels)-1], "0123456789") != ""
}

// CanonicalCodePackageEntry parses one entry and answers it as the worker
// compares it: npm and JSR names exactly, PyPI names after PEP 503
// normalisation, crate names case folded with `-` as `_`. The grammar is the
// worker's (services/elitea-worker-rust/src/sandbox/code_packages.rs).
func CanonicalCodePackageEntry(raw string) (string, error) {
	if raw == "" || len(raw) > MaxCodePackageEntryBytes || strings.TrimSpace(raw) != raw {
		return "", fmt.Errorf("an entry is 1 to %d characters with no surrounding space", MaxCodePackageEntryBytes)
	}
	ecosystem, rest, found := strings.Cut(raw, ":")
	if !found {
		return "", fmt.Errorf("an entry is <ecosystem>:<name> or <ecosystem>:<name>@<version>")
	}
	switch ecosystem {
	case "npm", "jsr", "pypi", "crates":
	default:
		return "", fmt.Errorf("the ecosystem must be npm, jsr, pypi or crates")
	}
	name, spec, hasSpec := rest, "", false
	from := 0
	if strings.HasPrefix(rest, "@") {
		from = 1
	}
	if at := strings.Index(rest[from:], "@"); at >= 0 {
		name, spec, hasSpec = rest[:from+at], rest[from+at+1:], true
	}
	if !validCodePackageName(ecosystem, name) {
		return "", fmt.Errorf("%q is not a valid %s package name", name, ecosystem)
	}
	if hasSpec {
		if spec == "" {
			return "", fmt.Errorf("a version after @ must not be empty")
		}
		for i := 0; i < len(spec); i++ {
			if spec[i] < 0x20 || spec[i] > 0x7e {
				return "", fmt.Errorf("a version holds printable ASCII only")
			}
		}
		return ecosystem + ":" + normalizeCodePackageName(ecosystem, name) + "@" + spec, nil
	}
	return ecosystem + ":" + normalizeCodePackageName(ecosystem, name), nil
}

func simpleCodePackagePart(part string) bool {
	if part == "" || len(part) > 214 {
		return false
	}
	for i := 0; i < len(part); i++ {
		c := rune(part[i])
		alnum := c <= unicode.MaxASCII && (unicode.IsLetter(c) || unicode.IsDigit(c))
		if !alnum && (i == 0 || !strings.ContainsRune("-_.", c)) {
			return false
		}
	}
	return true
}

func validCodePackageName(ecosystem, name string) bool {
	scoped := func() bool {
		scope, pkg, found := strings.Cut(strings.TrimPrefix(name, "@"), "/")
		return strings.HasPrefix(name, "@") && found && simpleCodePackagePart(scope) && simpleCodePackagePart(pkg)
	}
	switch ecosystem {
	case "npm":
		if strings.HasPrefix(name, "@") {
			return scoped()
		}
		return simpleCodePackagePart(name)
	case "jsr":
		return scoped()
	default:
		return simpleCodePackagePart(name)
	}
}

func normalizeCodePackageName(ecosystem, name string) string {
	switch ecosystem {
	case "pypi":
		var out strings.Builder
		separator := false
		for _, c := range name {
			if c == '-' || c == '_' || c == '.' {
				separator = true
				continue
			}
			if separator && out.Len() > 0 {
				out.WriteByte('-')
			}
			separator = false
			out.WriteString(strings.ToLower(string(c)))
		}
		return out.String()
	case "crates":
		return strings.ReplaceAll(strings.ToLower(name), "-", "_")
	default:
		return name
	}
}
