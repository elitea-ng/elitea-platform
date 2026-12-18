package events

import (
	"context"
	"fmt"
	"log/slog"
)

const (
	EventApplicationCreated = "application.created"
	EventApplicationUpdated = "application.updated"
	EventApplicationDeleted = "application.deleted"

	EventSkillCreated = "skill.created"
	EventSkillUpdated = "skill.updated"
	EventSkillDeleted = "skill.deleted"

	EventFolderCreated = "folder.created"
	EventFolderUpdated = "folder.updated"
	EventFolderDeleted = "folder.deleted"

	EventConversationCreated = "conversation.created"
	EventConversationUpdated = "conversation.updated"
	EventConversationDeleted = "conversation.deleted"

	EventMessageCreated = "message.created"

	// EventBudgetSoftAlert is the LLM-gateway 80%-threshold soft-alert event
	// (design §8.3). It flows on gateway.events.project.<id>.events
	// (ProjectChannel), exported from the gateway's NATS account to
	// elitea-main's; the gateway emits it and the project SSE stream relays
	// it.
	EventBudgetSoftAlert = "budget.soft_alert"

	// The five events below were added for #876's second half: wiring the
	// outbound webhook Dispatcher (internal/api/webhook) to real producers
	// instead of leaving it composed against nothing. Each constant is
	// wired at exactly one call site — see that site's own comment for the
	// producer and for why its sibling ("pipeline run FINISHED") is a
	// declared, not a wired, event (below).

	// EventPipelineRunStarted fires the moment an unattended pipeline run is
	// admitted — internal/api/v2/pipelinetriggers/run.go's admit(), the one
	// path both the inbound trigger and the schedule tick use. "Admitted"
	// and "finished" are different facts here: admit() returns as soon as
	// StartCurrentApplication accepts the turn, well before the pipeline's
	// graph has run. See EventPipelineRunSucceeded's comment for why this
	// package does not also emit that fact yet.
	EventPipelineRunStarted = "pipeline.run.started"
	// EventPipelineRunSucceeded and EventPipelineRunFailed are now wired,
	// without editing the claim-fence/settlement engine's own fencing logic
	// — the isolated hook this constant's earlier comment said did not
	// exist. execution.SettlementService gained an AfterSettleHook
	// (WithAfterSettleHooks) that fires strictly AFTER
	// PrepareSettlement's repository call has committed, on its own
	// goroutine, with a recovered panic — see that type's own doc comment.
	// internal/application/pipelineruns.NewSettlementHook is the hook: it
	// looks the settled execution id up in public.pipeline_runs
	// (migrations/shared/0124, written by pipelinetriggers.admit() the
	// moment it emits EventPipelineRunStarted) and emits one of these two
	// only when a row is found — an ordinary chat turn's settlement finds
	// none and stays silent. EventPipelineRunFailed also covers a
	// CANCELLED run (`status: "cancelled"` in the payload) — the catalogue
	// has no third event for that outcome. See
	// internal/application/pipelineruns' package doc for the full
	// sequencing story, including how a FAILED run's error text
	// (output.RuntimeFailureService's FailureObserver) reaches the payload
	// before settlement completes.
	EventPipelineRunSucceeded = "pipeline.run.succeeded"
	EventPipelineRunFailed    = "pipeline.run.failed"
	// EventScheduleFired fires from the SAME admit() call as
	// EventPipelineRunStarted, additionally, when the run's origin is a
	// pipeline_schedules row rather than an inbound trigger. It is elitea-
	// main's OWN scheduling job framework (internal/application/scheduling,
	// registered as pipelinetriggers.ScheduleJob) firing the tick — not a
	// callback FROM the separate elitea-scheduler service INTO elitea-main.
	// elitea-scheduler has no HTTP hook into elitea-main for pipeline
	// schedules to answer through, so that direction is not wired.
	EventScheduleFired = "schedule.fired"
	// EventAgentVersionPublished and EventAgentVersionUnpublished fire from
	// internal/api/v2/eliteacore/handler.go's Publish and Unpublish, once the
	// publish/unpublish transaction has committed.
	EventAgentVersionPublished   = "agent.version.published"
	EventAgentVersionUnpublished = "agent.version.unpublished"
	// EventArtifactUploaded fires from internal/api/v2/artifacts/objects.go's
	// UploadObject, once the object is durably stored.
	EventArtifactUploaded = "artifact.uploaded"
	// EventModerationRequestDecided fires from internal/api/v2/moderation
	// /requests.go's AdministrationRequestUpdate, for every issue_type this
	// resource carries — an ordinary app request AND a Project Request
	// (issue #871) alike, since both flow through the same decision path and
	// a webhook watching this event has no reason to care which table-shape
	// underlies the row.
	EventModerationRequestDecided = "moderation.request.decided"
)

