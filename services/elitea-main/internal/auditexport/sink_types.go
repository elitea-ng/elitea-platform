package auditexport

// The sink type registry (ADR-0058 section 6 "Sink registry", issue 2388,
// E4.1a). One table says which sink types exist, which formats, framings
// and authentication modes each accepts, which non-secret options it reads
// and which secret files it needs. The database does not repeat it (shared
// 0371 checks only the shape of the values), so a later story adds a type,
// a format or a framing here, without a migration:
//
//   - E4.1c (#2661) added the framings json_array and ndjson and the
//     webhook's maxBatchBytes;
//   - E4.4 (#2391) added the static_header modes, E4.14 (#2401) added
//     oauth2_client_credentials (oauth2.go), whose secrets depend on its
//     client authentication: so the secrets a sink reads are a function of
//     its whole definition (secretReads), not of its auth mode alone;
//   - E4.5 (#2392) added the syslog type (syslog.go), with the formats
//     cef and json and the framing octet_counting;
//   - E4.6 (#2393) and E4.7 (#2394) add the ocsf and splunk_hec formats;
//     splunk_hec brings the auth mode hec_token, the sealed secret
//     hec_token, the file option hecTokenFile and its own options (ack,
//     ack_timeout, source, sourcetype, index, host), all checked in
//     checkFormatDefinition (hec.go).

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
)

// The sink types of this release.
const (
	SinkTypeOTLP    = "otlp"
	SinkTypeWebhook = "webhook"
	// SinkTypeSyslog is RFC 5424 over TLS (RFC 5425) with octet counting
	// (E4.5, syslog.go).
	SinkTypeSyslog = "syslog"
)

// The formats, framings and authentication modes of this release.
const (
	FormatElitea = "elitea"
	// FormatOCSF is pure OCSF 1.1.0 JSON (E4.6, #2393), webhook only. Its
	// projection is the mapper of securitysignal/ocsf, installed by
	// RegisterWebhookFormat.
	FormatOCSF      = "ocsf"
	FramingEnvelope = "envelope"
	AuthModeHMAC    = "hmac"
	AuthModeHeaders = "headers"
)

// The option keys a record's options may hold. The *File keys name a file
// under the secrets directory (main.auditExport.mountPath); the file holds
// the secret, the record only its name.
const (
	OptionProtocol        = "protocol"
	OptionHeadersFile     = "headersFile"
	OptionKeysFile        = "keysFile"
	OptionEgressAllowlist = "egressAllowlist"
)

// commonOptions are the options every sink type reads: they belong to the
// pipeline every sink runs through (Wrap), not to a transport, so a type
// added later takes them without a change here. max_backoff is the cap of
// the back-off between offers of a failing sink (E4.16, sink_health.go).
var commonOptions = []string{OptionMaxBackoff}

// sinkFormats is every body format a sink may name. A format a type does
// not accept is refused by that type's spec.
var sinkFormats = []string{FormatElitea, FormatOCSF, FormatSplunkHEC, FormatCEF, FormatJSON}

// sinkTypeSpec is what one sink type accepts.
type sinkTypeSpec struct {
	// formats, framings and authModes: the first is the default.
	formats   []string
	framings  []string
	authModes []string
	// targetKey is the key of the sinks file entry that holds the target
	// (url or endpoint).
	targetKey string
	// options are the non-secret option keys this type reads.
	options []string
	// secretFiles are the option keys that name a mounted secret file.
	secretFiles []string
	// fileReads answers the secret files a definition reads: an operator
	// sink must name every required one, and may name no file outside
	// required and optional. Nil reads every file of secretFiles, none
	// required.
	fileReads func(def SinkDefinition) secretReads
	// sealedSecrets are the secret names an administrator sink of this
	// type stores sealed in its record (E4.3a, sinkstore.go). An
	// administrator sink never names a mounted file. Every type also takes
	// SecretPseudonymKey.
	sealedSecrets []string
	// sealedReads answers the sealed secrets a definition reads: an
	// administrator sink must hold every required one, and is given none
	// outside required and optional (the pseudonym key is read by every
	// sink). Nil reads every one of sealedSecrets, none required.
	sealedReads func(def SinkDefinition) secretReads
	// maxBatchBytes reports whether the type reads max_batch_bytes (the
	// webhook, E4.1c). A type that does not refuses a value, never silently
	// ignoring it.
	maxBatchBytes bool
	// checkTarget validates a target with the record's options.
	checkTarget func(target string, options map[string]any) error
	// checkOptions validates the non-secret options.
	checkOptions func(options map[string]any) error
}

