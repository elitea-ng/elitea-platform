package adminmcp

// The grouped read tools (ADR-0064 decision 3, "Read tools"; story M0.6, issue
// 3815). One tool for each group of internal/agenticadmin/reads, and one
// `view` argument that picks one reviewed GET route.
//
// A read is made as the person does it in the console, and in no other way:
//
//  1. the step runner admits it (scope, token rule, elevation, the route's
//     permission) and writes its one audit row;
//  2. the personal data rules are checked: a view of personal data needs the
//     personal data scope and, for an external client, the deployment's
//     setting;
//  3. the REAL route answers, through its own handler and its own gates, with
//     the person's own live permissions (Getter). There is no second query
//     path to the data;
//  4. the answer is projected (reads.Project): only the fields of the
//     generated schema, no e-mail address or IP address unless asked, bounded
//     in size, with a marker and a cursor when it was cut.
//
// Nothing of the answer of a refusal or an error is passed on: the agent gets
// a registered code and its sentence.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/reads"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// Reply is the answer of a route: the status and the body, nothing else. The
// headers of the route are not passed on.
type Reply struct {
	Status int
	Body   []byte
}

// Getter makes a GET of a catalogue route through the real router, as the
// person. It refuses a route that the catalogue does not list.
type Getter interface {
	Get(ctx context.Context, user auth.User, route string, path map[string]string, query url.Values) (Reply, error)
}

// The reasons of the refusals of the personal data rules.
const (
	ReasonPersonalDataScope    = "personal_data_scope"
	ReasonPersonalDataExternal = "personal_data_external"
)

// ReadDeps are what the read tools use.
type ReadDeps struct {
	Runner    *steprunner.Runner
	Catalogue *reads.Catalogue
	Getter    Getter
	// PersonalDataExternal answers the personal_data_external setting now.
	PersonalDataExternal func(ctx context.Context) bool
}

// ReadNotFound is returned when the route answered that the record does not
// exist or may not be seen. It names no value.
type ReadNotFound struct{}

func (*ReadNotFound) Error() string { return "adminmcp: the route answered not found" }

// HTTPStatus is the status of the audit row of the call.
func (*ReadNotFound) HTTPStatus() int { return http.StatusNotFound }

// ReadTools builds one tool for each group of the catalogue.
func ReadTools(deps ReadDeps) []Tool {
	var tools []Tool
	for _, group := range deps.Catalogue.Tools {
		tools = append(tools, deps.tool(group))
	}
	return tools
}

func (d ReadDeps) tool(group reads.Tool) Tool {
	reaches := make([]string, 0, len(group.Views))
	for _, view := range group.Views {
		reaches = append(reaches, http.MethodGet+" "+view.Route)
	}
	return Tool{
		Reaches: reaches,
		Name:    group.Name, Title: group.Title, Description: group.Description(),
		InputSchema: group.InputSchema(), OutputSchema: group.OutputSchema(),
		Annotations: readOnly(), AnyScope: true,
		Opens: func(granted []string) bool {
			return group.Opens(granted, func(scopes []string, permission string) bool {
				return adminaccess.AgentScopeOpens(scopes, permission, adminaccess.ScopeRead)
			}, adminaccess.AgentScopePersonalData)
		},
		Run: func(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
			return d.run(ctx, user, group, arguments)
		},
	}
}

func (d ReadDeps) run(ctx context.Context, user auth.User, group reads.Tool, arguments json.RawMessage) (any, error) {
	person, err := steprunner.PersonOf(user)
	if err != nil {
		return nil, err
	}
	request, err := group.Prepare(arguments)
	if err != nil {
		// A call with arguments that its schema refuses is audited like any
		// other, as a 400 of the tool.
		return d.Runner.Run(ctx, person, steprunner.Step{
			Tool: group.Name, View: "arguments", Route: nativeauth.AdminMCPPath,
			Entries: noEntryNeedsAPermission(nativeauth.AdminMCPPath), Arguments: arguments,
		}, func(context.Context, steprunner.Facts) (steprunner.Outcome, error) {
			return steprunner.Outcome{}, &ArgumentError{}
		})
	}
	view := request.View
	return d.Runner.Run(ctx, person, steprunner.Step{
		Tool: group.Name, View: view.Name, Route: view.Route, Arguments: arguments,
		Entries: []adminaccess.Action{{Method: http.MethodGet, Pattern: view.Route, Permission: view.Permission}},
	}, func(ctx context.Context, facts steprunner.Facts) (steprunner.Outcome, error) {
		return d.read(ctx, facts, request)
	})
}