// EventCatalogueEntry names one event type this platform can emit and says
// whether a real producer is wired to it yet. It is the source
// webhook.EventCatalogue (internal/api/webhook) re-exports for the create/
// update handlers' documentation and for tests that assert the picker the
// web client renders (apps/elitea-web/src/features/settings/lib/webhooks
// /webhookEventCatalogue.ts) has not drifted from this list.
type EventCatalogueEntry struct {
	Type        string
	Description string
	// Wired is false for an event this package has named but no producer in
	// this repository emits. As of the SSRF-hardening wave, every declared
	// event is wired — see EventPipelineRunSucceeded/EventPipelineRunFailed's
	// own doc comment for the most recently closed gap. The field stays
	// (rather than being deleted) because it is exactly what would need to
	// flip back to false if a future event is declared ahead of its
	// producer, the same way these two once were.
	Wired bool
}

// Catalogue is every event type this package declares, in the stable order
// the picker renders them. It is deliberately NOT every string a webhook's
// `events` array may legally hold — the API is free text — but every value
// here is one this repository's own producers actually emit.
var Catalogue = []EventCatalogueEntry{
	{Type: EventPipelineRunStarted, Description: "An unattended pipeline run was admitted (inbound trigger or schedule).", Wired: true},
	{Type: EventPipelineRunSucceeded, Description: "An unattended pipeline run finished successfully.", Wired: true},
	{Type: EventPipelineRunFailed, Description: "An unattended pipeline run finished with an error, or was cancelled.", Wired: true},
	{Type: EventScheduleFired, Description: "A pipeline's cron schedule fired and admitted a run.", Wired: true},
	{Type: EventAgentVersionPublished, Description: "An agent (or pipeline) version was published to the catalog.", Wired: true},
	{Type: EventAgentVersionUnpublished, Description: "A published agent version was withdrawn.", Wired: true},
	{Type: EventConversationCreated, Description: "A new chat conversation was created.", Wired: true},
	{Type: EventArtifactUploaded, Description: "A file was uploaded to a project artifact bucket.", Wired: true},
	{Type: EventModerationRequestDecided, Description: "A moderation or project-creation request was approved or rejected.", Wired: true},
}

// AllEventTypes is Catalogue's Type column, for a caller that only needs the
// vocabulary (e.g. a picker's option list).
func AllEventTypes() []string {
	types := make([]string, len(Catalogue))
	for i, entry := range Catalogue {
		types[i] = entry.Type
	}
	return types
}

type Bus interface {
	Publish(ctx context.Context, channel string, eventType string, payload interface{}) error
}

// NoopBus discards every publish. It is the composition root's fallback Bus
// when no live-update NATS bus is configured (ELITEA_EVENTS_NATS_URL unset),
// so such a deployment still gets a working domain-events Publisher: the
// project SSE stream is not registered at all (it is nil-gated separately in
// router.go), but webhook delivery — which reaches this Publisher's Sinks,
// not its Bus — still works, because Emit calls both regardless of whether
// the Bus publish succeeds.
type NoopBus struct{}

func (NoopBus) Publish(context.Context, string, string, interface{}) error { return nil }

// Sink receives every event a Publisher Emits, in addition to the Bus
// publish. webhook.Dispatcher implements this (structurally — this package
// does not import internal/api/webhook, which would be a cycle) to turn a
// domain event into signed HTTP deliveries. A Sink's own work must not block
// the producer that called Emit: Publisher dispatches to each Sink on its own
// goroutine, so a slow or panicking Sink cannot stall a conversation create,
// an artifact upload, or any other request-path Emit call.
type Sink interface {
	HandleDomainEvent(ctx context.Context, projectID, eventType string, payload any)
}

type Publisher struct {
	bus   Bus
	sinks []Sink
	// channel maps a project to the logical channel Emit publishes on.
	channel func(projectID string) string
}

// NewPublisher builds a Publisher over bus, additionally fanning out every
// Emit to sinks (typically the webhook Dispatcher). sinks is variadic and may
// be empty — every existing caller that built a presence-only Publisher over
// its own EventBus keeps working unchanged.
func NewPublisher(bus Bus, sinks ...Sink) *Publisher {
	return &Publisher{bus: bus, sinks: sinks, channel: ProjectChannel}
}

// NewPresencePublisher builds the Publisher canvas presence emits its roster
// through: onto PresenceChannel, elitea-main's own subject, and to no sink.
func NewPresencePublisher(bus Bus) *Publisher {
	return &Publisher{bus: bus, channel: PresenceChannel}
}

func (p *Publisher) Emit(ctx context.Context, projectID, eventType string, payload any) {
	channelFor := p.channel
	if channelFor == nil {
		channelFor = ProjectChannel
	}
	channel := channelFor(projectID)
	if err := p.bus.Publish(ctx, channel, eventType, payload); err != nil {
		slog.Error("events: publish failed", "type", eventType, "project", projectID, "err", err)
	}
	for _, sink := range p.sinks {
		if sink == nil {
			continue
		}
		// Detached from ctx's cancellation: an HTTP handler's request
		// context is cancelled the moment the handler returns, and a
		// webhook delivery that has only just been admitted to a queue must
		// outlive that. WithoutCancel keeps ctx's values (trace ids, if any
		// are ever attached) while dropping its deadline.
		go sink.HandleDomainEvent(context.WithoutCancel(ctx), projectID, eventType, payload)
	}
}

