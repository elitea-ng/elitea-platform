package agentexecution

// The turn-taking engine at the start of a turn (ADR-0050 decisions 7c and
// 7d, issue 1611).
//
// A human message in a conversation with two or more agents is routed by
// the conversation's floor (turntaking.Route): the first agent answers now,
// the other addressed agents queue behind it (agent_floor_turns, cause
// human_message) in the same admission transaction, with the exchange row
// that hand_floor and the after-settle hook (floor_hook.go) work on. Every
// turn of such a conversation carries AgentExecutionInputV1.floor: the cause
// of the turn and the peers the agent may hand the floor to.
//
// A conversation with one agent, or a service without WithFloor, is
// unchanged.

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strconv"
	"strings"

	"github.com/google/uuid"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/turntaking"
)

// ErrFloorAddressee refuses a message that addresses an agent that is not
// in the conversation. The route answers 422 `addressee_not_in_conversation`.
// It is turntaking's, shared with the desktop Local work start.
var ErrFloorAddressee = turntaking.ErrNotInConversation

// ErrFloorTurnNotQueued refuses starting a floor turn that is no longer
// QUEUED (a newer human message superseded it, or a failure skipped it).
var ErrFloorTurnNotQueued = errors.New("the floor turn is no longer queued")

// maxFloorPeers bounds AgentFloorV1.peers.
const maxFloorPeers = 16

// FloorTurn is a later agent turn of a human message that Main starts
// (floor_hook.go): another addressed agent, or an agent handed the floor.
// Set only by Main's floor hook; never from a request body.
type FloorTurn struct {
	// Cause is turntaking.CauseHumanMessage or turntaking.CauseAgentMention.
	Cause string
	// FromParticipantID is the agent that handed the floor; 0 for an
	// addressed agent of the person's message.
	FromParticipantID objectids.ParticipantID
	// FromName is the handing agent's display name (the peer message fence).
	FromName string
	// ReplyToQuestionID is the person's question an addressed agent answers;
	// empty for an agent-to-agent turn, which asks a question of its own.
	ReplyToQuestionID string
	// Position is the turn's agent_floor_turns position.
	Position int
	// Returned: the floor is back with an agent that handed it, and Answers
	// are what it reads. Cause is the cause of the agent's own turn: it
	// answers whoever asked it.
	Returned bool
	Answers  []FloorPeerAnswer
	// FloorReturns: the agent that handed the floor gets it back after
	// this turn.
	FloorReturns bool
}

// FloorPeerAnswer is one peer's message to the agent the floor returns to.
type FloorPeerAnswer struct {
	// Name is the peer's display name.
	Name string
	Text string
}

func (turn *FloorTurn) valid() bool {
	if turn == nil {
		return true
	}
	switch turn.Cause {
	case turntaking.CauseHumanMessage:
		return turn.FromParticipantID.IsZero() && validUUID(turn.ReplyToQuestionID) && turn.Position > 0
	case turntaking.CauseAgentMention:
		return turn.FromParticipantID.Valid() && turn.ReplyToQuestionID == "" && turn.Position > 0
	}
	return false
}

// FloorAgent is one agent participant of a conversation.
type FloorAgent struct {
	ParticipantID objectids.ParticipantID
	// Name is the persona's display name, else the participant's name.
	Name string
	Role string
}

// ConversationFloor is a conversation's floor settings and agents.
type ConversationFloor struct {
	Settings turntaking.Settings
	Agents   []FloorAgent
}

// FloorStore reads a conversation's floor (repos.AgentFloorRepository).
type FloorStore interface {
	ConversationFloor(ctx context.Context, projectID objectids.ProjectID, conversationUUID string) (ConversationFloor, error)
}

// WithFloor turns the turn-taking engine on. Nil leaves it off.
func (service *CurrentApplicationStartService) WithFloor(store FloorStore) *CurrentApplicationStartService {
	if service != nil {
		service.floor = store
	}
	return service
}

// FloorAdmission is what the admission transaction writes for turn-taking.
type FloorAdmission struct {
	// Exchange is the exchange a new human message starts, with the
	// addressed agents queued behind its first. It supersedes the QUEUED
	// turns of the conversation's earlier exchanges.
	Exchange *FloorExchange
	// StartTurnQuestionID is the QUEUED floor turn this admission starts
	// (QUEUED -> STARTED with the new execution id); the admission is
	// refused (ErrFloorTurnNotQueued) when it is no longer QUEUED.
	StartTurnQuestionID string
}