var sinkTypes = map[string]sinkTypeSpec{
	SinkTypeOTLP: {
		formats:       []string{FormatElitea},
		framings:      []string{FramingEnvelope},
		authModes:     []string{AuthModeHeaders},
		targetKey:     "endpoint",
		options:       []string{OptionProtocol},
		secretFiles:   []string{OptionHeadersFile},
		sealedSecrets: []string{SecretOTLPHeaders},
		checkTarget:   checkOTLPTarget,
		checkOptions:  checkOTLPOptions,
	},
	SinkTypeWebhook: {
		formats:       []string{FormatElitea, FormatOCSF, FormatSplunkHEC},
		framings:      []string{FramingEnvelope, FramingJSONArray, FramingNDJSON},
		authModes:     webhookAuthModes,
		targetKey:     "url",
		options:       append(append([]string{OptionEgressAllowlist, OptionDataCollectionRuleID, OptionEntraTenantID}, hecOptionKeys...), oauth2OptionKeys...),
		secretFiles:   []string{OptionKeysFile, OptionHeadersFile, OptionHECTokenFile, OptionOAuth2SecretFile, OptionOAuth2KeyFile},
		fileReads:     webhookFileReads,
		sealedSecrets: []string{SecretHMACKeys, SecretStaticHeaders, SecretHECToken, SecretOAuthClientSecret, SecretOAuthClientKey},
		sealedReads:   webhookSealedReads,
		maxBatchBytes: true,
		checkTarget:   checkWebhookTarget,
		checkOptions:  checkWebhookOptions,
	},
	SinkTypeSyslog: {
		formats:       []string{FormatCEF, FormatJSON},
		framings:      []string{FramingOctetCounting},
		authModes:     []string{AuthModeTLS},
		targetKey:     "url",
		options:       syslogOptionKeys,
		secretFiles:   []string{OptionClientKeyFile},
		sealedSecrets: []string{SecretClientKey},
		checkTarget:   checkSyslogTarget,
		checkOptions:  checkSyslogOptions,
	},
}

// secretReads are the secrets (file option keys, or sealed names) one
// definition reads.
type secretReads struct {
	required, optional []string
}

func (r secretReads) all() []string { return append(slices.Clone(r.required), r.optional...) }

// fileReadsOf answers the secret files def reads.
func fileReadsOf(def SinkDefinition) secretReads {
	spec := sinkTypes[def.Type]
	if spec.fileReads == nil {
		return secretReads{optional: slices.Clone(spec.secretFiles)}
	}
	return spec.fileReads(def)
}

// sealedReadsOf answers the sealed secrets def reads, the pseudonym key
// aside.
func sealedReadsOf(def SinkDefinition) secretReads {
	spec := sinkTypes[def.Type]
	if spec.sealedReads == nil {
		return secretReads{optional: slices.Clone(spec.sealedSecrets)}
	}
	return spec.sealedReads(def)
}

// webhookFileReads: the files of the auth mode, all required; for OAuth2
// the file of its client authentication.
func webhookFileReads(def SinkDefinition) secretReads {
	if def.AuthMode == AuthModeOAuth2 {
		return secretReads{required: oauth2SecretFiles[optionString(def.Options, OptionOAuth2ClientAuth)]}
	}
	return secretReads{required: slices.Clone(webhookAuthSecretFiles[def.AuthMode])}
}

