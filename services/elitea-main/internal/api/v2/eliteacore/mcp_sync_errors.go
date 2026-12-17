package eliteacore

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
)

// mcpDiscoveryGenericFailure is the sentence of a failure this file cannot
// name. It is the one Load Tools always answered before issue 3954.
const mcpDiscoveryGenericFailure = "MCP tool discovery failed"

// mcpUnreachableHostMessage is the one sentence for a host name that does not
// resolve AND for any destination the egress guard refuses (an internal
// address, a port it does not open): see below.
const mcpUnreachableHostMessage = "The MCP server could not be reached from this deployment: its host name " +
	"does not resolve, or the host or port is not one this deployment connects to. Check the host name and " +
	"port in the URL."

// mcpNotTLSMessage is a server that did not answer the TLS handshake with TLS
// at all: an https URL pointed at a plain-HTTP port.
const mcpNotTLSMessage = "The MCP server did not answer with TLS. Check the scheme and the port in the URL: " +
	"an https URL must name a port that serves HTTPS."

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
		return "The secure connection to the MCP server failed: its TLS certificate is not trusted or does not " +
			"match the host name. Check the URL, or ask an administrator to add the server's certificate authority."
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return fmt.Sprintf("The MCP server did not answer within %d seconds. Check that the server is running "+
			"and the URL is right, or raise the timeout.", int(timeout/time.Second))
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return "The MCP server refused the connection. Check the port in the URL and that the server is running."
	}
	if errors.Is(err, syscall.ECONNRESET) {
		return "The MCP server closed the connection before it answered. Check that the URL names an MCP endpoint."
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
	switch {
	case status == http.StatusForbidden:
		return "The MCP server refused access (HTTP 403). Check the credentials in the headers or the " +
			"permissions of the account they belong to."
	case status == http.StatusNotFound:
		return "The MCP server has no MCP endpoint at this URL (HTTP 404). Check the path: it usually ends in /mcp."
	case status == http.StatusMethodNotAllowed || status == http.StatusNotAcceptable ||
		status == http.StatusUnsupportedMediaType:
		return fmt.Sprintf("The URL does not answer as a streamable HTTP MCP endpoint (HTTP %d). Check the "+
			"path: it usually ends in /mcp.", status)
	case status == http.StatusTooManyRequests:
		return "The MCP server is limiting requests (HTTP 429). Try again later."
	case status >= 500:
		return fmt.Sprintf("The MCP server failed to answer (HTTP %d). Try again later, or check the server.", status)
	default:
		return fmt.Sprintf("The MCP server refused the request (HTTP %d). Check the URL and the headers.", status)
	}
}