// FloorExchange is one human message's exchange.
type FloorExchange struct {
	QuestionID         string
	OwnerUserID        objectids.UserID
	TriggerOrigin      string
	FirstParticipantID objectids.ParticipantID
	// Queued are the agents that answer after the first, in order.
	Queued []objectids.ParticipantID
}

// Clone copies the admission.
func (a *FloorAdmission) Clone() *FloorAdmission {
	if a == nil {
		return nil
	}
	clone := *a
	if a.Exchange != nil {
		exchange := *a.Exchange
		exchange.Queued = append([]objectids.ParticipantID(nil), a.Exchange.Queued...)
		clone.Exchange = &exchange
	}
	return &clone
}

var floorTurnNamespace = uuid.MustParse("2b1f8d9c-4a0e-4f6b-9c39-0d5e1b7a6c11")

// FloorTurnQuestionID is the question id of the floor turn at position of
// the exchange of questionID: stable, so a replayed start is the same
// request.
func FloorTurnQuestionID(questionID string, position int) string {
	return uuid.NewSHA1(floorTurnNamespace, []byte(questionID+"\x00"+strconv.Itoa(position))).String()
}

// FloorPeerUserInput is the model-facing user input of an agent-to-agent
// turn: the peer's message, fenced as data (ADR-0044 decision 4 framing).
func FloorPeerUserInput(fromName, message string) string {
	return turntaking.UntrustedPreamble + peerMessageFence(fromName, message)
}

func peerMessageFence(fromName, message string) string {
	encoded, _ := json.Marshal(message)
	from, _ := json.Marshal(fromName)
	// from is a JSON string; the attribute takes its quoted form.
	return "<peer_message from=" + string(from) + ">\n" + string(encoded) + "\n</peer_message>"
}

// floorReturnUserInput is the model-facing user input of the turn in which
// the floor is back: the peers' answers, fenced as data.
func floorReturnUserInput(answers []FloorPeerAnswer) string {
	fences := make([]string, 0, len(answers))
	for _, answer := range answers {
		fences = append(fences, peerMessageFence(answer.Name, answer.Text))
	}
	return turntaking.ReturnPreamble + strings.Join(fences, "\n")
}

// floorPlan is one start's turn-taking view.
type floorPlan struct {
	agents []FloorAgent
	cause  string
	// targets are the agents a human message is routed to; nil for any
	// other turn.
	targets []objectids.ParticipantID
}

// planFloor reads the conversation's floor and, for a new human message,
// routes it: request.TargetParticipantID becomes the first target. It
// answers nil when the engine is off or the conversation has fewer than two
// agents.
func (service *CurrentApplicationStartService) planFloor(
	ctx context.Context, request *CurrentApplicationStartRequest,
) (*floorPlan, error) {
	if service.floor == nil {
		return nil, nil
	}
	conversation, err := service.floor.ConversationFloor(ctx, request.ProjectID, request.ConversationUUID)
	if err != nil {
		return nil, err
	}
	if len(conversation.Agents) < 2 {
		return nil, soleAgentAddressee(conversation.Agents, request)
	}
	plan := &floorPlan{agents: conversation.Agents, cause: turntaking.CauseHumanMessage}
	if request.FloorTurn != nil {
		plan.cause = request.FloorTurn.Cause
		return plan, nil
	}
	if request.UnattendedContinuation != nil || request.HandoffCompletion != nil || request.ThreadRun != nil {
		return plan, nil
	}
	switch request.TriggerOrigin {
	case "", executiondomain.TriggerOriginManual, executiondomain.TriggerOriginAPI:
	default:
		// An automated start addresses its own participant.
		return plan, nil
	}
	ids := make([]objectids.ParticipantID, 0, len(conversation.Agents))
	for _, agent := range conversation.Agents {
		ids = append(ids, agent.ParticipantID)
	}
	// The rule the desktop Local work start uses too (turntaking.RouteMessage);
	// its errors are ErrAgentTargetRequired and ErrFloorAddressee.
	targets, err := turntaking.RouteMessage(conversation.Settings, request.TargetParticipantID, request.AddressedTo, ids)
	if err != nil {
		return nil, err
	}
	request.TargetParticipantID = targets[0]
	plan.targets = targets
	return plan, nil
}

