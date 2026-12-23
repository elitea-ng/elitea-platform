package eliteacore

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strings"
	"syscall"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
)

// mcpDiscoveryGenericFailure is the sentence of a failure this file cannot
// name. It is the one Load Tools always answered before issue 3954.
const mcpDiscoveryGenericFailure = "MCP tool discovery failed"

// The sentences live in mcpregistry, shared with the tool list a page reads
// when it opens (#4053).
const (
	mcpUnreachableHostMessage = mcpregistry.UnreachableHostMessage
	mcpNotTLSMessage          = mcpregistry.NotTLSMessage
)

// mcpDiscoveryFailureMessage is the sentence Load Tools shows for a failed
// discovery (issue 3954). It names what went wrong and what to check, as the
// legacy runtime's "DNS resolution failed" toast did, so the person can fix
// the URL or the server instead of retrying blind.
//
// The sentence never carries the cause's own text: a transport error can
// name resolved addresses, and the egress guard's refusal of an internal
// address must read the same as a name that does not resolve, or the route
// becomes a probe for internal host names. The configured URL is the only
// value the caller sees, and the caller sent it.
func mcpDiscoveryFailureMessage(err error, timeout time.Duration) string {
	var retired *mcpregistry.RetiredSSEEndpoint
	if errors.As(err, &retired) {
		return retired.Message()
	}
	var status *mcpregistry.ServerStatusError
	if errors.As(err, &status) {
		return mcpServerStatusMessage(status.Status)
	}
	var required *mcpregistry.AuthorizationRequired
	if errors.As(err, &required) {
		return "The MCP server requires authorization (HTTP 401), and the platform could not start a login " +
			"for it. Check the server's authorization settings or add the credentials it expects in the headers."
	}
	if message := mcpTransportFailureMessage(err, timeout); message != "" {
		return message
	}
	return mcpDiscoveryGenericFailure
}

// mcpTransportFailureMessage names a failure to reach the server, or "".
func mcpTransportFailureMessage(err error, timeout time.Duration) string {
	var dnsErr *net.DNSError
	unresolved := errors.As(err, &dnsErr) && !dnsErr.IsTimeout
	if errors.Is(err, egress.ErrDestinationRefused) || unresolved {
		// A name that does not resolve and a name that resolves only to an
		// address the platform never connects to read the same (see above).
		return mcpUnreachableHostMessage
	}
	// net/http replaces the handshake's RecordHeaderError with this fixed
	// error text when the answer was plain HTTP, so the text is matched too.
	var record tls.RecordHeaderError
	if errors.As(err, &record) || strings.Contains(err.Error(), "server gave HTTP response to HTTPS client") {
		return mcpNotTLSMessage
	}
	if mcpTLSFailure(err) {
		return mcpregistry.TLSUntrustedMessage
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return mcpregistry.TimeoutMessage(int(timeout / time.Second))
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return mcpregistry.ConnectionRefusedMessage
	}
	if errors.Is(err, syscall.ECONNRESET) {
		return mcpregistry.ConnectionClosedMessage
	}
	return ""
}

func mcpTLSFailure(err error) bool {
	var verification *tls.CertificateVerificationError
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	return errors.As(err, &verification) || errors.As(err, &unknownAuthority) || errors.As(err, &hostname) ||
		errors.As(err, &invalid)
}

func mcpServerStatusMessage(status int) string {
	return mcpregistry.ServerStatusMessage(status)
}
