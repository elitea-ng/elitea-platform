package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
)

// RPCError is the error member of a JSON-RPC answer.
type RPCError struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data"`
}

// Reply is one answer of the endpoint.
type Reply struct {
	Status int
	Header http.Header
	Result map[string]any
	Error  *RPCError
	// Code is the `error.code` of an answer in the API's own refusal shape.
	Code string
	Raw  []byte
}

// Fault is the registered code a refusal carries: in the data of a JSON-RPC
// error, or in the `error` object of the API's own refusal (a 401 or 403 that
// the transport answers before the message is read).
func (r *Reply) Fault() string {
	if r.Error != nil {
		if code, _ := r.Error.Data["code"].(string); code != "" {
			return code
		}
	}
	return r.Code
}

const (
	metaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	metaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
)

// Post sends one request message of the session's protocol version and reads
// the answer. params may be nil. A transport failure is an error; a refusal is
// a Reply with its status.
func (s *Session) Post(ctx context.Context, method string, params map[string]any) (*Reply, error) {
	return s.post(ctx, s.access, method, params, true)
}

// PostWith is Post with the credentials of a snapshot, for the checks of a
// session whose tokens were replaced or ended.
func (s *Session) PostWith(ctx context.Context, snapshot Snapshot, method string, params map[string]any) (*Reply, error) {
	return s.post(ctx, snapshot.access, method, params, true)
}

