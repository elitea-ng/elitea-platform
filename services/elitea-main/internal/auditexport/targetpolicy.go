package auditexport

// The operator allowlist of export sink targets (ADR-0058 section 6
// "Targets" and "An allowlist entry names a tenant, not a vendor", story
// E4.2, issue 2389).
//
// An administrator or project sink may send only to a target an entry of
// main.auditExport.allowedTargets admits (ELITEA_AUDIT_EXPORT_ALLOWED_TARGETS_FILE).
// Operator sinks (the sinks file and the two environment sinks) are not
// subject to it: the operator wrote them. An empty list means only operator
// sinks exist.
//
// An entry names a tenant, not a vendor:
//
//   - a tenant-specific host (the HEC host of a Splunk stack, a data
//     collection endpoint of Azure Monitor), with, for the Logs Ingestion
//     API (ingest.monitor.azure.com), the data collection rule id and the
//     Entra tenant id that pin it;
//   - or a host on a multi-tenant vendor domain (one that may be shared
//     by every tenant of the vendor), always with the keyed
//     fingerprints of the credentials the operator approved: HMAC-SHA256
//     under the deployment HMAC key (E0.14a), never a bare hash (a
//     guessable API key would be exposed by one). A match by host alone is
//     never enough for such an entry.
//
// A wildcard on a multi-tenant vendor domain (multiTenantVendorSuffixes)
// would admit every tenant of that vendor, a personal account too: it is
// refused at chart render (templates/main/_audit-export-targets.tpl) and at
// start. The two lists are held equal by scripts/ci/check-audit-export-suffixes.mjs.
//
// Check compares the configured host, never a DNS answer; the guarded
// dialer (egress.NewForSurface(SurfaceAuditExport)) still checks every
// resolved address at connect time. It runs at save (E4.3a calls it) and
// again before every send (TargetCheckedSink), so a change to the list
// applies to the sinks that exist.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// EnvAllowedTargetsFile names the rendered allowlist file.
const EnvAllowedTargetsFile = "ELITEA_AUDIT_EXPORT_ALLOWED_TARGETS_FILE"

// multiTenantVendorSuffixes are domains whose hosts serve every tenant of a
// vendor: a wildcard on one of them (or a subdomain of one) is refused.
// Keep equal to $vendorSuffixes of templates/main/_audit-export-targets.tpl.
var multiTenantVendorSuffixes = []string{
	"splunkcloud.com",
	"datadoghq.com",
	"datadoghq.eu",
	"ingest.monitor.azure.com",
	"elastic-cloud.com",
	"chronicle.security",
	"googleapis.com",
}

// MultiTenantVendorSuffixes lists the refused wildcard domains.
func MultiTenantVendorSuffixes() []string { return slices.Clone(multiTenantVendorSuffixes) }

// logsIngestionSuffix is the Azure Monitor Logs Ingestion API's domain: an
// entry for it must pin the data collection rule and the Entra tenant.
const logsIngestionSuffix = "ingest.monitor.azure.com"

// The options of a sink the target check reads: the Logs Ingestion ids
// (non-secret; the token endpoint of E4.14 carries the tenant too).
const (
	OptionDataCollectionRuleID = "dataCollectionRuleId"
	OptionEntraTenantID        = "entraTenantId"
)

// AllowedTarget is one allowlist entry.
type AllowedTarget struct {
	Host                   string   `json:"host"`
	DataCollectionRuleID   string   `json:"dataCollectionRuleId,omitempty"`
	EntraTenantID          string   `json:"entraTenantId,omitempty"`
	CredentialFingerprints []string `json:"credentialFingerprints,omitempty"`
}

// shared reports whether the entry is for a host shared by every tenant:
// it pins credentials.
func (t AllowedTarget) shared() bool { return len(t.CredentialFingerprints) > 0 }

// matchesHost reports whether host is the entry's host, or under its "*."
// wildcard.
func (t AllowedTarget) matchesHost(host string) bool {
	if suffix, ok := strings.CutPrefix(t.Host, "*."); ok {
		return strings.HasSuffix(host, "."+suffix)
	}
	return host == t.Host
}

