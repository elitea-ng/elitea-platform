package adminmcp

// The three hand-written reads (ADR-0064 decision 3, story M0.5, issue 3813):
//
//   - whoami: the person, the credential kind, the client, the granted scopes,
//     the standing administration set, and whether an elevation is active and
//     why calls are refused during one. It is the one call an elevated person
//     may make.
//   - capabilities: the console capability document, unchanged: the function
//     that writes GET /api/v2/console/capabilities builds it.
//   - explain_refusal: for a request id, the refusal code and what would allow
//     it, from the audit row. It reads only the caller's own rows, unless the
//     caller holds models.admin.audit_trail.view. It names roles, never
//     people.
//
// Each runs as a step of the step runner: the same admission function as a
// REST route, the same audit slot and recorder, one audit row per call.

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// The tool names.
const (
	ToolWhoami         = steprunner.ToolWhoami
	ToolCapabilities   = "capabilities"
	ToolExplainRefusal = "explain_refusal"
)

// ConsoleRoute is the REST route the capabilities tool stands for in the audit
// row.
const ConsoleRoute = "/api/v2/console/capabilities"

// RefusalRow is the audit row of a refused request.
type RefusalRow struct {
	At     time.Time
	Status int
	Method string
	Route  string
	// EntityType and EntityName are the row's entity columns: for a refusal of
	// the step runner, the refusal code.
	EntityType string
	EntityName string
	Tool       string
}

// RefusalSource reads the refused rows of a request id. It answers the newest
// refused row of the request that the reader may see: when ownerOnly is true
// only a row of person, otherwise any. A row that does not exist and a row the
// reader may not see are the same answer, so the tool never says that a
// request of somebody else exists.
type RefusalSource interface {
	Refusal(ctx context.Context, requestID string, person objectids.UserID, ownerOnly bool) (RefusalRow, bool, error)
}

// HandDeps are what the three tools read.
type HandDeps struct {
	Runner *steprunner.Runner
	// Document answers the console capability document of a caller.
	Document func(ctx context.Context, user auth.User) (any, error)
	// Refusals reads the audit rows of explain_refusal.
	Refusals RefusalSource
	// RoleNames answers the names of the roles that hold any of the
	// permissions, never the people who hold the roles.
	RoleNames func(ctx context.Context, permissions []string) ([]string, error)
}

var requestIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// HandTools builds the three tools. Each is open to any session that holds a
// scope, the document and the explanation are cut to what the person holds.
func HandTools(deps HandDeps) []Tool {
	return []Tool{deps.whoami(), deps.capabilities(), deps.explainRefusal()}
}

func readOnly() *Annotations { return &Annotations{ReadOnly: true, Idempotent: true} }

func noEntryNeedsAPermission(route string) []adminaccess.Action {
	return []adminaccess.Action{{Method: http.MethodGet, Pattern: route}}
}

func (d HandDeps) person(user auth.User) (steprunner.Person, error) { return steprunner.PersonOf(user) }

func (d HandDeps) whoami() Tool {
	return Tool{
		Name: ToolWhoami, Title: "Who am I",
		Description: "Says who this session acts for: the person, the credential kind, the client, the granted scopes, " +
			"the standing administration set and whether an elevation is active. During an elevation every other " +
			"tool is refused, and this one says why.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false}`),
		OutputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"person":{"type":"object"},"credential_kind":{"type":"string"},"client":{"type":"object"},` +
			`"scopes":{"type":"array","items":{"type":"string"}},` +
			`"administration_set":{"type":"array","items":{"type":"string"}},` +
			`"roles":{"type":"array","items":{"type":"string"}},"elevation":{"type":"object"}},"required":["credential_kind","scopes","elevation"]}`),
		Annotations: readOnly(), AnyScope: true,
		Run: func(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
			return d.run(ctx, user, steprunner.Step{
				Tool: ToolWhoami, View: "identity", Route: nativeauth.AdminMCPPath,
				Entries: noEntryNeedsAPermission(nativeauth.AdminMCPPath), Arguments: arguments,
			}, func(_ context.Context, facts steprunner.Facts) (steprunner.Outcome, error) {
				elevation := map[string]any{"active": facts.Elevated}
				if facts.Elevated {
					elevation["calls_refused"] = true
					elevation["why"] = faults.AdminMcpElevationActive.Sentence()
					elevation["what_to_do"] = "End the elevation in the console, then call the tools again."
				}
				email := facts.User.Email
				answer := map[string]any{
					"person":             map[string]any{"user_id": facts.Resolution.UserID, "email": email},
					"credential_kind":    string(facts.User.CredentialKind),
					"client":             map[string]any{"id": facts.User.NativeClientID},
					"scopes":             steprunner.Scopes(facts.User),
					"administration_set": nonNil(facts.Resolution.Permissions),
					"roles":              nonNil(facts.Resolution.Roles),
					"elevation":          elevation,
				}
				return steprunner.Outcome{Value: answer, Count: 1}, nil
			})
		},
	}
}

func (d HandDeps) capabilities() Tool {
	return Tool{
		Name: ToolCapabilities, Title: "Console capabilities",
		Description: "The console capability document of this person: the areas and items they can open, at read or write, " +
			"their administration roles and their actions. It is the document of GET /api/v2/console/capabilities, unchanged.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false}`),
		OutputSchema: json.RawMessage(`{"type":"object","properties":{"areas":{"type":"array"},` +
			`"actions":{"type":"array","items":{"type":"string"}},"roles":{"type":"array"},"elevation":{}},"required":["areas"]}`),
		Annotations: readOnly(), AnyScope: true, Reaches: []string{http.MethodGet + " " + ConsoleRoute},
		Run: func(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
			return d.run(ctx, user, steprunner.Step{
				Tool: ToolCapabilities, View: "console", Route: ConsoleRoute,
				Entries: noEntryNeedsAPermission(ConsoleRoute), Arguments: arguments,
			}, func(ctx context.Context, facts steprunner.Facts) (steprunner.Outcome, error) {
				if d.Document == nil {
					return steprunner.Outcome{}, errNotComposed
				}
				document, err := d.Document(ctx, facts.User)
				if err != nil {
					return steprunner.Outcome{}, err
				}
				return steprunner.Outcome{Value: document, Count: countAreas(document)}, nil
			})
		},
	}
}

