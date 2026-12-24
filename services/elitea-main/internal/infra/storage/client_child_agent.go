package storage

import (
	"context"
	"encoding/json"
	"errors"
	"math"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ErrChildAgentNotInAgent: the named agent version is not one of the turn's
// agent's own `application` tools, or the turn has no agent at all.
var ErrChildAgentNotInAgent = errors.New("the agent is not one the running agent nests")

// ErrChildAgentPipeline: the nested version is a pipeline. A pipeline does
// not run as the child of a local turn (the desktop refuses it too, as
// `nested_agents_unsupported`); the person runs the agent in the cloud.
var ErrChildAgentPipeline = errors.New("a pipeline does not run as the child of a local turn")

// ChildAgentAuthorization is one cloud child turn of a local turn to
// authorize (issue 1239).
type ChildAgentAuthorization struct {
	ProjectID objectids.ProjectID
	ActorID   int64
	// TurnApplicationID and TurnVersionID are the live local turn's agent.
	TurnApplicationID objectids.ApplicationID
	TurnVersionID     objectids.ApplicationVersionID
	// ApplicationID and VersionID are the nested agent to run in the cloud.
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	// TurnIsCloudAgent: the live turn answers for a cloud agent of a
	// desktop thread (ADR-0050 decision 7f, issue 1806). The desktop does
	// not run that agent; it relays the turn to the cloud, so the child is
	// the turn's OWN agent version and no other.
	TurnIsCloudAgent bool
}

// ChildAgentGrant is what the authorization resolved about the child.
type ChildAgentGrant struct {
	// Name is the child version's agent name, for the child conversation's
	// title; empty when the version does not carry one.
	Name string
	// AgentType is the child version's `agent_type` (`pipeline` for a
	// pipeline); empty when absent.
	AgentType string
}

// AuthorizeChildAgent decides whether a local turn may run a nested agent as
// a cloud child. Only a DIRECT `application` tool of the turn's own saved
// version qualifies: the desktop runs the turn's agent itself and hands each
// of its nested agents to the cloud, where any deeper nesting runs as it
// would in a cloud turn. Any other version (another agent, a grandchild, an
// agent of a version the turn does not run) is ErrChildAgentNotInAgent, so a
// live turn is never a way to start an arbitrary agent.
//
// A pipeline child is ErrChildAgentPipeline, whatever its nesting.
//
// It answers ErrChildAgentNotInAgent, ErrChildAgentPipeline,
// ErrContentUnavailable or the context's error. The child is run under the caller's own grants by the ordinary start
// use case, which freezes and checks it like any chat turn.
func (service *ClientApplicationVersionService) AuthorizeChildAgent(
	ctx context.Context,
	request ChildAgentAuthorization,
) (ChildAgentGrant, error) {
	if service == nil || service.versions == nil || ctx == nil {
		return ChildAgentGrant{}, ErrContentUnavailable
	}
	if err := ctx.Err(); err != nil {
		return ChildAgentGrant{}, err
	}
	parent := ClientVersionIdentity{ProjectID: request.ProjectID, ApplicationID: request.TurnApplicationID, VersionID: request.TurnVersionID}
	child := ClientVersionIdentity{ProjectID: request.ProjectID, ApplicationID: request.ApplicationID, VersionID: request.VersionID}
	if !parent.valid() || !child.valid() || request.ActorID <= 0 || request.ActorID > math.MaxInt32 {
		return ChildAgentGrant{}, ErrChildAgentNotInAgent
	}
	if request.TurnIsCloudAgent {
		if child != parent {
			return ChildAgentGrant{}, ErrChildAgentNotInAgent
		}
		return service.childGrant(ctx, child)
	}
	record, err := service.readChildAgentVersion(ctx, parent)
	if err != nil {
		return ChildAgentGrant{}, err
	}
	children, err := savedNestedApplications(record.VersionDetails)
	if err != nil {
		return ChildAgentGrant{}, ErrChildAgentNotInAgent
	}
	nested := false
	for _, candidate := range children {
		if objectids.ApplicationIDFromInt64(candidate[0]) == request.ApplicationID && objectids.ApplicationVersionIDFromInt64(candidate[1]) == request.VersionID {
			nested = true
			break
		}
	}
	if !nested {
		return ChildAgentGrant{}, ErrChildAgentNotInAgent
	}
	return service.childGrant(ctx, child)
}

// childGrant reads the child version's name and type; a pipeline is
// ErrChildAgentPipeline.
func (service *ClientApplicationVersionService) childGrant(
	ctx context.Context, child ClientVersionIdentity,
) (ChildAgentGrant, error) {
	childRecord, err := service.readChildAgentVersion(ctx, child)
	if err != nil {
		return ChildAgentGrant{}, err
	}
	var details struct {
		Name      string `json:"name"`
		AgentType string `json:"agent_type"`
	}
	// A version whose name or type is not text still runs; only the title
	// and the type are left empty.
	_ = json.Unmarshal(childRecord.VersionDetails, &details)
	if details.AgentType == "pipeline" {
		return ChildAgentGrant{}, ErrChildAgentPipeline
	}
	return ChildAgentGrant{Name: details.Name, AgentType: details.AgentType}, nil
}

func (service *ClientApplicationVersionService) readChildAgentVersion(
	ctx context.Context,
	identity ClientVersionIdentity,
) (CurrentApplicationVersionRecord, error) {
	record, err := service.versions.ReadCurrentApplicationVersion(ctx, identity.ProjectID, identity.ApplicationID, identity.VersionID)
	if err == nil {
		return record, nil
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return CurrentApplicationVersionRecord{}, contextErr
	}
	if errors.Is(err, ErrContentNotFound) {
		return CurrentApplicationVersionRecord{}, ErrChildAgentNotInAgent
	}
	return CurrentApplicationVersionRecord{}, ErrContentUnavailable
}
