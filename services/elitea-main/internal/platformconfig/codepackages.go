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
//     admits only the packages `allow` names.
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
	KeyCodePackagesMode  = "mode"
	KeyCodePackagesAllow = "allow"
)

// CodePackageMode is the mode of the section.
type CodePackageMode string

const (
	CodePackagesOpen      CodePackageMode = "open"
	CodePackagesAllowlist CodePackageMode = "allowlist"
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
}

// DefaultCodePackageSettings is a deployment that never saved the section.
func DefaultCodePackageSettings() CodePackageSettings {
	return CodePackageSettings{Mode: CodePackagesOpen, Allow: []string{}}
}

// CodePackageSettingsFromValues is the overlay of the stored rows on the
// default. A mode row that is not `open` reads as `allowlist`: a misspelt
// hand-written row narrows, never widens.
func CodePackageSettingsFromValues(values Values) CodePackageSettings {
	settings := DefaultCodePackageSettings()
	settings.Stored = len(values) > 0
	if raw, present := values[KeyCodePackagesMode]; present {
		mode, _ := raw.(string)
		if CodePackageMode(strings.TrimSpace(mode)) != CodePackagesOpen {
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
		default:
			return fmt.Sprintf("%q must be open or allowlist", KeyCodePackagesMode)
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
