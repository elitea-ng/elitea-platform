// Package mcpwire is the JSON-RPC 2.0 framing that the two MCP servers of
// elitea-main share: the project endpoint (internal/api/v2/mcp) and the
// administration endpoint (internal/api/v2/adminmcp, ADR-0064 decision 1). It
// holds message shapes and error codes only: no route, no authentication and
// no protocol version rule, because the two endpoints differ in all three.
//
// Hand-written rather than pulled from an SDK: the MCP Go SDK brings its own
// transport, session store and HTTP handler, and this service already owns all
// three of those decisions (chi routing, the authentication middleware, and
// deliberate statelessness). What is actually needed from the protocol here is
// four message shapes and five error codes, and writing them out keeps the
// dependency surface of a public, unauthenticated-until-the-middleware endpoint
// to the standard library.
package mcpwire

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// JSON-RPC 2.0 error codes (https://www.jsonrpc.org/specification#error_object).
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)

// Message is one inbound JSON-RPC message.
//
// `ID` is json.RawMessage because JSON-RPC allows a string, a number or null,
// and the response must echo the value the client sent, bit for bit — coercing
// a string id to a number (or the reverse) breaks correlation on clients that
// key their pending-request table on the exact value.
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// IsNotification reports whether the message carries no id.
//
// JSON-RPC distinguishes a notification (no `id` member at all) from a request
// with a null id. `encoding/json` leaves `ID` nil for the former and the four
// bytes `null` for the latter, so the check is on the raw bytes rather than on
// a decoded value.
func (m Message) IsNotification() bool {
	return len(m.ID) == 0 || string(m.ID) == "null"
}

// Error is the error member of a response.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Response is one outbound JSON-RPC response.
//
// `Result` is `any` with `omitempty` and `Error` is a pointer so that exactly
// one of the two members is serialised: a response carrying both, or neither,
// is malformed, and several clients reject it rather than guessing.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// NewResult answers a request with a result.
func NewResult(id json.RawMessage, result any) Response {
	return Response{JSONRPC: "2.0", ID: normalizeID(id), Result: result}
}

// NewError answers a request with an error.
func NewError(id json.RawMessage, code int, message string) Response {
	return Response{JSONRPC: "2.0", ID: normalizeID(id), Error: &Error{Code: code, Message: message}}
}

// normalizeID keeps the response's `id` member present even when the request
// had none — JSON-RPC requires `id: null` on an error response whose request
// could not be parsed well enough to recover one.
func normalizeID(id json.RawMessage) json.RawMessage {
	if len(id) == 0 {
		return json.RawMessage("null")
	}
	return id
}

// ErrBatchUnsupported is a top-level JSON array: a batch.
var ErrBatchUnsupported = errors.New("mcp: JSON-RPC batches are not supported")

// DecodeMessage parses one JSON-RPC message.
//
// A top-level array is rejected explicitly rather than being reported as a
// parse error. Batching was optional in the 2025-03-26 revision of MCP and was
// REMOVED in 2025-06-18; no current client sends one, and a client that did
// deserves to be told that it is the batch that is refused, not its JSON.
func DecodeMessage(raw []byte) (Message, error) {
	trimmed := skipJSONWhitespace(raw)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		return Message{}, ErrBatchUnsupported
	}
	var message Message
	if err := json.Unmarshal(raw, &message); err != nil {
		return Message{}, err
	}
	return message, nil
}

func skipJSONWhitespace(raw []byte) []byte {
	for len(raw) > 0 {
		switch raw[0] {
		case ' ', '\t', '\r', '\n':
			raw = raw[1:]
		default:
			return raw
		}
	}
	return raw
}

// MaxRequestBytes bounds one JSON-RPC message. MCP messages are tool names and
// arguments; a megabyte is far above any real `tools/call` payload and far
// below anything that would matter to the process.
const MaxRequestBytes = 1 << 20

// ErrBodyTooLarge is a body over MaxRequestBytes.
var ErrBodyTooLarge = errors.New("mcp: request body too large")

// ReadBody reads one bounded message body.
func ReadBody(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxRequestBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > MaxRequestBytes {
		return nil, ErrBodyTooLarge
	}
	return body, nil
}

// Write writes one response.
func Write(w http.ResponseWriter, status int, response Response) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(response)
}