// soleAgentAddressee handles `addressed_to` in a conversation with fewer than
// two agents, where there is no floor to route: a person's message that
// addresses agents is checked against the conversation's agents (an id that is
// not one is ErrFloorAddressee, 422) and goes to the addressed agent. It is
// what lets "@Clarifier @Aksana check this" reach the one agent of a mixed
// conversation; without it the address was ignored and the message went to
// whoever the client named as `participant_id`.
func soleAgentAddressee(agents []FloorAgent, request *CurrentApplicationStartRequest) error {
	if len(request.AddressedTo) == 0 || request.FloorTurn != nil || request.UnattendedContinuation != nil ||
		request.HandoffCompletion != nil || request.ThreadRun != nil || !HumanOrigin(request.TriggerOrigin) {
		return nil
	}
	for _, id := range request.AddressedTo {
		found := false
		for _, agent := range agents {
			found = found || agent.ParticipantID == id
		}
		if !found {
			return ErrFloorAddressee
		}
	}
	request.TargetParticipantID = request.AddressedTo[0]
	return nil
}

// adhocLead is the lead a person's model-chat start goes to: a start that
// names no participant, in a conversation with two or more agents whose floor
// has a lead that is still one of them (turntaking.Route: under `lead` an
// unaddressed message goes to the lead). 0 keeps the repository's refusal,
// ErrAgentTargetRequired (issue 1602). StartCurrentAdhoc asks only after the
// repository refused the start for naming no agent among several, so a plain
// model chat never reads the floor.
//
// A client that shows "To: <lead> (lead)" over a fresh team conversation and
// sends no participant (the web composer before issue 3049, and any client
// that cannot read the floor) is answered by the lead, as the chip says,
// instead of "Pick the agent this message is for".
func (service *CurrentApplicationStartService) adhocLead(ctx context.Context, request CurrentAdhocStartRequest) (objectids.ParticipantID, error) {
	if service.floor == nil || request.TargetParticipantID.Valid() || !HumanOrigin(request.TriggerOrigin) ||
		request.UnattendedContinuation != nil || request.HandoffCompletion != nil || request.ThreadRun != nil {
		return objectids.ParticipantID{}, nil
	}
	conversation, err := service.floor.ConversationFloor(ctx, request.ProjectID, request.ConversationUUID)
	if err != nil {
		return objectids.ParticipantID{}, err
	}
	if len(conversation.Agents) < 2 {
		return objectids.ParticipantID{}, nil
	}
	ids := make([]objectids.ParticipantID, 0, len(conversation.Agents))
	for _, agent := range conversation.Agents {
		ids = append(ids, agent.ParticipantID)
	}
	return turntaking.Lead(conversation.Settings, ids), nil
}

func (service *CurrentApplicationStartService) isOrchestratorFloor(ctx context.Context, request CurrentAdhocStartRequest) (bool, error) {
	if service.floor == nil || request.TargetParticipantID.Valid() || !HumanOrigin(request.TriggerOrigin) ||
		request.UnattendedContinuation != nil || request.HandoffCompletion != nil || request.ThreadRun != nil {
		return false, nil
	}
	conversation, err := service.floor.ConversationFloor(ctx, request.ProjectID, request.ConversationUUID)
	if err != nil {
		return false, err
	}
	return conversation.Settings.Policy == turntaking.PolicyOrchestrator, nil
}

// leadStart is the agent start of a model-chat start that goes to the lead.
// The model chat's llm_settings are deliberately not carried: they are the
// composer's model selector for the conversation's plain model, which this
// message does not reach. The lead answers with its own agent version, as it
// does for any message the floor routes to it (an agent start never takes
// llm_settings: the route refuses them on agent.execute.application.v1).
func (request CurrentAdhocStartRequest) leadStart(lead objectids.ParticipantID) CurrentApplicationStartRequest {
	return CurrentApplicationStartRequest{
		ProjectID: request.ProjectID, ActorUserID: request.ActorUserID,
		ConversationUUID: request.ConversationUUID, TargetParticipantID: lead,
		QuestionID: request.QuestionID, UserInput: request.UserInput,
		InteractionUUID:  request.InteractionUUID,
		MCPTokens:        request.MCPTokens,
		Attachments:      request.Attachments,
		MentionedUserIDs: request.MentionedUserIDs, MentionsEveryone: request.MentionsEveryone,
		TriggerOrigin:   request.TriggerOrigin,
		ProjectSkillIDs: request.ProjectSkillIDs,
		Unattended:      request.Unattended,
	}
}