// ProjectChannel is the logical channel of the LLM gateway's events for one
// project. The live-update bus maps it to the NATS subject
// gateway.events.project.<id>.events (internal/infra/natsbus, subjectFor),
// which the gateway publishes budget.soft_alert on in its own NATS account
// and which elitea-main imports (#1076). elitea-main does not publish on it.
func ProjectChannel(projectID string) string {
	return fmt.Sprintf("project:%s:events", projectID)
}

// PresenceChannel is the logical channel of one project's canvas presence
// rosters: NATS subject elitea.events.project.<id>.presence, in elitea-main's
// own NATS account, published by elitea-main alone (#1076). A separate
// family from ProjectChannel so neither producer can speak for the other.
func PresenceChannel(projectID string) string {
	return fmt.Sprintf("project:%s:presence", projectID)
}

// WorkspaceChannel is the logical channel of one project's workspace handoff
// state changes (ADR-0034): NATS subject elitea.events.project.<id>.workspace,
// in elitea-main's own NATS account, published by elitea-main alone. Every
// frame names its audience (the thread's readers); the SSE stream relays it
// only to them and strips the audience.
func WorkspaceChannel(projectID string) string {
	return fmt.Sprintf("project:%s:workspace", projectID)
}

// NewWorkspacePublisher builds the Publisher the workspace handoff emits its
// state changes through: onto WorkspaceChannel, and to no sink.
func NewWorkspacePublisher(bus Bus) *Publisher {
	return &Publisher{bus: bus, channel: WorkspaceChannel}
}

// ConversationsChannel is the logical channel of one project's conversation
// activity frames (client contract 1.12): NATS subject
// elitea.events.project.<id>.conversations, in elitea-main's own NATS
// account, published by elitea-main alone. Every frame names its audience;
// the SSE stream relays it only to them and strips the audience.
func ConversationsChannel(projectID string) string {
	return fmt.Sprintf("project:%s:conversations", projectID)
}

// ProviderTokensChannel is the logical channel of one project's provider
// token frames (issue #3975): NATS subject
// elitea.events.project.<id>.provider_tokens, in elitea-main's own NATS
// account, published by elitea-main alone — the replica that holds the
// invocation's token stream from the provider (providerhost/tokenstream).
// Every frame names its audience, the invoking user; the SSE stream relays
// it only to them and strips the audience.
func ProviderTokensChannel(projectID string) string {
	return fmt.Sprintf("project:%s:provider_tokens", projectID)
}

// NewConversationsPublisher builds the Publisher conversation activity frames
// go through: onto ConversationsChannel, and to no sink.
func NewConversationsPublisher(bus Bus) *Publisher {
	return &Publisher{bus: bus, channel: ConversationsChannel}
}

// SecuritySignalsChannel is the logical channel of the security signal live
// feed (ADR-0058 E5.12): NATS subject elitea.events.security.signals, one
// platform-wide subject in elitea-main's own NATS account (MAIN), published
// by elitea-main alone after a signal commits. A frame carries ids and enums
// only (signal id, project id or null, type, severity); the stream route
// (internal/api/v2/security, Stream) relays it to a viewer who may see that
// project, and the viewer's list reads the signal through the read routes.
const SecuritySignalsChannel = "security:signals"

type DomainEvent struct {
	ProjectID  string `json:"project_id"`
	EntityID   string `json:"entity_id"`
	EntityType string `json:"entity_type"`
	Action     string `json:"action"`
}

// SoftAlertPayload is the soft-alert event body published by elitea-llm-gateway
// on gateway.events.project.<id>.events (design §8.3). The normative contract
// is implemented in services/elitea-llm-gateway/internal/llmproxy/budget_gate.go
// (softAlertPayload struct). Subscribers receive it within a softAlertEnvelope
// (type, source, payload, timestamp). All cost values are int64 nano-USD to
// maintain parity with the NATS governance counters and avoid floating-point
// precision loss.
type SoftAlertPayload struct {
	ProjectID          string `json:"project_id"`
	Scope              string `json:"scope"`
	PeriodStartUnix    int64  `json:"period_start_unix"`
	CostJustBilledNano int64  `json:"cost_just_billed_nano"`

	// Deprecated/historical fields from an earlier design (issue #16):
	// These fields were in the original spec but never implemented in the gateway.
	// Kept as reference for context. DO NOT use these in new code.
	// EventType       string  `json:"event_type"`         // now in envelope.Type
	// OrgID           string  `json:"org_id"`              // never emitted by gateway
	// ThresholdPct    int     `json:"threshold_pct"`       // implicit in business logic
	// AccumulatedCost float64 `json:"accumulated_cost"`   // changed to CostJustBilledNano (int64)
	// Limit           float64 `json:"limit"`               // never emitted by gateway
	// Timestamp       string  `json:"timestamp"`           // now in envelope.Timestamp (time.Time)
}
