package notifications

// The one list of centry.notifications.event_type values (ADR-0058 finding
// D-8, story E11.5c, issue 2713).
//
// The column stays free text (001_initial.sql says why: rows a legacy
// release wrote keep their types), so nothing in the database stops a typo
// or an unlisted type. This list does, in CI: event_types_test.go walks
// every INSERT INTO centry.notifications in elitea-main, and the sqlc
// queries, and fails when a writer binds a value that is not one of the
// constants below, or a string literal instead of a constant. It also
// checks that every type the web and mobile clients name is listed.
//
// Adding a type: add a constant here, add it to writtenTypes (or
// legacyTypes for a type only older releases wrote), and use the constant
// in the writer. A client that does not know a type renders meta.message.

// EventType is one value of centry.notifications.event_type.
type EventType string

// Types elitea-main writes today.
const (
	EventTypeAgentApprovalRequired  EventType = "agent_approval_required"
	EventTypeAgentBreakerTripped    EventType = "agent_breaker_tripped"
	EventTypeAgentHeartbeat         EventType = "agent_heartbeat"
	EventTypeAgentWorkforceChanged  EventType = "agent_workforce_changed"
	EventTypeArtifactBucketExpiring EventType = "artifact_bucket_expiring"
	// EventTypeChatUserAdded tells a user another user added them to a
	// conversation (issue 3706). Meta: membership.go.
	EventTypeChatUserAdded           EventType = "chat_user_added"
	EventTypeChatUserMentioned       EventType = "chat_user_mentioned"
	EventTypeCredentialRevokedStale  EventType = "credential_revoked_stale"
	EventTypeCredentialStale         EventType = "credential_stale"
	EventTypeDelegationClosureGrew   EventType = "delegation_closure_grew"
	EventTypeDelegationGrantStale    EventType = "delegation_grant_stale"
	EventTypeDelegationLegacyPending EventType = "delegation_legacy_pending"
	EventTypeIndexDataChanged        EventType = "index_data_changed"
	// EventTypeInboundWebhookSuspended tells the administrators of a project
	// that an inbound webhook stopped because its owner has no access any
	// more (ADR-0069 decision 7, issue 4553). Meta: webhook_id, webhook_name,
	// application_id, version_id, reason.
	EventTypeInboundWebhookSuspended EventType = "inbound_webhook_suspended"
	// EventTypeInboundWebhookGrantEnded tells the owner of an inbound webhook
	// that the grant that let its runs use named tools without asking has
	// ended (ADR-0069 decision 14, issue 4560). The webhook goes on; its runs
	// ask again. Meta: message, webhook_id, webhook_name, reason, ended_by.
	EventTypeInboundWebhookGrantEnded EventType = "inbound_webhook_grant_ended"
	// EventTypeInboundWebhookGrantLimit tells the owner that a limit of the
	// grant (runs per hour, uses per day, spend per day) stopped it for the
	// period (ADR-0069 decision 14, issue 4588), once per period. The webhook
	// asks until the period ends. Meta: message, webhook_id, webhook_name, limit.
	EventTypeInboundWebhookGrantLimit EventType = "inbound_webhook_grant_limit"
	// EventTypeInboundWebhookGrantUses tells the owner, once for each finished
	// day, how many times the grant let a tool run without asking. Meta:
	// message, webhook_id, webhook_name, day, uses.
	EventTypeInboundWebhookGrantUses      EventType = "inbound_webhook_grant_uses"
	EventTypeMarketplaceUpdateAvailable   EventType = "marketplace_update_available"
	EventTypeMarketplaceUpgradeApplied    EventType = "marketplace_upgrade_applied"
	EventTypeMarketplaceUpgradeNeedsHuman EventType = "marketplace_upgrade_needs_approval"
	EventTypeMarketplaceVersionYanked     EventType = "marketplace_version_yanked"
	EventTypeModerationApproved           EventType = "moderation_approved"
	EventTypeModerationRejected           EventType = "moderation_rejected"
	EventTypePermissionTrimmingCandidates EventType = "permission_trimming_candidates"
	EventTypePersonalAccessTokenExpiring  EventType = "personal_access_token_expiring"
	EventTypeRunFinished                  EventType = "run_finished"
	// EventTypeSecuritySignal is the bell of a security signal notification
	// route (ADR-0058 E5.6b, issue 2671): one signal, or the one "more
	// signals" notice of an hour over the route's rate cap (meta.kind).
	EventTypeSecuritySignal EventType = "security_signal"
	// EventTypeUserAddedToProject tells a user another user added them to a
	// project (issue 3707). The value is the one older releases named the
	// type with, so the clients that render it keep working. Meta:
	// membership.go.
	EventTypeUserAddedToProject        EventType = "user_was_added_to_some_project_as_teammate"
	EventTypeWorkspaceIdleExpiring     EventType = "workspace_idle_expiring"
	EventTypeWorkspaceReclaimRequested EventType = "workspace_reclaim_requested"
)