// input is the turn's AgentFloorV1 for the agent that answers.
func (plan *floorPlan) input(self objectids.ParticipantID) *runtimev1.AgentFloorV1 {
	if plan == nil {
		return nil
	}
	floor := &runtimev1.AgentFloorV1{
		Cause:               plan.cause,
		UnattendedToolsOnly: plan.cause == turntaking.CauseAgentMention,
	}
	for _, agent := range plan.agents {
		if agent.ParticipantID == self {
			continue
		}
		if len(floor.Peers) == maxFloorPeers {
			break
		}
		floor.Peers = append(floor.Peers, &runtimev1.AgentFloorPeerV1{
			ParticipantId: agent.ParticipantID.String(), Name: agent.Name, Role: agent.Role,
		})
	}
	return floor
}

// heartbeatFloor is the floor of a heartbeat act (ADR-0050 decision 2):
// nobody waits on the run, so only its unattended tools are bound, as on an
// agent-to-agent turn. Any other turn keeps floor as it is.
func heartbeatFloor(floor *runtimev1.AgentFloorV1, heartbeat bool) *runtimev1.AgentFloorV1 {
	if !heartbeat {
		return floor
	}
	if floor == nil {
		floor = &runtimev1.AgentFloorV1{}
	}
	floor.Cause = turntaking.CauseHeartbeat
	floor.UnattendedToolsOnly = true
	return floor
}

// admission is what the turn's admission writes for the floor.
func (plan *floorPlan) admission(request CurrentApplicationStartRequest) *FloorAdmission {
	switch {
	case plan == nil:
		return nil
	case request.FloorTurn != nil:
		return &FloorAdmission{StartTurnQuestionID: request.QuestionID}
	case len(plan.targets) == 0:
		return nil
	}
	return &FloorAdmission{Exchange: &FloorExchange{
		QuestionID: request.QuestionID, OwnerUserID: request.ActorUserID,
		TriggerOrigin: request.TriggerOrigin.Stored(), FirstParticipantID: plan.targets[0],
		Queued: append([]objectids.ParticipantID(nil), plan.targets[1:]...),
	}}
}

// applyFloorTurn sets the question fields of the turn: who asks, to whom,
// and whether the person's question is reused.
func applyFloorTurn(turn *CurrentApplicationTurn, plan *floorPlan, request CurrentApplicationStartRequest) {
	floor := request.FloorTurn
	switch {
	case floor != nil && floor.Cause == turntaking.CauseAgentMention:
		turn.QuestionAuthorParticipantID = floor.FromParticipantID
		turn.QuestionAddressedTo = []objectids.ParticipantID{request.TargetParticipantID}
		turn.QuestionVisibility = "side"
		turn.QuestionCause = turntaking.CauseAgentMention
	case floor != nil:
		turn.ReplyToQuestionID = floor.ReplyToQuestionID
	case plan != nil && len(plan.targets) > 0:
		turn.QuestionAddressedTo = append([]objectids.ParticipantID(nil), plan.targets...)
	}
}

// currentMessageID is the chat message group of the question this turn
// writes (#1831), for the worker to show the model its short id. An
// addressed agent's turn reuses the person's question, which is already in
// its history, and its own input is the platform's note: none.
func currentMessageID(request CurrentApplicationStartRequest) *string {
	if request.FloorTurn != nil && request.FloorTurn.ReplyToQuestionID != "" {
		return nil
	}
	id := request.QuestionID
	return &id
}

// floorModelInput is the user input the model sees: a peer's message
// fenced as untrusted data on an agent-to-agent turn, the peers' answers
// when the floor is back, else the request's.
func floorModelInput(request CurrentApplicationStartRequest) string {
	turn := request.FloorTurn
	switch {
	case turn != nil && turn.Returned:
		return floorReturnUserInput(turn.Answers)
	case turn != nil && turn.Cause == turntaking.CauseAgentMention && turn.FloorReturns:
		return turntaking.FloorReturnsNote + FloorPeerUserInput(turn.FromName, request.UserInput)
	case turn != nil && turn.Cause == turntaking.CauseAgentMention:
		return FloorPeerUserInput(turn.FromName, request.UserInput)
	}
	return request.UserInput
}

func validAddressedTo(ids []objectids.ParticipantID) bool {
	if len(ids) > turntaking.MaxAddressed {
		return false
	}
	seen := make(map[objectids.ParticipantID]bool, len(ids))
	for _, id := range ids {
		if id.IsZero() || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}
