package mcp

// The framing lives in internal/api/v2/mcpwire, which the administration MCP
// endpoint shares (ADR-0064 decision 1). These names are the ones this
// package has always used.

import (
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcpwire"
)

const (
	codeParseError     = mcpwire.CodeParseError
	codeInvalidRequest = mcpwire.CodeInvalidRequest
	codeMethodNotFound = mcpwire.CodeMethodNotFound
	codeInvalidParams  = mcpwire.CodeInvalidParams
	codeInternalError  = mcpwire.CodeInternalError
)

type (
	rpcMessage  = mcpwire.Message
	rpcError    = mcpwire.Error
	rpcResponse = mcpwire.Response
)

func newResult(id json.RawMessage, result any) rpcResponse { return mcpwire.NewResult(id, result) }

func newError(id json.RawMessage, code int, message string) rpcResponse {
	return mcpwire.NewError(id, code, message)
}