func (s *Session) post(ctx context.Context, access, method string, params map[string]any, wantID bool) (*Reply, error) {
	message := map[string]any{"jsonrpc": "2.0", "method": method}
	if wantID {
		s.nextID++
		message["id"] = s.nextID
	}
	body := map[string]any{}
	for key, value := range params {
		body[key] = value
	}
	header := http.Header{
		"Content-Type":         {"application/json"},
		"Accept":               {"application/json, text/event-stream"},
		"Authorization":        {"Bearer " + access},
		"Mcp-Protocol-Version": {s.Version},
	}
	if s.Version == Version20260728 {
		// Every request states its version and capabilities, and repeats its
		// method and target in headers.
		meta := map[string]any{metaProtocolVersion: s.Version, metaClientCapabilities: s.declared()}
		if existing, ok := body["_meta"].(map[string]any); ok {
			for key, value := range existing {
				meta[key] = value
			}
		}
		body["_meta"] = meta
		header.Set("Mcp-Method", method)
		switch method {
		case "tools/call", "prompts/get":
			header.Set("Mcp-Name", fmt.Sprint(body["name"]))
		case "resources/read":
			header.Set("Mcp-Name", fmt.Sprint(body["uri"]))
		}
	}
	if len(body) > 0 {
		message["params"] = body
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.agent.Resource(), bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	request.Header = header
	response, err := s.agent.sendScanned(request)
	if err != nil {
		return nil, err
	}
	reply := &Reply{Status: response.Status, Header: response.Header, Raw: response.Body}
	if len(bytes.TrimSpace(response.Body)) == 0 {
		return reply, nil
	}
	var answer struct {
		Result map[string]any  `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(response.Body, &answer); err != nil {
		return reply, fmt.Errorf("%s answered %d with a body that is not JSON", method, response.Status)
	}
	reply.Result = answer.Result
	// The error member is a JSON-RPC error object, or, for a refusal of the
	// API before the message was read, an object whose code is a string.
	var rpc RPCError
	if json.Unmarshal(answer.Error, &rpc) == nil && rpc.Code != 0 {
		reply.Error = &rpc
	} else {
		var refusal struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(answer.Error, &refusal) == nil {
			reply.Code = refusal.Code
		}
	}
	return reply, nil
}

// Handshake opens the session as the version requires: `server/discover` on
// 2026-07-28, which has no `initialize`, and `initialize` followed by the
// `notifications/initialized` notification on the older version. It checks
// that the server agrees on the version.
func (s *Session) Handshake(ctx context.Context) error {
	switch s.Version {
	case Version20260728:
		reply, err := s.Post(ctx, "server/discover", nil)
		if err != nil {
			return err
		}
		if reply.Status != http.StatusOK || reply.Result == nil {
			return fmt.Errorf("server/discover answered %d", reply.Status)
		}
		versions, _ := reply.Result["supportedVersions"].([]any)
		if !slices.Contains(versions, any(s.Version)) {
			return fmt.Errorf("server/discover does not list %s: %v", s.Version, versions)
		}
		if reply.Result["resultType"] != "complete" {
			return fmt.Errorf("server/discover has resultType %v, want complete", reply.Result["resultType"])
		}
		return requireCapabilities(reply.Result)
	case Version20250618:
		reply, err := s.Post(ctx, "initialize", map[string]any{
			"protocolVersion": s.Version,
			"capabilities":    s.declared(),
			"clientInfo":      map[string]any{"name": "elitea-adminmcp-conformance", "version": "1"},
		})
		if err != nil {
			return err
		}
		if reply.Status != http.StatusOK || reply.Result == nil {
			return fmt.Errorf("initialize answered %d", reply.Status)
		}
		if reply.Result["protocolVersion"] != s.Version {
			return fmt.Errorf("initialize negotiated %v, want %s", reply.Result["protocolVersion"], s.Version)
		}
		if err := requireCapabilities(reply.Result); err != nil {
			return err
		}
		notified, err := s.post(ctx, s.access, "notifications/initialized", nil, false)
		if err != nil {
			return err
		}
		if notified.Status != http.StatusAccepted {
			return fmt.Errorf("notifications/initialized answered %d, want 202", notified.Status)
		}
		return nil
	}
	return fmt.Errorf("version %q is not one the client speaks", s.Version)
}

func requireCapabilities(result map[string]any) error {
	capabilities, _ := result["capabilities"].(map[string]any)
	for _, name := range []string{"tools", "resources", "prompts"} {
		if _, ok := capabilities[name]; !ok {
			return fmt.Errorf("the server declares no %s capability", name)
		}
	}
	return nil
}

// ListTools answers the tools of tools/list as the server sent them.
func (s *Session) ListTools(ctx context.Context) ([]map[string]any, error) {
	reply, err := s.Post(ctx, "tools/list", nil)
	if err != nil {
		return nil, err
	}
	if reply.Status != http.StatusOK || reply.Result == nil {
		return nil, fmt.Errorf("tools/list answered %d (%s)", reply.Status, reply.Fault())
	}
	if reply.Result["cacheScope"] != "private" {
		return nil, fmt.Errorf("the tool list is not private: cacheScope %v", reply.Result["cacheScope"])
	}
	raw, _ := reply.Result["tools"].([]any)
	tools := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		tool, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("tools/list holds an entry that is not an object")
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

// declared is what the client says of itself, never nil.
func (s *Session) declared() map[string]any {
	if s.Capabilities == nil {
		return map[string]any{}
	}
	return s.Capabilities
}

// ToolResult is the answer of tools/call.
type ToolResult struct {
	IsError bool
	// Structured is the structured content, the same JSON as the text block.
	Structured map[string]any
	// Input is set when the answer is `input_required` (2026-07-28): the
	// endpoint asks the person something through the client.
	Input *InputRequired
	Reply *Reply
}

// InputRequired is an `input_required` result: the questions and the state a
// retry carries back.
type InputRequired struct {
	// State is the `requestState` the retry must repeat.
	State string
	// Requests are the questions by id.
	Requests map[string]InputRequest
}

// InputRequest is one question: `elicitation/create` with its parameters.
type InputRequest struct {
	Method string
	Params map[string]any
}

// Mode is "form" or "url", the kind of elicitation a question is.
func (r InputRequest) Mode() string {
	mode, _ := r.Params["mode"].(string)
	return mode
}

// URL is the address of a url elicitation.
func (r InputRequest) URL() string {
	address, _ := r.Params["url"].(string)
	return address
}

// Retry is what a client adds to the next call to answer an `input_required`
// result: the state, and its answer to each question.
type Retry struct {
	State   string
	Answers map[string]map[string]any
}

func (r Retry) params() map[string]any {
	return map[string]any{"requestState": r.State, "inputResponses": r.Answers}
}

// CallTool calls one tool. A refusal of the call (an HTTP status other than
// 200) is an error naming the status and the registered code; a tool that
// answers with isError true is a result.
func (s *Session) CallTool(ctx context.Context, name string, arguments map[string]any) (*ToolResult, error) {
	return s.call(ctx, name, arguments, nil)
}

// CallToolAfter is CallTool as the retry of an `input_required` answer.
func (s *Session) CallToolAfter(ctx context.Context, name string, arguments map[string]any, retry Retry) (*ToolResult, error) {
	return s.call(ctx, name, arguments, &retry)
}

func (s *Session) call(ctx context.Context, name string, arguments map[string]any, retry *Retry) (*ToolResult, error) {
	if arguments == nil {
		arguments = map[string]any{}
	}
	params := map[string]any{"name": name, "arguments": arguments}
	if retry != nil {
		for key, value := range retry.params() {
			params[key] = value
		}
	}
	reply, err := s.Post(ctx, "tools/call", params)
	if err != nil {
		return nil, err
	}
	if reply.Status != http.StatusOK || reply.Result == nil {
		return nil, fmt.Errorf("tools/call %s answered %d (%s)", name, reply.Status, reply.Fault())
	}
	result := &ToolResult{Reply: reply}
	if reply.Result["resultType"] == "input_required" {
		input, err := readInputRequired(reply.Result)
		if err != nil {
			return nil, fmt.Errorf("tools/call %s: %w", name, err)
		}
		result.Input = input
		return result, nil
	}
	result.IsError, _ = reply.Result["isError"].(bool)
	result.Structured, _ = reply.Result["structuredContent"].(map[string]any)
	if result.Structured == nil {
		return nil, fmt.Errorf("tools/call %s answered with no structured content", name)
	}
	return result, nil
}

func readInputRequired(result map[string]any) (*InputRequired, error) {
	input := &InputRequired{Requests: map[string]InputRequest{}}
	input.State, _ = result["requestState"].(string)
	requests, _ := result["inputRequests"].(map[string]any)
	if len(requests) == 0 {
		return nil, errors.New("an input_required result with no question")
	}
	for id, raw := range requests {
		item, _ := raw.(map[string]any)
		params, _ := item["params"].(map[string]any)
		method, _ := item["method"].(string)
		if method != "elicitation/create" || params == nil {
			return nil, fmt.Errorf("the question %s is not an elicitation/create", id)
		}
		input.Requests[id] = InputRequest{Method: method, Params: params}
	}
	return input, nil
}