// webhookSealedReads: the sealed secrets of the auth mode, all required;
// for OAuth2 the secret of its client authentication.
func webhookSealedReads(def SinkDefinition) secretReads {
	if def.AuthMode == AuthModeOAuth2 {
		return secretReads{required: oauth2SealedSecrets[optionString(def.Options, OptionOAuth2ClientAuth)]}
	}
	return secretReads{required: slices.Clone(webhookAuthSealedSecrets[def.AuthMode])}
}

// SinkTypes lists the sink types of this release, sorted.
func SinkTypes() []string {
	out := make([]string, 0, len(sinkTypes))
	for name := range sinkTypes {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// SinkFormats lists the formats of this release.
func SinkFormats() []string { return slices.Clone(sinkFormats) }

// secretFileNameRe is a plain file name: no directory, no leading dot.
var secretFileNameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)

// maxTargetLength bounds a target; shared 0371 checks the same bound.
const maxTargetLength = 2048

// errDefinition is the base of every definition refusal. Its texts name the
// field, never a value: a target may be a capability URL.
var errDefinition = errors.New("invalid sink definition")

func definitionError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errDefinition, fmt.Sprintf(format, args...))
}

// checkDefinition validates an operator definition against the registry
// and fills the defaults. Secret file names are checked for shape; that the
// file exists and parses is checked when the sink is built.
func checkDefinition(def *SinkDefinition) error {
	return checkDefinitionFor(SinkOriginOperator, def)
}

// checkDefinitionFor is checkDefinition for a record of origin. An
// administrator or project record names no mounted secret file (its secrets
// are sealed in the record, E4.3a), and its private egress names may open
// only its own target's host: the target itself is checked against the
// operator allowlist (E4.2).
func checkDefinitionFor(origin string, def *SinkDefinition) error {
	spec, ok := sinkTypes[def.Type]
	if !ok {
		return definitionError("type must be one of %s", strings.Join(SinkTypes(), ", "))
	}
	if def.Format == "" {
		def.Format = spec.formats[0]
	}
	if !slices.Contains(sinkFormats, def.Format) || !slices.Contains(spec.formats, def.Format) {
		return definitionError("format must be one of %s for type %s", strings.Join(spec.formats, ", "), def.Type)
	}
	if def.Framing == "" {
		def.Framing = spec.framings[0]
		if def.Format == FormatOCSF {
			def.Framing = FramingJSONArray
		}
	}
	if !slices.Contains(spec.framings, def.Framing) {
		return definitionError("framing must be one of %s for type %s", strings.Join(spec.framings, ", "), def.Type)
	}
	if def.Format == FormatOCSF && def.Framing == FramingEnvelope {
		// The envelope names schema elitea.audit.v1: it cannot hold OCSF
		// events.
		return definitionError("format ocsf takes framing json_array (the default) or ndjson, not envelope")
	}
	if def.AuthMode == "" {
		def.AuthMode = spec.authModes[0]
		if def.Format == FormatSplunkHEC {
			def.AuthMode = AuthModeHECToken
		}
	}
	if !slices.Contains(spec.authModes, def.AuthMode) {
		return definitionError("authMode must be one of %s for type %s", strings.Join(spec.authModes, ", "), def.Type)
	}
	if def.MaxBatchBytes != nil && !spec.maxBatchBytes {
		return definitionError("maxBatchBytes is not supported for type %s", def.Type)
	}
	if def.MaxBatchBytes != nil && (*def.MaxBatchBytes < MinMaxBatchBytes || *def.MaxBatchBytes > MaxMaxBatchBytes) {
		return definitionError("maxBatchBytes must be %d (16 KiB) to %d (4 MiB)", MinMaxBatchBytes, MaxMaxBatchBytes)
	}
	if def.Options == nil {
		def.Options = map[string]any{}
	}
	for key := range def.Options {
		if !slices.Contains(spec.options, key) && !slices.Contains(spec.secretFiles, key) && !slices.Contains(commonOptions, key) {
			return definitionError("option %q is not an option of type %s", key, def.Type)
		}
	}
	if err := checkMaxBackoff(def.Options); err != nil {
		return err
	}
	sealed := origin != SinkOriginOperator
	for _, key := range spec.secretFiles {
		raw, present := def.Options[key]
		if sealed && present {
			return definitionError("%s names a mounted file, which only an operator sink may do; store the secret with the sink", key)
		}
		if !present {
			continue
		}
		name, ok := raw.(string)
		if !ok || !secretFileNameRe.MatchString(name) {
			return definitionError("%s must be a file name in the mounted Secret (letters, digits, '.', '_' and '-', no directory)", key)
		}
	}
	if err := spec.checkOptions(def.Options); err != nil {
		return err
	}
	if err := checkAuthOptions(origin, def); err != nil {
		return err
	}
	if err := checkSyslogOrigin(origin, def); err != nil {
		return err
	}
	files := fileReadsOf(*def).all()
	for _, key := range spec.secretFiles {
		if _, present := def.Options[key]; present && !slices.Contains(files, key) {
			return definitionError("%s is not read by authMode %s of type %s", key, def.AuthMode, def.Type)
		}
	}
	if def.Target == "" {
		return definitionError("%s is required", spec.targetKey)
	}
	if len(def.Target) > maxTargetLength {
		return definitionError("%s is longer than %d characters", spec.targetKey, maxTargetLength)
	}
	if err := spec.checkTarget(def.Target, def.Options); err != nil {
		return err
	}
	if err := checkLogsIngestion(def); err != nil {
		return err
	}
	if err := checkFormatDefinition(def); err != nil {
		return err
	}
	if sealed {
		return checkOwnEgress(def)
	}
	return nil
}

