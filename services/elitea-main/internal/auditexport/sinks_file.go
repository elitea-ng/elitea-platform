package auditexport

// The operator sinks file (ADR-0058 section 6 "Sink registry", issue 2388,
// E4.1a): main.auditExport.sinks[] of the chart, rendered without secret
// values to a ConfigMap file that ELITEA_AUDIT_EXPORT_SINKS_FILE names. At
// boot Main validates it (a bad entry refuses the boot, naming the entry and
// never a value), checks every secret file it names, and makes the operator
// sink records match it (SyncOperatorSinks).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// EnvSinksFile names the operator sinks file.
const EnvSinksFile = "ELITEA_AUDIT_EXPORT_SINKS_FILE"

const (
	maxSinksFileSize = 256 << 10
	// MaxOperatorSinks bounds the list: every sink is a relay target of
	// every stream, served in turn on each pass.
	MaxOperatorSinks = 32
)

// reservedSinkNames are the names an operator sinks file may not use: the
// two implicit environment sinks and the dead-letter label of undecodable
// security outbox records.
var reservedSinkNames = []string{"otlp", "webhook", DecodeSinkName}

// pseudonymKeyNameRe is the name grammar of the per-sink pseudonym key files
// (securitysignal/keys): a pseudonymous sink's name must satisfy it as well
// as sinkNameRe, so its key file can exist.
var pseudonymKeyNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// SinkDefinition is what a sink record defines: the fields of a sinks file
// entry, and of an administrator sink (E4.3a). Options hold non-secret
// per-type options and the FILE NAMES of mounted secrets, never a secret.
type SinkDefinition struct {
	Name          string
	Type          string
	Target        string
	Format        string
	Framing       string
	MaxBatchBytes *int
	AuthMode      string
	// IdentityMode is "" when the entry does not state one: a new record
	// gets the default of its origin, an existing one keeps its mode.
	IdentityMode string
	// SignalsEnabled is nil when the entry does not state it: the record's
	// column is left as it is (signals_switch.go).
	SignalsEnabled *bool
	Options        map[string]any
	// Filter is nil when the entry does not state one: a new record gets
	// the default filter (minimum severity low), an existing one keeps its
	// filter. A stated filter replaces the record's sources, minimum
	// severity, categories, projects and types; its ContentLevel is not
	// read. Validated by CheckFilter (E4.1b).
	Filter *StoredFilter
	// ContentLevel is "" when the entry does not state one: a new record
	// gets metadata, an existing one keeps its level. It is set apart from
	// Filter, so stating one never resets the other.
	ContentLevel string
}

// sinksFileFilter is an entry's filter as the chart renders it.
type sinksFileFilter struct {
	Sources     []string              `json:"sources,omitempty"`
	MinSeverity string                `json:"minSeverity,omitempty"`
	Categories  []string              `json:"categories,omitempty"`
	Projects    []objectids.ProjectID `json:"projects,omitempty"`
	Types       []string              `json:"types,omitempty"`
}

// sinksFileEntry is one entry as the chart renders it.
type sinksFileEntry struct {
	Name           string         `json:"name"`
	Type           string         `json:"type"`
	URL            string         `json:"url,omitempty"`
	Endpoint       string         `json:"endpoint,omitempty"`
	Format         string         `json:"format,omitempty"`
	Framing        string         `json:"framing,omitempty"`
	MaxBatchBytes  *int           `json:"maxBatchBytes,omitempty"`
	AuthMode       string         `json:"authMode,omitempty"`
	IdentityMode   string         `json:"identityMode,omitempty"`
	SignalsEnabled *bool          `json:"signalsEnabled,omitempty"`
	Options        map[string]any `json:"options,omitempty"`
	KeysFile       string         `json:"keysFile,omitempty"`
	HeadersFile    string         `json:"headersFile,omitempty"`
	HECTokenFile   string         `json:"hecTokenFile,omitempty"`
	// ClientSecretFile and ClientKeyFile are the OAuth2 client secret and
	// the PEM key and certificate (E4.14); ClientKeyFile is also the
	// syslog client certificate (E4.5).
	ClientSecretFile string `json:"clientSecretFile,omitempty"`
	ClientKeyFile    string `json:"clientKeyFile,omitempty"`
	// Filter and ContentLevel (E4.1b): unstated, an existing record keeps
	// its own.
	Filter       *sinksFileFilter `json:"filter,omitempty"`
	ContentLevel string           `json:"contentLevel,omitempty"`
}

// sinksFile is the rendered document.
type sinksFile struct {
	// SecretsDir is where the Secret of main.auditExport.secretName is
	// mounted (main.auditExport.mountPath); every *File name is a file in it.
	SecretsDir string           `json:"secretsDir"`
	Sinks      []sinksFileEntry `json:"sinks"`
}