// TargetPolicy is the validated allowlist.
type TargetPolicy struct {
	Targets []AllowedTarget
	// Keys is the deployment HMAC key source the fingerprints are keyed
	// with; required when an entry pins a fingerprint.
	Keys securitysignal.KeySource
}

// The refusals of TargetPolicy.Check. Their texts name the field and the
// host, never a credential or a query.
var (
	ErrTargetNotAllowed = errors.New("export sink target is not on main.auditExport.allowedTargets")
	// ErrCredentialNotApproved: a shared intake host whose credential is
	// not among the entry's fingerprints.
	ErrCredentialNotApproved = errors.New("export sink credential is not approved for this shared intake host (main.auditExport.allowedTargets credentialFingerprints)")
)

// TargetSink is what Check reads of a sink.
type TargetSink struct {
	Origin string
	Type   string
	Target string
	// AuthMode names the auth mode, for the token endpoint of
	// oauth2_client_credentials.
	AuthMode string
	Options  map[string]any
	// Credentials are the sink's credential values (an API key, a token):
	// read from the sink's sealed or mounted secrets by the caller, compared
	// by keyed fingerprint, never stored or logged.
	Credentials [][]byte
}

// TargetChecked reports whether a sink of origin is subject to the
// allowlist: administrator and project sinks are; operator sinks are not.
func TargetChecked(origin string) bool {
	return origin == SinkOriginAdministrator || origin == SinkOriginProject
}

// Check refuses an administrator or project sink whose target no entry
// admits. An operator sink always passes.
func (p TargetPolicy) Check(s TargetSink) error {
	if !TargetChecked(s.Origin) {
		return nil
	}
	host, err := targetHost(s.Type, s.Target)
	if err != nil {
		return err
	}
	if err := p.checkHost(host, s); err != nil {
		return err
	}
	// The token endpoint of an OAuth2 sink (E4.14) is a destination too:
	// the client credential goes there. It must be admitted as the target
	// is.
	token, err := tokenHost(s.Type, s.AuthMode, s.Options)
	if err != nil || token == "" {
		return err
	}
	if err := p.checkHost(token, s); err != nil {
		return fmt.Errorf("the token endpoint (options.%s): %w", OptionOAuth2TokenURL, err)
	}
	return nil
}

// checkHost refuses host when no entry admits it for s.
func (p TargetPolicy) checkHost(host string, s TargetSink) error {
	var credentialRefused bool
	for _, t := range p.Targets {
		if !t.matchesHost(host) {
			continue
		}
		if strings.HasSuffix(host, "."+logsIngestionSuffix) || host == logsIngestionSuffix {
			if optionString(s.Options, OptionDataCollectionRuleID) != t.DataCollectionRuleID ||
				optionString(s.Options, OptionEntraTenantID) != t.EntraTenantID {
				continue
			}
		}
		if t.shared() {
			ok, err := p.credentialApproved(t, s.Credentials)
			if err != nil {
				return err
			}
			if !ok {
				credentialRefused = true
				continue
			}
		}
		return nil
	}
	if credentialRefused {
		return fmt.Errorf("%w: %s", ErrCredentialNotApproved, host)
	}
	return fmt.Errorf("%w: %s", ErrTargetNotAllowed, host)
}