// checkOwnEgress refuses private egress names of an administrator or
// project sink other than its own target's host: such a name would open a
// private range for a destination the operator allowlist never saw.
func checkOwnEgress(def *SinkDefinition) error {
	names := optionStrings(def.Options, OptionEgressAllowlist)
	if len(names) == 0 {
		return nil
	}
	host, err := targetHost(def.Type, def.Target)
	if err != nil {
		return err
	}
	token, err := tokenHost(def.Type, def.AuthMode, def.Options)
	if err != nil {
		return err
	}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if !strings.EqualFold(name, host) && (token == "" || !strings.EqualFold(name, token)) {
			return definitionError("options.%s may name only the target's own host (and an OAuth2 sink's token endpoint host) for a sink that is not an operator sink", OptionEgressAllowlist)
		}
	}
	return nil
}

// The sealed secret names of an administrator sink (E4.3a). E4.7 added
// hec_token (hec.go), E4.14 oauth_client_secret and oauth_client_key
// (oauth2.go), E4.5 client_key (syslog.go).
const (
	// SecretHMACKeys is the webhook's signing key document, in the form
	// of the operator's key file ({"keys":[{"id","secret","created"}]}).
	SecretHMACKeys = "hmac_keys"
	// SecretOTLPHeaders is the OTLP sink's headers, a JSON object of header
	// names to values.
	SecretOTLPHeaders = "otlp_headers"
	// SecretStaticHeaders is the webhook's static_header headers (E4.4), a
	// JSON object of one to four header names to values, the form of the
	// operator's headers file.
	SecretStaticHeaders = "static_headers"
	// SecretPseudonymKey is a pseudonymous sink's pseudonym key document
	// (the symmetric key file form of internal/securitysignal/keys).
	SecretPseudonymKey = "pseudonym_key"
)

// webhookAuthSealedSecrets maps a webhook auth mode to the sealed secrets
// of an administrator sink it reads, as webhookAuthSecretFiles does for the
// files of an operator sink.
var webhookAuthSealedSecrets = map[string][]string{
	AuthModeHMAC:             {SecretHMACKeys},
	AuthModeStaticHeader:     {SecretStaticHeaders},
	AuthModeStaticHeaderHMAC: {SecretStaticHeaders, SecretHMACKeys},
	AuthModeHECToken:         {SecretHECToken},
}