// OperatorSinks is the validated sinks file.
type OperatorSinks struct {
	SecretsDir string
	Sinks      []SinkDefinition
}

// Names lists the sink names, in file order.
func (o OperatorSinks) Names() []string {
	names := make([]string, len(o.Sinks))
	for i, s := range o.Sinks {
		names[i] = s.Name
	}
	return names
}

// readSinksFile reads and validates the operator sinks file. Every error
// wraps ErrInvalidConfig, names EnvSinksFile and the entry (by position, and
// by name once the name is valid) and holds no value read from the file
// other than that name.
func readSinksFile(path string) (OperatorSinks, error) {
	fail := func(format string, args ...any) (OperatorSinks, error) {
		return OperatorSinks{}, fmt.Errorf("%w: %s %s", ErrInvalidConfig, EnvSinksFile, fmt.Sprintf(format, args...))
	}
	if !filepath.IsAbs(path) {
		return fail("must be an absolute path")
	}
	info, err := os.Stat(path)
	if err != nil {
		return fail("cannot be read: %v", err)
	}
	if info.Size() > maxSinksFileSize {
		return fail("is larger than %d bytes", maxSinksFileSize)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fail("cannot be read: %v", err)
	}
	return parseSinksFile(raw)
}

// parseSinksFile validates the bytes of an operator sinks file.
func parseSinksFile(raw []byte) (OperatorSinks, error) {
	fail := func(format string, args ...any) (OperatorSinks, error) {
		return OperatorSinks{}, fmt.Errorf("%w: %s %s", ErrInvalidConfig, EnvSinksFile, fmt.Sprintf(format, args...))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var file sinksFile
	if err := dec.Decode(&file); err != nil {
		// The decoder's message can quote a value: say only where.
		return fail("is not the expected JSON document (a {\"secretsDir\", \"sinks\"} object whose entries hold only the documented keys)")
	}
	if len(file.Sinks) > MaxOperatorSinks {
		return fail("lists more than %d sinks", MaxOperatorSinks)
	}
	out := OperatorSinks{SecretsDir: strings.TrimSpace(file.SecretsDir)}
	seen := map[string]int{}
	for i, entry := range file.Sinks {
		def, err := entry.definition()
		label := fmt.Sprintf("entry %d", i+1)
		if sinkNameRe.MatchString(entry.Name) {
			label = fmt.Sprintf("entry %d (sink %q)", i+1, entry.Name)
		}
		if err != nil {
			return fail("%s: %v", label, err)
		}
		if first, dup := seen[def.Name]; dup {
			return fail("%s: the name is also used by entry %d", label, first)
		}
		seen[def.Name] = i + 1
		if err := checkDefinition(&def); err != nil {
			return fail("%s: %v", label, err)
		}
		if err := requireSecretFiles(def); err != nil {
			return fail("%s: %v", label, err)
		}
		if needsSecretsDir(def) && !filepath.IsAbs(out.SecretsDir) {
			return fail("%s: names a secret file, so secretsDir (main.auditExport.mountPath) must be an absolute path and main.auditExport.secretName must be set", label)
		}
		out.Sinks = append(out.Sinks, def)
	}
	return out, nil
}

// definition checks what checkDefinition cannot (the name, the reserved
// names, the identity mode) and maps the entry to a definition.
func (e sinksFileEntry) definition() (SinkDefinition, error) {
	if !sinkNameRe.MatchString(e.Name) {
		return SinkDefinition{}, definitionError("name must match %s", sinkNameRe)
	}
	if slices.Contains(reservedSinkNames, e.Name) {
		return SinkDefinition{}, definitionError("the name is reserved: %s are the sinks the ELITEA_AUDIT_EXPORT_* variables configure", strings.Join(reservedSinkNames, ", "))
	}
	if e.IdentityMode != "" {
		if !slices.Contains(IdentityModes(), e.IdentityMode) {
			return SinkDefinition{}, definitionError("identityMode must be one of %s", strings.Join(IdentityModes(), ", "))
		}
		if e.IdentityMode == IdentityPseudonymous && !pseudonymKeyNameRe.MatchString(e.Name) {
			return SinkDefinition{}, definitionError("a pseudonymous sink's name must be lower-case letters and digits only, so that its pseudonym key file can be named after it")
		}
	}
	spec, known := sinkTypes[e.Type]
	target := e.URL
	other := e.Endpoint
	if known && spec.targetKey == "endpoint" {
		target, other = e.Endpoint, e.URL
	}
	if known && other != "" {
		return SinkDefinition{}, definitionError("type %s takes %s, not the other target key", e.Type, spec.targetKey)
	}
	options := map[string]any{}
	for k, v := range e.Options {
		options[k] = v
	}
	for key, file := range map[string]string{OptionKeysFile: e.KeysFile, OptionHeadersFile: e.HeadersFile, OptionHECTokenFile: e.HECTokenFile,
		OptionOAuth2SecretFile: e.ClientSecretFile, OptionOAuth2KeyFile: e.ClientKeyFile} {
		if file == "" {
			continue
		}
		if _, dup := options[key]; dup {
			return SinkDefinition{}, definitionError("%s is given twice (as a key and in options)", key)
		}
		options[key] = file
	}
	var filter *StoredFilter
	if e.Filter != nil {
		stored := DefaultStoredFilter()
		stored.Sources, stored.Categories, stored.Projects, stored.Types = e.Filter.Sources, e.Filter.Categories, e.Filter.Projects, e.Filter.Types
		if e.Filter.MinSeverity != "" {
			stored.MinSeverity = e.Filter.MinSeverity
		}
		if err := CheckFilter(&stored); err != nil {
			return SinkDefinition{}, err
		}
		filter = &stored
	}
	if e.ContentLevel != "" {
		level := StoredFilter{MinSeverity: string(DefaultMinSeverity), ContentLevel: e.ContentLevel}
		if err := CheckFilter(&level); err != nil {
			return SinkDefinition{}, err
		}
	}
	return SinkDefinition{
		Name: e.Name, Type: e.Type, Target: strings.TrimSpace(target), Format: e.Format, Framing: e.Framing,
		MaxBatchBytes: e.MaxBatchBytes, AuthMode: e.AuthMode, IdentityMode: e.IdentityMode,
		SignalsEnabled: e.SignalsEnabled, Options: options, Filter: filter, ContentLevel: e.ContentLevel,
	}, nil
}

// needsSecretsDir reports whether a definition names a secret file.
func needsSecretsDir(def SinkDefinition) bool {
	for _, key := range sinkTypes[def.Type].secretFiles {
		if _, ok := def.Options[key]; ok {
			return true
		}
	}
	return false
}

// secretPath is the path of a secret file a definition names ("" when it
// names none).
func secretPath(dir string, def SinkDefinition, key string) string {
	name := optionString(def.Options, key)
	if name == "" {
		return ""
	}
	return filepath.Join(dir, name)
}

// checkSecretFiles reads every secret file the operator sinks name, once,
// so a missing or malformed file refuses the boot instead of stalling the
// export. The error names the sink and the option, never the content.
func (o OperatorSinks) checkSecretFiles() error {
	for _, def := range o.Sinks {
		if path := secretPath(o.SecretsDir, def, OptionKeysFile); path != "" {
			if _, err := FileKeySource(path, nil); err != nil {
				return fmt.Errorf("%w: %s sink %q: %s: %w", ErrInvalidConfig, EnvSinksFile, def.Name, OptionKeysFile, err)
			}
		}
		if path := secretPath(o.SecretsDir, def, OptionHeadersFile); path != "" {
			label := fmt.Sprintf("%s sink %q %s", EnvSinksFile, def.Name, OptionHeadersFile)
			if def.Type == SinkTypeWebhook {
				// The webhook's static headers: one to four, valid names and
				// values (CheckStaticHeaders).
				if _, err := FileStaticHeaderSource(path, label, nil); err != nil {
					return err
				}
				continue
			}
			if _, err := readHeadersFileAt(path, label); err != nil {
				return err
			}
		}
		if path := secretPath(o.SecretsDir, def, OptionHECTokenFile); path != "" {
			if _, err := FileHECTokenSource(path, fmt.Sprintf("%s sink %q %s", EnvSinksFile, def.Name, OptionHECTokenFile), nil); err != nil {
				return err
			}
		}
		if path := secretPath(o.SecretsDir, def, OptionOAuth2SecretFile); path != "" {
			if _, err := FileOAuthClientSecret(path, fmt.Sprintf("%s sink %q %s", EnvSinksFile, def.Name, OptionOAuth2SecretFile), nil); err != nil {
				return err
			}
		}
		if path := secretPath(o.SecretsDir, def, OptionOAuth2KeyFile); path != "" {
			load := FileClientKey
			if def.Type == SinkTypeSyslog {
				load = FileTLSClientKey
			}
			if _, err := load(path, fmt.Sprintf("%s sink %q %s", EnvSinksFile, def.Name, OptionOAuth2KeyFile), nil); err != nil {
				return err
			}
		}
	}
	return nil
}
