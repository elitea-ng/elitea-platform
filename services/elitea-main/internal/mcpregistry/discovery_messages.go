package mcpregistry

import "fmt"

// The sentences of a failed MCP discovery. Load Tools (mcp_sync_tools) and the
// tool list a page reads when it opens (toolkit_available_tools, #4053) say
// the same thing for the same cause, so both read them from here.
//
// None of them carries the cause's own text: a transport error can name
// resolved addresses or certificate content, and an internal host the egress
// guard refuses must read the same as a name that does not resolve, or the
// route becomes a probe for internal host names.

// UnreachableHostMessage is the one sentence for a host name that does not
// resolve AND for any destination the egress guard refuses (an internal
// address, a port it does not open).
const UnreachableHostMessage = "The MCP server could not be reached from this deployment: its host name " +
	"does not resolve, or the host or port is not one this deployment connects to. Check the host name and " +
	"port in the URL."

// NotTLSMessage is a server that did not answer the TLS handshake with TLS at
// all: an https URL pointed at a plain-HTTP port.
const NotTLSMessage = "The MCP server did not answer with TLS. Check the scheme and the port in the URL: " +
	"an https URL must name a port that serves HTTPS."

// TLSUntrustedMessage is a certificate that is not trusted or does not match
// the host name.
const TLSUntrustedMessage = "The secure connection to the MCP server failed: its TLS certificate is not trusted or does not " +
	"match the host name. Check the URL, or ask an administrator to add the server's certificate authority."

// ConnectionRefusedMessage is a server that refused the connection.
const ConnectionRefusedMessage = "The MCP server refused the connection. Check the port in the URL and that the server is running."

// ConnectionClosedMessage is a connection closed or reset before an answer.
const ConnectionClosedMessage = "The MCP server closed the connection before it answered. Check that the URL names an MCP endpoint."

// TimeoutMessage is a server that did not answer within seconds. A caller that
// does not know the timeout passes 0 and gets the sentence without a number.
func TimeoutMessage(seconds int) string {
	if seconds <= 0 {
		return "The MCP server did not answer in time. Check that the server is running " +
			"and the URL is right, or raise the timeout."
	}
	return fmt.Sprintf("The MCP server did not answer within %d seconds. Check that the server is running "+
		"and the URL is right, or raise the timeout.", seconds)
}

// ServerStatusMessage names the HTTP status a server answered with.
func ServerStatusMessage(status int) string {
	switch {
	case status == 403:
		return "The MCP server refused access (HTTP 403). Check the credentials in the headers or the " +
			"permissions of the account they belong to."
	case status == 404:
		return "The MCP server has no MCP endpoint at this URL (HTTP 404). Check the path: it usually ends in /mcp."
	case status == 405 || status == 406 || status == 415:
		return fmt.Sprintf("The URL does not answer as a streamable HTTP MCP endpoint (HTTP %d). Check the "+
			"path: it usually ends in /mcp.", status)
	case status == 429:
		return "The MCP server is limiting requests (HTTP 429). Try again later."
	case status >= 500:
		return fmt.Sprintf("The MCP server failed to answer (HTTP %d). Try again later, or check the server.", status)
	default:
		return fmt.Sprintf("The MCP server refused the request (HTTP %d). Check the URL and the headers.", status)
	}
}
