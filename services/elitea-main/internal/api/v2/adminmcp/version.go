package adminmcp

// The protocol versions of the endpoint and what each asks of a request
// (ADR-0064 decision 1). The endpoint is stateless in all of them: it issues no
// session id, opens no stream and sends no request of its own.

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcpwire"
)

// The supported protocol versions.
const (
	Version20260728 = "2026-07-28"
	Version20251125 = "2025-11-25"
	Version20250618 = "2025-06-18"
)

// SupportedVersions is what an unsupported-version refusal names, newest first.
var SupportedVersions = []string{Version20260728, Version20251125, Version20250618}

// The JSON-RPC error codes of MCP this endpoint answers.
const (
	codeHeaderMismatch      = -32020
	codeUnsupportedVersion  = -32022
	codeURLElicitationNeeds = -32042
)

// The request headers of the transport.
const (
	headerProtocolVersion = "MCP-Protocol-Version"
	headerMethod          = "Mcp-Method"
	headerName            = "Mcp-Name"
)

const (
	metaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	metaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaServerInfo         = "io.modelcontextprotocol/serverInfo"
)

// requestParams are the members of `params` that the transport rules read. The
// dispatcher uses the values parsed here, so what is compared with a header
// is what runs.
type requestParams struct {
	Meta            map[string]json.RawMessage `json:"_meta"`
	Name            string                     `json:"name"`
	URI             string                     `json:"uri"`
	ProtocolVersion string                     `json:"protocolVersion"`
	Arguments       json.RawMessage            `json:"arguments"`
	// RequestState and InputResponses are the answer to an elicitation
	// (`2026-07-28` only: an older version has neither).
	RequestState   string                     `json:"requestState"`
	InputResponses map[string]json.RawMessage `json:"inputResponses"`
}

// call is one validated request.
type call struct {
	message      mcpwire.Message
	params       requestParams
	version      string
	capabilities json.RawMessage
}

// rejection is a refusal of the transport: an HTTP status and a JSON-RPC error.
type rejection struct {
	status int
	code   int
	fault  faults.Code
	data   map[string]any
}

func badRequest(code int, fault faults.Code) *rejection {
	return &rejection{status: http.StatusBadRequest, code: code, fault: fault}
}

func unsupportedVersion(requested string) *rejection {
	if len(requested) > 64 {
		requested = requested[:64]
	}
	return &rejection{
		status: http.StatusBadRequest, code: codeUnsupportedVersion, fault: faults.AdminMcpProtocolVersionUnsupported,
		data: map[string]any{"supported": SupportedVersions, "requested": strings.ToValidUTF8(requested, "")},
	}
}

// oneHeader reads a header that must be sent at most once: present is false
// for none, ok is false for a repeated one.
func oneHeader(r *http.Request, name string) (value string, present, ok bool) {
	values := r.Header.Values(name)
	switch len(values) {
	case 0:
		return "", false, true
	case 1:
		return strings.TrimSpace(values[0]), true, true
	}
	return "", true, false
}

// parseCall holds a message to the rules of the version it names.
func parseCall(r *http.Request, message mcpwire.Message) (call, *rejection) {
	c := call{message: message}
	if message.JSONRPC != "2.0" || message.Method == "" {
		return c, badRequest(mcpwire.CodeInvalidRequest, faults.AdminMcpInvalidRequest)
	}
	if len(message.Params) > 0 && string(message.Params) != "null" {
		if err := json.Unmarshal(message.Params, &c.params); err != nil {
			return c, badRequest(mcpwire.CodeInvalidParams, faults.AdminMcpInvalidRequest)
		}
	}
	header, present, once := oneHeader(r, headerProtocolVersion)
	if !once {
		return c, badRequest(codeHeaderMismatch, faults.AdminMcpHeaderMismatch)
	}

	if message.Method == "initialize" {
		// The body negotiates; the header is not required yet.
		requested := c.params.ProtocolVersion
		switch {
		case requested == "":
			return c, badRequest(mcpwire.CodeInvalidParams, faults.AdminMcpInvalidRequest)
		case !slices.Contains(SupportedVersions, requested):
			return c, unsupportedVersion(requested)
		case present && header != requested:
			return c, badRequest(codeHeaderMismatch, faults.AdminMcpHeaderMismatch)
		}
		c.version = requested
	} else {
		switch {
		case !present || header == "":
			return c, badRequest(codeHeaderMismatch, faults.AdminMcpHeaderMismatch)
		case !slices.Contains(SupportedVersions, header):
			return c, unsupportedVersion(header)
		}
		c.version = header
	}
	if c.version != Version20260728 {
		// A body that names another version than the one that will apply.
		if stated, ok := metaString(c.params.Meta, metaProtocolVersion); !ok || (stated != "" && stated != c.version) {
			return c, badRequest(codeHeaderMismatch, faults.AdminMcpHeaderMismatch)
		}
		c.params.RequestState, c.params.InputResponses = "", nil
		return c, nil
	}
	return c, c.statelessRules(r)
}

// statelessRules are the rules of 2026-07-28: every request states its version
// and capabilities in `_meta`, and repeats its method and target in headers.
func (c *call) statelessRules(r *http.Request) *rejection {
	mismatch := badRequest(codeHeaderMismatch, faults.AdminMcpHeaderMismatch)
	if method, present, once := oneHeader(r, headerMethod); !present || !once || method != c.message.Method {
		return mismatch
	}
	if target, named := c.target(); named {
		value, present, once := oneHeader(r, headerName)
		decoded, valid := decodeHeaderValue(value)
		if !present || !once || !valid || decoded == "" || decoded != target {
			return mismatch
		}
	}
	if c.message.Method == "initialize" {
		return nil // no such method in this version: the dispatcher says so
	}
	if stated, ok := metaString(c.params.Meta, metaProtocolVersion); !ok || stated != c.version {
		return mismatch
	}
	capabilities := c.params.Meta[metaClientCapabilities]
	var object map[string]json.RawMessage
	if err := json.Unmarshal(capabilities, &object); err != nil || object == nil {
		return badRequest(mcpwire.CodeInvalidParams, faults.AdminMcpInvalidRequest)
	}
	c.capabilities = capabilities
	return nil
}

// target is what `Mcp-Name` repeats, for the methods that name something.
func (c *call) target() (string, bool) {
	switch c.message.Method {
	case "tools/call", "prompts/get":
		return c.params.Name, true
	case "resources/read":
		return c.params.URI, true
	}
	return "", false
}

// metaString reads a string of `_meta`: "" when absent, ok false when it is
// not a string.
func metaString(meta map[string]json.RawMessage, key string) (string, bool) {
	raw, present := meta[key]
	if !present {
		return "", true
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

// decodeHeaderValue decodes the transport's `=?base64?...?=` form of a value a
// header cannot carry. Any other value is itself.
func decodeHeaderValue(value string) (string, bool) {
	encoded, ok := strings.CutPrefix(value, "=?base64?")
	if !ok {
		return value, true
	}
	encoded, ok = strings.CutSuffix(encoded, "?=")
	if !ok {
		return "", false
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(encoded)
	return string(decoded), err == nil
}