func (d ReadDeps) read(ctx context.Context, facts steprunner.Facts, request reads.Request) (steprunner.Outcome, error) {
	view := request.View
	if view.Personal() {
		if refusal := d.personalDataRefusal(ctx, facts); refusal != nil {
			return steprunner.Outcome{}, refusal
		}
	}
	if d.Getter == nil {
		return steprunner.Outcome{}, errNotComposed
	}
	reply, err := d.Getter.Get(ctx, facts.User, view.Route, request.Path, request.Query)
	if err != nil {
		return steprunner.Outcome{}, err
	}
	switch reply.Status {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return steprunner.Outcome{}, routeRefusal(reply)
	case http.StatusNotFound:
		return steprunner.Outcome{}, &ReadNotFound{}
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return steprunner.Outcome{}, &ArgumentError{}
	default:
		// Nothing of the body is kept: it can name what is inside. A status
		// that is not an answer (2xx but 200, 3xx) is a bad gateway for the
		// audit row, not a failure of the person's read.
		status := reply.Status
		if status < http.StatusBadRequest {
			status = http.StatusBadGateway
		}
		return steprunner.Outcome{}, &RouteFailure{Status: status}
	}
	answer, err := view.Project(reply.Body, request.Page, reads.Options{Include: request.Include})
	if err != nil {
		return steprunner.Outcome{}, err
	}
	out := map[string]any{
		"view": view.Name, "data": answer.Data, "truncated": answer.Truncated, "personal_data": view.Personal(),
	}
	if answer.NextCursor != "" {
		out["next_cursor"] = answer.NextCursor
	}
	count := answer.Items
	if view.Paging.Style == reads.PagingNone {
		count = 1
	}
	return steprunner.Outcome{Value: out, Count: count}, nil
}

// personalDataRefusal decides the two rules of ADR-0064 decision 7: the
// personal data scope, and for an external client the setting. A client that
// is an administration MCP client is external by definition.
func (d ReadDeps) personalDataRefusal(ctx context.Context, facts steprunner.Facts) *steprunner.Refused {
	allowed := internalModel(ctx) || (d.PersonalDataExternal != nil && d.PersonalDataExternal(ctx))
	return PersonalDataRefusal(adminaccess.DecidePersonalData(facts.User.CredentialScopes, allowed))
}

// PersonalDataRefusal is the refusal of a decision that withholds personal data,
// nil for one that shows it.
func PersonalDataRefusal(decision adminaccess.PersonalData) *steprunner.Refused {
	switch decision {
	case adminaccess.PersonalDataScopeMissing:
		return &steprunner.Refused{
			Code: string(faults.AdminMcpPersonalDataScopeMissing), Message: faults.AdminMcpPersonalDataScopeMissing.Sentence(),
			Reason: ReasonPersonalDataScope, Status: http.StatusForbidden,
		}
	case adminaccess.PersonalDataExternalOff:
		return &steprunner.Refused{
			Code: string(faults.AdminMcpPersonalDataExternalOff), Message: faults.AdminMcpPersonalDataExternalOff.Sentence(),
			Reason: ReasonPersonalDataExternal, Status: http.StatusForbidden,
		}
	}
	return nil
}

// routeRefusal turns a refusal of the real route into a refusal of the step:
// the registered code the route named, when it names one, and never its text.
func routeRefusal(reply Reply) *steprunner.Refused {
	code := faults.AdminPermissionNotHeld
	if reply.Status == http.StatusUnauthorized {
		code = faults.AdminMcpStepCredentialRefused
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		Code string `json:"code"`
	}
	if json.Unmarshal(reply.Body, &body) == nil {
		for _, named := range []string{body.Error.Code, body.Code} {
			if named != "" && faults.Code(named).Sentence() != "" {
				code = faults.Code(named)
				break
			}
		}
	}
	return &steprunner.Refused{
		Code: string(code), Message: code.Sentence(), Reason: steprunner.ReasonOf(string(code)), Status: reply.Status,
	}
}

// RouteFailure is returned when the route answered with a failure that is not
// a refusal. The handler turns it into the generic failure of a tool.
type RouteFailure struct{ Status int }

func (*RouteFailure) Error() string { return "adminmcp: the route failed" }

// HTTPStatus is the status of the audit row of the call: the route's own.
func (f *RouteFailure) HTTPStatus() int { return f.Status }
