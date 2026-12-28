package adminmcp

// The writes of a plan step that go through a route of the console (ADR-0064
// decision 5, "Admission and the step runner"; stories M1.6 to M1.8, issues
// 3825 to 3827).
//
// A step of plan_onboard_team, plan_toolkit_access and plan_add_llm_provider
// does what the console does: it calls the console's own route, in this
// process, as the person. Every rule of the route (its permission gate, its
// validation, the sealing of a key, the provisioning of a project) runs as it
// runs for a click, and there is no second copy of any of them here. The step
// runner has admitted the step before its function runs, so the REST gates that
// ask for the reason of the action and for a recent sign-in are given what the
// runner already decided on (RouteCall.Reason).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// RouteCall is one write of a console route, made as the person.
type RouteCall struct {
	// User is the person of the step, as the step runner built it.
	User auth.User
	// Method and Route are the entry of the action table: Route is its pattern,
	// for example "/api/v2/console/gateway/providers/{configID}/check".
	Method, Route string
	// Path gives the value of each {name} of the pattern.
	Path map[string]string
	// Body is the JSON body of the request, nil for none. It may hold a secret
	// (the key of a provider): the caller never logs or keeps it.
	Body json.RawMessage
	// Reason is what the step runner admitted the step with.
	Reason adminaccess.ReasonInput
	// SignedInRecently is what the step runner decided for the step: the person's
	// console request passed the recent sign-in check. It is the proof that a
	// critical route asks for, and it is the runner's, never an argument.
	SignedInRecently bool
}

// RouteCaller makes the call through the finished router of the console. A
// route it is not told to serve is refused: the set of routes is that of the
// declarations of the write tools.
type RouteCaller interface {
	Call(ctx context.Context, call RouteCall) (Reply, error)
}

// routeFailure is a route that did not answer 2xx. It carries the status and
// never the body: the body of a refusal can echo a value the person typed.
type routeFailure struct {
	status int
	// reason is the code that the route gave for its refusal, when it is one
	// word of lower case letters, digits, dots and underscores. It is never
	// text of the body.
	reason string
}

func (e *routeFailure) Error() string   { return fmt.Sprintf("the route answered %d", e.status) }
func (e *routeFailure) HTTPStatus() int { return e.status }

// RouteReason is the route's own code for its refusal, "" when it gave none.
func (e *routeFailure) RouteReason() string { return e.reason }

var routeReasonPattern = regexp.MustCompile(`^[a-z][a-z0-9_.]{0,63}$`)

// routeReasonOf reads the code of a refusal from the body of a route, from the
// flat form (`code`) or the nested one (`error.code`). Anything that is not a
// plain code is dropped, so no sentence of the body, which can echo what the
// person typed, reaches a plan.
func routeReasonOf(body []byte) string {
	var flat struct {
		Code  string          `json:"code"`
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &flat) != nil {
		return ""
	}
	code := flat.Code
	if code == "" {
		var nested struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(flat.Error, &nested)
		code = nested.Code
	}
	if routeReasonPattern.MatchString(code) {
		return code
	}
	return ""
}

// callRoute makes the call and turns what is not a success into the error of
// the step: a conflict is a state that moved (the plan is stale), a refusal of
// permission stays a refusal, anything else is a failed step. The plan records
// only the registered code of the error.
func callRoute(ctx context.Context, caller RouteCaller, call RouteCall) (Reply, error) {
	if caller == nil {
		return Reply{}, errors.New("adminmcp: no route caller is composed")
	}
	reply, err := caller.Call(ctx, call)
	if err != nil {
		return Reply{}, faults.New(faults.AdminMcpPlanStepFailed, err)
	}
	switch {
	case reply.Status >= 200 && reply.Status < 300:
		return reply, nil
	case reply.Status == http.StatusConflict || reply.Status == http.StatusPreconditionFailed:
		return Reply{}, faults.New(faults.AdminMcpPlanStale, &routeFailure{status: reply.Status, reason: routeReasonOf(reply.Body)})
	case reply.Status == http.StatusForbidden:
		return Reply{}, &routeFailure{status: reply.Status, reason: routeReasonOf(reply.Body)}
	}
	return Reply{}, faults.New(faults.AdminMcpPlanStepFailed, &routeFailure{status: reply.Status, reason: routeReasonOf(reply.Body)})
}

// createdID reads the id a creating route answers, "" when it names none.
func createdID(reply Reply) string {
	var body struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(reply.Body, &body) != nil {
		return ""
	}
	return body.ID
}

// gone is the error of a step whose project or provider is no longer there: the
// state the plan was made from has moved, so the plan is stale.
func gone() error {
	return faults.New(faults.AdminMcpPlanStale, errors.New("a row that the step names is gone"))
}