// SealedSecretNames lists the secret names a sink of typ may store, sorted.
func SealedSecretNames(typ string) []string {
	spec, ok := sinkTypes[typ]
	if !ok {
		return nil
	}
	out := append(slices.Clone(spec.sealedSecrets), SecretPseudonymKey)
	slices.Sort(out)
	return out
}

// requiredSealedSecretNames lists the secret names a sink of def must
// hold.
func requiredSealedSecretNames(def SinkDefinition) []string {
	return sealedReadsOf(def).required
}

// sealedSecretUnread reports whether a sink of def does not read the
// sealed secret name (the pseudonym key is read by every sink).
func sealedSecretUnread(def SinkDefinition, name string) bool {
	if name == SecretPseudonymKey {
		return false
	}
	return !slices.Contains(sealedReadsOf(def).all(), name)
}

// requireSecretFiles checks that an operator sink names every secret file
// its definition reads. An administrator sink holds its secrets sealed in
// the database (E4.3a), not in files, so the check is the sinks file's.
func requireSecretFiles(def SinkDefinition) error {
	for _, key := range fileReadsOf(def).required {
		if _, present := def.Options[key]; !present {
			return definitionError("%s is required for type %s with authMode %s", key, def.Type, def.AuthMode)
		}
	}
	return nil
}

// optionString reads a string option ("" when absent).
func optionString(options map[string]any, key string) string {
	s, _ := options[key].(string)
	return s
}

// optionStrings reads a list-of-strings option.
func optionStrings(options map[string]any, key string) []string {
	raw, _ := options[key].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func checkOTLPOptions(options map[string]any) error {
	raw, present := options[OptionProtocol]
	if !present {
		return nil
	}
	switch p, _ := raw.(string); observability.LogsProtocol(p) {
	case observability.LogsProtocolHTTP, observability.LogsProtocolGRPC:
		return nil
	default:
		return definitionError("options.%s must be http or grpc", OptionProtocol)
	}
}

func checkOTLPTarget(target string, options map[string]any) error {
	protocol := optionString(options, OptionProtocol)
	if protocol == "" || protocol == string(observability.LogsProtocolHTTP) {
		u, err := url.Parse(target)
		if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return definitionError("endpoint must be an http(s) base URL without credentials for the http protocol")
		}
		if u.RawQuery != "" || u.Fragment != "" || strings.Contains(target, "?") || strings.Contains(target, "#") {
			return definitionError("endpoint must not carry a query string or fragment (a token there would be stored in clear); put headers in headersFile")
		}
		return nil
	}
	if strings.ContainsAny(target, " \t\r\n@") {
		return definitionError("endpoint must be host:port or a URL without credentials for the grpc protocol")
	}
	return nil
}

func checkWebhookOptions(options map[string]any) error {
	raw, present := options[OptionEgressAllowlist]
	if !present {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		return definitionError("options.%s must be a list of hosts, *. wildcards or CIDR blocks", OptionEgressAllowlist)
	}
	for _, v := range list {
		if s, ok := v.(string); !ok || strings.TrimSpace(s) == "" {
			return definitionError("options.%s must be a list of hosts, *. wildcards or CIDR blocks", OptionEgressAllowlist)
		}
	}
	return nil
}

func checkWebhookTarget(target string, options map[string]any) error {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return definitionError("url must be an http(s) URL without credentials")
	}
	// The target is stored in the record and rendered in a ConfigMap: a
	// token in the query or fragment would be a secret there. Credentials
	// travel in the signature and, with E4.4, in headers from secret files.
	if u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(target, "?") || strings.Contains(target, "#") {
		return definitionError("url must not carry a query string or fragment (a token there would be stored in clear); put credentials in a secret file")
	}
	// Plain http carries audit evidence in clear: only to a receiver the
	// operator named in the egress allowlist, as for the environment sink.
	if u.Scheme == "http" && len(optionStrings(options, OptionEgressAllowlist)) == 0 {
		return definitionError("url must be https unless options.%s names the receiver", OptionEgressAllowlist)
	}
	return nil
}