// credentialApproved reports whether one of the sink's credentials has a
// fingerprint the entry pins, under the key the fingerprint names.
func (p TargetPolicy) credentialApproved(t AllowedTarget, credentials [][]byte) (bool, error) {
	if len(credentials) == 0 {
		return false, nil
	}
	keys, err := digestKeys(p.Keys)
	if err != nil {
		return false, err
	}
	for _, pinned := range t.CredentialFingerprints {
		keyID, _, _ := strings.Cut(pinned, ":")
		for _, k := range keys {
			if k.ID != keyID {
				continue
			}
			for _, c := range credentials {
				if hmac.Equal([]byte(CredentialFingerprint(k, c)), []byte(pinned)) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

// ErrNoFingerprintKey: an entry pins a credential fingerprint and the
// deployment HMAC key is missing.
var ErrNoFingerprintKey = errors.New("main.auditExport.allowedTargets pins credential fingerprints, and the deployment HMAC key (main.securitySignals.keys, ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE) is not held")

func digestKeys(ks securitysignal.KeySource) ([]securitysignal.DigestKey, error) {
	if ks == nil {
		return nil, ErrNoFingerprintKey
	}
	keys, err := ks.DigestKeys()
	if err != nil || len(keys) == 0 {
		return nil, ErrNoFingerprintKey
	}
	return keys, nil
}

// fingerprintLabel separates the credential fingerprint from every other
// keyed digest of the deployment key.
const fingerprintLabel = "elitea.audit_export.credential.v1"

// CredentialFingerprint is "<key id>:<hex HMAC-SHA256(key, label, credential)>":
// what `elitea-main audit-export fingerprint` prints and an entry pins.
func CredentialFingerprint(key securitysignal.DigestKey, credential []byte) string {
	mac := hmac.New(sha256.New, key.Secret)
	for _, field := range [][]byte{[]byte(fingerprintLabel), bytes.TrimSpace(credential)} {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(field)))
		_, _ = mac.Write(n[:])
		_, _ = mac.Write(field)
	}
	return key.ID + ":" + hex.EncodeToString(mac.Sum(nil))
}

// NewestDigestKey is the newest deployment HMAC key, the one the
// fingerprint helper keys with.
func NewestDigestKey(ks securitysignal.KeySource) (securitysignal.DigestKey, error) {
	keys, err := digestKeys(ks)
	if err != nil {
		return securitysignal.DigestKey{}, err
	}
	newest := keys[0]
	for _, k := range keys[1:] {
		if k.Created.After(newest.Created) {
			newest = k
		}
	}
	return newest, nil
}

// targetHost is the lower-case host a sink of typ sends to.
func targetHost(typ, target string) (string, error) {
	raw := strings.TrimSpace(target)
	if raw == "" {
		return "", definitionError("the target is required")
	}
	if !strings.Contains(raw, "://") {
		// host:port (an OTLP gRPC endpoint, a syslog receiver).
		host, _, err := net.SplitHostPort(raw)
		if err != nil {
			host = raw
		}
		return strings.ToLower(strings.TrimSuffix(host, ".")), nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", definitionError("the target of type %s must name a host", typ)
	}
	return strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")), nil
}

// allowedHostRe is an entry's host: a lower-case DNS name, or "*." and one.
var allowedHostRe = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// fingerprintRe is a pinned fingerprint: a key id and 64 hex digits.
var fingerprintRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}:[0-9a-f]{64}$`)

// maxAllowedTargets bounds the list.
const maxAllowedTargets = 256

// ParseAllowedTargets validates the rendered file ({"targets": [...]}). Every
// error wraps ErrInvalidConfig and names the entry by position and host.
// hasKey says whether the deployment HMAC key is held: without it an entry
// that pins fingerprints is refused, naming the key.
func ParseAllowedTargets(raw []byte, hasKey bool) ([]AllowedTarget, error) {
	fail := func(format string, args ...any) ([]AllowedTarget, error) {
		return nil, fmt.Errorf("%w: %s %s", ErrInvalidConfig, EnvAllowedTargetsFile, fmt.Sprintf(format, args...))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var doc struct {
		Targets []AllowedTarget `json:"targets"`
	}
	if err := dec.Decode(&doc); err != nil {
		return fail("is not the expected JSON document (a {\"targets\"} object whose entries hold host, dataCollectionRuleId, entraTenantId and credentialFingerprints)")
	}
	if len(doc.Targets) > maxAllowedTargets {
		return fail("lists more than %d targets", maxAllowedTargets)
	}
	for i, t := range doc.Targets {
		at := fmt.Sprintf("main.auditExport.allowedTargets[%d]", i)
		if !allowedHostRe.MatchString(t.Host) {
			return fail("%s: host must be a lower-case host name or *. and one, without a scheme, port or path", at)
		}
		at = fmt.Sprintf("%s (%s)", at, t.Host)
		if suffix, wildcard := strings.CutPrefix(t.Host, "*."); wildcard {
			if vendor := vendorDomainOf(suffix); vendor != "" {
				return fail("%s: a wildcard on the multi-tenant vendor domain %s admits every tenant of that vendor; name the tenant's own host (and pin its ids or credential fingerprints)", at, vendor)
			}
		}
		bare := strings.TrimPrefix(t.Host, "*.")
		logsIngestion := bare == logsIngestionSuffix || strings.HasSuffix(bare, "."+logsIngestionSuffix)
		if logsIngestion && (t.DataCollectionRuleID == "" || t.EntraTenantID == "") {
			return fail("%s: a Logs Ingestion host needs dataCollectionRuleId and entraTenantId, which pin the tenant", at)
		}
		// A host on a multi-tenant vendor domain may serve every tenant
		// (a shared intake): a match by host alone is never enough there,
		// so it pins the approved credentials. The Logs Ingestion ids pin
		// the tenant instead.
		if vendor := vendorDomainOf(bare); vendor != "" && !logsIngestion && !t.shared() {
			return fail("%s: a host on the multi-tenant vendor domain %s needs credentialFingerprints (`elitea-main audit-export fingerprint`), which pin the tenant", at, vendor)
		}
		for _, fp := range t.CredentialFingerprints {
			if !fingerprintRe.MatchString(fp) {
				return fail("%s: credentialFingerprints must be what `elitea-main audit-export fingerprint` prints (<key id>:<64 hex digits>)", at)
			}
		}
		if t.shared() && !hasKey {
			return fail("%s: pins credential fingerprints, and the deployment HMAC key %s is not held", at, "ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE")
		}
	}
	return doc.Targets, nil
}

// vendorDomainOf answers the multi-tenant vendor domain host is, or is
// under, or "".
func vendorDomainOf(host string) string {
	for _, vendor := range multiTenantVendorSuffixes {
		if host == vendor || strings.HasSuffix(host, "."+vendor) {
			return vendor
		}
	}
	return ""
}

// readAllowedTargetsFile reads and validates the file at path.
func readAllowedTargetsFile(path string, hasKey bool) ([]AllowedTarget, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("%w: %s must be an absolute path", ErrInvalidConfig, EnvAllowedTargetsFile)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %s cannot be read: %v", ErrInvalidConfig, EnvAllowedTargetsFile, err)
	}
	if info.Size() > maxSinksFileSize {
		return nil, fmt.Errorf("%w: %s is larger than %d bytes", ErrInvalidConfig, EnvAllowedTargetsFile, maxSinksFileSize)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %s cannot be read: %v", ErrInvalidConfig, EnvAllowedTargetsFile, err)
	}
	return ParseAllowedTargets(raw, hasKey)
}

// TargetCheckedSink checks a sink's target against the policy before every
// send, so a change to the list applies to an existing sink: a refused send
// is a transient failure (the positions stay, the lag alert shows it, and
// nothing is lost when the entry comes back).
type TargetCheckedSink struct {
	Sink
	Policy func() TargetPolicy
	Target TargetSink
}

// Send implements Sink.
func (t TargetCheckedSink) Send(ctx context.Context, events []Event) error {
	if err := t.Policy().Check(t.Target); err != nil {
		return fmt.Errorf("sink %s: %w", t.Name(), err)
	}
	return t.Sink.Send(ctx, events)
}

// GuardedDialer is the dialer of a stream sink (syslog over TLS, E4.5,
// syslog.go):
// every connection through the egress guard of the audit export surface,
// which refuses private, link-local, multicast and metadata addresses
// unless the allowlist names them, and re-resolves on every dial.
type GuardedDialer interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}

// NewGuardedDialer builds the audit export's guarded dialer over the
// private-destination allowlist (the egressAllowlist option).
func NewGuardedDialer(allowlist []string) (GuardedDialer, error) {
	return guardedDialer(allowlist)
}