func countAreas(document any) int {
	encoded, err := json.Marshal(document)
	if err != nil {
		return 0
	}
	var shape struct {
		Areas []json.RawMessage `json:"areas"`
	}
	if json.Unmarshal(encoded, &shape) != nil {
		return 0
	}
	return len(shape.Areas)
}

func (d HandDeps) explainRefusal() Tool {
	return Tool{
		Name: ToolExplainRefusal, Title: "Explain a refusal",
		Description: "Explains a refused call from its audit row: the refusal code and what would allow it (the " +
			"permission, the scope and the roles that hold the permission). Takes the request id the refusal " +
			"answered with. It reads your own refused calls only, unless you may view the audit trail.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"request_id":{"type":"string",` +
			`"pattern":"^[0-9a-f]{32}$","description":"The request id of the refused call."}},` +
			`"required":["request_id"],"additionalProperties":false}`),
		OutputSchema: json.RawMessage(`{"type":"object","properties":{"request_id":{"type":"string"},` +
			`"refused":{"type":"boolean"},"code":{"type":"string"},"what_would_allow":{"type":"object"}},"required":["request_id"]}`),
		Annotations: readOnly(), AnyScope: true,
		Run: func(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
			return d.run(ctx, user, steprunner.Step{
				Tool: ToolExplainRefusal, View: "refusals", Route: nativeauth.AdminMCPPath,
				Entries: noEntryNeedsAPermission(nativeauth.AdminMCPPath), Arguments: arguments,
			}, func(ctx context.Context, facts steprunner.Facts) (steprunner.Outcome, error) {
				// The arguments are read inside the step, so a call with bad
				// arguments is audited like any other.
				var input struct {
					RequestID string `json:"request_id"`
				}
				if err := json.Unmarshal(arguments, &input); err != nil || !requestIDPattern.MatchString(input.RequestID) {
					return steprunner.Outcome{}, &ArgumentError{}
				}
				if d.Refusals == nil {
					return steprunner.Outcome{}, errNotComposed
				}
				// Only the caller's own rows, unless the caller's cut set holds
				// the audit trail permission.
				all := slices.Contains(facts.Resolution.Permissions, adminaccess.ModelsAdminAuditTrailView)
				row, found, err := d.Refusals.Refusal(ctx, input.RequestID, facts.Resolution.UserID, !all)
				if err != nil {
					return steprunner.Outcome{}, err
				}
				if !found {
					return steprunner.Outcome{}, &RefusalNotFound{}
				}
				answer, err := d.explain(ctx, input.RequestID, row)
				if err != nil {
					return steprunner.Outcome{}, err
				}
				return steprunner.Outcome{Value: answer, Count: 1}, nil
			})
		},
	}
}

