package refusalsignal

// The sub-application host's clone destination refusal (ADR-0058 section 3,
// story E3.5c, issue 2375).
//
// The DeepWiki runner of services/elitea-subapp-host refuses a clone whose
// Git host is not on the deployment's Git-host allowlist (GIT_ALLOWLIST,
// fail-closed when empty) before any credential is used. Each refusal is
// one egress.host_refused the host reports to Main's security signal
// service. CloneRefusalLabels is the one place that decides what that
// report holds, so the host and the no-content journey in elitea-main
// (internal/securitysignal/signaltest) build the same labels:
//
//   - reason:host-not-allowed (the egress proxy's reason: the destination is
//     not on an allowlist), or reason:bad-target when the request named a
//     repository whose host cannot be read;
//   - engine:<the engine's name>, a fixed name of the host's own;
//   - host:<the Git host>, only when it is a plain host name or IP literal
//     (letters, digits, '.', '-', ':' for IPv6, at most MaxHostBytes): a value
//     that is anything else (a URL, a path, a token, text) is left out, so a
//     caller's text never becomes a label;
//   - execution:<id> when the verified identity names one in the ValidID
//     grammar.
//
// It never holds the repository URL, its path, its userinfo or a token,
// and never the allowlist entries.

import "strings"

// The labels of a clone refusal.
const (
	LabelReason    = "reason:"
	LabelEngine    = "engine:"
	LabelHost      = "host:"
	LabelExecution = "execution:"
)

// The two reasons a clone refusal can carry (the egress proxy's names).
const (
	ReasonHostNotAllowed = "host-not-allowed"
	ReasonBadTarget      = "bad-target"
)

// MaxHostBytes bounds a host label's value: the report service's label
// bound (128 bytes) less the "host:" prefix. A longer host is left out.
const MaxHostBytes = 128 - len(LabelHost)

// CloneRefusal is one refused clone destination.
type CloneRefusal struct {
	// Engine names the engine whose clone was refused ("DeepWiki").
	Engine string
	// Host is the clone destination's host as the request named it; empty
	// when it could not be read.
	Host string
	// ExecutionID is the run of the verified identity, if any.
	ExecutionID string
}

// CloneRefusalLabels are the report's labels, in a fixed order.
func CloneRefusalLabels(r CloneRefusal) []string {
	host := strings.ToLower(strings.TrimSpace(r.Host))
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	reason := ReasonHostNotAllowed
	if host == "" {
		reason = ReasonBadTarget
	}
	labels := []string{LabelReason + reason}
	if ValidID(r.Engine) {
		labels = append(labels, LabelEngine+r.Engine)
	}
	if validHost(host) {
		labels = append(labels, LabelHost+host)
	}
	if ValidID(r.ExecutionID) {
		labels = append(labels, LabelExecution+r.ExecutionID)
	}
	return labels
}

// validHost is a plain host name or IP literal: 1 to MaxHostBytes of
// lower-case letters, digits, '.', '-' and ':', starting with a letter or a
// digit.
func validHost(h string) bool {
	if h == "" || len(h) > MaxHostBytes {
		return false
	}
	if c := h[0]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == ':') {
			return false
		}
	}
	return true
}