// Types only an older release wrote. Their rows may still exist and the
// clients still render them (the web's NotificationEventType mirrors the
// legacy enum), so they are listed; no writer here may use them.
const (
	EventTypeLegacyAgentUnpublished             EventType = "agent_unpublished"
	EventTypeLegacyAuthorApproval               EventType = "author_approval"
	EventTypeLegacyAuthorReject                 EventType = "author_reject"
	EventTypeLegacyBucketExpirationWarning      EventType = "bucket_expiration_warning"
	EventTypeLegacyComments                     EventType = "comments"
	EventTypeLegacyContributorRequestForPublish EventType = "contributor_request_for_publish_approve"
	EventTypeLegacyModeratorApprovalOfVersion   EventType = "moderator_approval_of_version"
	EventTypeLegacyModeratorRejectOfVersion     EventType = "moderator_reject_of_version"
	EventTypeLegacyModeratorUnpublish           EventType = "moderator_unpublish"
	EventTypeLegacyPrivateProjectCreated        EventType = "private_project_created"
	EventTypeLegacyRates                        EventType = "rates"
	EventTypeLegacyRewardNewLevel               EventType = "reward_new_level"
	EventTypeLegacySpendingLimitExpiring        EventType = "spending_limit_expiring"
	EventTypeLegacySpendingLimitIsExpired       EventType = "spending_limit_is_expired"
	EventTypeLegacyTokenExpiring                EventType = "token_expiring"
	EventTypeLegacyTokenIsExpired               EventType = "token_is_expired"
)

var writtenTypes = []EventType{
	EventTypeAgentApprovalRequired, EventTypeAgentBreakerTripped, EventTypeAgentHeartbeat,
	EventTypeAgentWorkforceChanged, EventTypeArtifactBucketExpiring, EventTypeChatUserAdded,
	EventTypeChatUserMentioned,
	EventTypeCredentialRevokedStale, EventTypeCredentialStale, EventTypeDelegationClosureGrew,
	EventTypeDelegationGrantStale, EventTypeDelegationLegacyPending, EventTypeIndexDataChanged,
	EventTypeInboundWebhookSuspended, EventTypeInboundWebhookGrantEnded,
	EventTypeInboundWebhookGrantLimit, EventTypeInboundWebhookGrantUses,
	EventTypeMarketplaceUpdateAvailable, EventTypeMarketplaceUpgradeApplied,
	EventTypeMarketplaceUpgradeNeedsHuman, EventTypeMarketplaceVersionYanked,
	EventTypeModerationApproved, EventTypeModerationRejected, EventTypePermissionTrimmingCandidates,
	EventTypePersonalAccessTokenExpiring, EventTypeRunFinished, EventTypeSecuritySignal,
	EventTypeUserAddedToProject, EventTypeWorkspaceIdleExpiring, EventTypeWorkspaceReclaimRequested,
}

var legacyTypes = []EventType{
	EventTypeLegacyAgentUnpublished, EventTypeLegacyAuthorApproval, EventTypeLegacyAuthorReject,
	EventTypeLegacyBucketExpirationWarning, EventTypeLegacyComments,
	EventTypeLegacyContributorRequestForPublish, EventTypeLegacyModeratorApprovalOfVersion,
	EventTypeLegacyModeratorRejectOfVersion, EventTypeLegacyModeratorUnpublish,
	EventTypeLegacyPrivateProjectCreated, EventTypeLegacyRates, EventTypeLegacyRewardNewLevel,
	EventTypeLegacySpendingLimitExpiring, EventTypeLegacySpendingLimitIsExpired,
	EventTypeLegacyTokenExpiring, EventTypeLegacyTokenIsExpired,
}

// WrittenEventTypes returns the types elitea-main writes, in list order.
func WrittenEventTypes() []EventType { return append([]EventType(nil), writtenTypes...) }

// LegacyEventTypes returns the types only older releases wrote.
func LegacyEventTypes() []EventType { return append([]EventType(nil), legacyTypes...) }

// KnownEventType reports whether value is a listed type, written or legacy.
func KnownEventType(value string) bool {
	for _, list := range [][]EventType{writtenTypes, legacyTypes} {
		for _, t := range list {
			if string(t) == value {
				return true
			}
		}
	}
	return false
}