// explain builds the answer of explain_refusal from the audit row alone.
func (d HandDeps) explain(ctx context.Context, requestID string, row RefusalRow) (map[string]any, error) {
	answer := map[string]any{
		"request_id": requestID, "refused": true, "status": row.Status, "when": row.At.UTC().Format(time.RFC3339),
	}
	if row.Tool != "" {
		answer["tool"] = row.Tool
	}
	code := ""
	if row.EntityType == steprunner.EntityTypeRefusal {
		code = row.EntityName
	}
	if code != "" {
		answer["code"] = code
		if sentence := faults.Code(code).Sentence(); sentence != "" {
			answer["message"] = sentence
		}
	}
	allow := map[string]any{}
	if next := faults.Code(code).Action(); code != "" && next != "" {
		allow["next_step"] = next
	}
	var permissions []string
	for _, entry := range adminaccess.ActionTable().Route(row.Method, row.Route) {
		if entry.Permission != "" && !slices.Contains(permissions, entry.Permission) {
			permissions = append(permissions, entry.Permission)
		}
	}
	slices.Sort(permissions)
	if len(permissions) > 0 {
		allow["permissions"] = permissions
		access := adminaccess.ScopeRead
		if row.Method != http.MethodGet && row.Method != http.MethodHead {
			access = adminaccess.ScopeWrite
		}
		var scopes []string
		for _, permission := range permissions {
			if registered, ok := adminaccess.Lookup(permission); ok && registered.Token {
				if scope := adminaccess.AgentScopeName(registered.Area, access); !slices.Contains(scopes, scope) {
					scopes = append(scopes, scope)
				}
			}
		}
		slices.Sort(scopes)
		if len(scopes) > 0 {
			allow["scopes"] = scopes
		}
		if d.RoleNames != nil {
			roles, err := d.RoleNames(ctx, permissions)
			if err != nil {
				return nil, err
			}
			allow["roles"] = nonNil(roles)
		}
	}
	answer["what_would_allow"] = allow
	return answer, nil
}

// run runs the step for the session's person.
func (d HandDeps) run(ctx context.Context, user auth.User, step steprunner.Step, do steprunner.Do) (any, error) {
	person, err := d.person(user)
	if err != nil {
		return nil, err
	}
	return d.Runner.Run(ctx, person, step, do)
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return slices.Clone(values)
}

// ArgumentError is returned by a tool for arguments that its input schema
// refuses.
type ArgumentError struct {
	// Argument names the argument that is refused, from the closed set of the
	// tool's own argument names. Never a value.
	Argument string
}

func (*ArgumentError) Error() string { return "adminmcp: the tool arguments are not valid" }

// HTTPStatus is the status of the audit row of the call.
func (*ArgumentError) HTTPStatus() int { return http.StatusBadRequest }

// RefusalNotFound is returned by explain_refusal when the caller has no
// refused request of that id. A request of somebody else answers alike.
type RefusalNotFound struct{}

func (*RefusalNotFound) Error() string {
	return "adminmcp: no refused request of the caller has that id"
}

// HTTPStatus is the status of the audit row of the call.
func (*RefusalNotFound) HTTPStatus() int { return http.StatusNotFound }

type notComposed struct{}

func (notComposed) Error() string { return "adminmcp: a tool dependency is not composed" }

var errNotComposed error = notComposed{}

// toolFailure turns a refusal or a client error of a tool into its tool
// result: an error the model can read and act on, with the registered code,
// and for a refusal the request id that explain_refusal takes and, for the
// read limit, when to call again. ok is false for any other error, which the
// handler answers with the generic failure.
func toolFailure(err error) (map[string]any, bool) {
	var refused *steprunner.Refused
	var invalid *ArgumentError
	var missing *RefusalNotFound
	var absent *ReadNotFound
	var planFailed *PlanFailure
	switch {
	case errors.As(err, &planFailed):
		return planFailureResult(planFailed), true
	case errors.As(err, &refused):
		data := map[string]any{"code": refused.Code, "message": refused.Message, "reason": refused.Reason}
		if refused.RequestID != "" {
			data["request_id"] = refused.RequestID
		}
		if refused.RetryAfter > 0 {
			data["retry_after_seconds"] = int(math.Ceil(refused.RetryAfter.Seconds()))
		}
		return structuredResult(data, true), true
	case errors.As(err, &invalid):
		if invalid.Argument != "" {
			return structuredResult(map[string]any{"code": string(faults.AdminMcpArgumentsInvalid),
				"message": faults.AdminMcpArgumentsInvalid.Sentence(), "argument": invalid.Argument}, true), true
		}
		return codedFailure(faults.AdminMcpArgumentsInvalid), true
	case errors.As(err, &missing):
		return codedFailure(faults.AdminMcpRefusalNotFound), true
	case errors.As(err, &absent):
		return codedFailure(faults.AdminMcpReadNotFound), true
	}
	return nil, false
}

// structuredResult is a result whose text block is its structured content.
func structuredResult(data any, failed bool) map[string]any {
	encoded, _ := json.Marshal(data)
	return toolResult(string(encoded), encoded, failed)
}

func codedFailure(code faults.Code) map[string]any {
	return structuredResult(map[string]any{"code": string(code), "message": code.Sentence()}, true)
}
