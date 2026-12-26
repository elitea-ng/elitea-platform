package pipelinetriggers

// What the webhook routes answer and what they accept (ADR-0069, issue 4552).
//
// The secret of a webhook is in a view only on the answers that make or
// replace it: create, rotate, regenerate and the resume of a suspended
// webhook. It is omitted, not blanked, everywhere else.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The codes of the webhook routes. The registry holds them dotted
// (libs/go/faults/registry/main.json); the wire carries them in snake_case, as
// the skill import codes do.
var (
	codeNameTaken             = wireCode(faults.WebhookNameTaken)
	codeConnectionsRefused    = wireCode(faults.WebhookConnectionsRefused)
	codeRunPermissionRequired = wireCode(faults.WebhookRunPermissionRequired)
	codeNotOwner              = wireCode(faults.WebhookNotOwner)
	codeRevoked               = wireCode(faults.WebhookRevoked)
	codeStateConflict         = wireCode(faults.WebhookStateConflict)
	codeVersionOtherApp       = wireCode(faults.WebhookVersionOtherApplication)
	codeKindDiffers           = wireCode(faults.WebhookKindDiffers)
	codeRotationInProgress    = wireCode(faults.WebhookRotationInProgress)
	codeSecretRequired        = wireCode(faults.WebhookSecretRequired)
	codeSecretUnreadable      = wireCode(faults.WebhookSecretUnreadable)
	codeManageRequired        = wireCode(faults.WebhookManageRequired)
	codeOwnerChangePending    = wireCode(faults.WebhookOwnerChangePending)
	codeNoOwnerChangePending  = wireCode(faults.WebhookNoOwnerChangePending)
	codeOwnerUnchanged        = wireCode(faults.WebhookOwnerUnchanged)
	codeNewOwnerCannotRun     = wireCode(faults.WebhookNewOwnerCannotRun)
	codeSampleEventIgnored    = wireCode(faults.WebhookSampleEventIgnored)
)

// wireCode is the snake_case form of a registered code.
func wireCode(code faults.Code) string { return strings.ReplaceAll(code.String(), ".", "_") }

const (
	maxWebhookName        = 128
	maxWebhookDescription = 2000
)

// webhookView is one webhook as the routes show it.
type webhookView struct {
	ID              string                         `json:"id"`
	Name            string                         `json:"name"`
	Description     string                         `json:"description"`
	ApplicationID   objectids.ApplicationID        `json:"application_id"`
	VersionID       objectids.ApplicationVersionID `json:"version_id"`
	TargetKind      string                         `json:"target_kind"`
	State           string                         `json:"state"`
	SuspendedReason string                         `json:"suspended_reason,omitempty"`
	OwnerID         objectids.UserID               `json:"owner_id"`
	// Address is the path a sender calls. It is not a secret.
	Address         string `json:"address"`
	AuthMode        string `json:"auth_mode"`
	Provider        string `json:"provider"`
	SignatureHeader string `json:"signature_header,omitempty"`
	// Events is omitted when the webhook admits every event.
	Events                 []string `json:"events,omitempty"`
	AllowVariableOverrides bool     `json:"allow_variable_overrides"`
	// OnApprovalRequired is what a run does at a step that needs an approval:
	// the webhook's own value, else the platform default.
	OnApprovalRequired string `json:"on_approval_required"`
	// MaxInFlight, MaxPerWindow and MaxWaitingApproval are the limits this
	// webhook sets for itself; null takes the platform default
	// (webhook_limits.go).
	MaxInFlight        *int `json:"max_in_flight"`
	MaxPerWindow       *int `json:"max_per_window"`
	MaxWaitingApproval *int `json:"max_waiting_approval"`
	// PendingOwnerID is the member who must accept a change of owner while the
	// webhook is pending_acceptance; OwnerChangeRequestedBy and
	// OwnerChangeRequestedAt say who asked and when (ADR-0069 decision 7a).
	PendingOwnerID           *objectids.UserID `json:"pending_owner_id,omitempty"`
	OwnerChangeRequestedBy   *objectids.UserID `json:"owner_change_requested_by,omitempty"`
	OwnerChangeRequestedAt   *time.Time        `json:"owner_change_requested_at,omitempty"`
	CreatedBy                objectids.UserID  `json:"created_by"`
	CreatedAt                time.Time         `json:"created_at"`
	RotatedAt                *time.Time        `json:"rotated_at,omitempty"`
	RevokedAt                *time.Time        `json:"revoked_at,omitempty"`
	LastUsedAt               *time.Time        `json:"last_used_at,omitempty"`
	LastExecutionID          string            `json:"last_execution_id,omitempty"`
	PreviousSecretValidUntil *time.Time        `json:"previous_secret_valid_until,omitempty"`
	// ApplicationName and VersionName name what the webhook runs. They are set
	// only in a list, where a row alone would show two GUIDs.
	ApplicationName string `json:"application_name,omitempty"`
	VersionName     string `json:"version_name,omitempty"`
	// Grant is the newest grant of "run without asking", in any state. It is set
	// only in a list, and only for a webhook that ever had one.
	Grant *webhookGrantSummary `json:"grant,omitempty"`
	// CallerIsOwner is the caller being the owner: the one who may make a grant
	// and the one who may answer a waiting run. Set only in a list.
	CallerIsOwner *bool `json:"caller_is_owner,omitempty"`
	// The thread of a workspace_thread webhook, its prompt and the grant of its
	// turn (`thread_grant`: the `grant` of a webhook is run without asking);
	// absent for every other kind.
	webhookThreadView
	// Secret and SecretURL are set only by the routes that make a secret.
	Secret    string `json:"secret,omitempty"`
	SecretURL string `json:"secret_url,omitempty"`
}

// webhookAddressOf is the address a sender is given: the id, and the provider
// suffix a preset has.
func webhookAddressOf(hook webhookRow) string {
	address := webhookAddress(hook.ID)
	if hook.Provider != "" && hook.Provider != ProviderCustom {
		address += "/" + hook.Provider
	}
	return address
}

// webhookViewOf builds the view of a row. A read failure of the platform
// default shows `fail`, which is also what a run would do.
func (h *Handler) webhookViewOf(ctx context.Context, hook webhookRow, now time.Time) webhookView {
	stored := ""
	if hook.OnApprovalRequired != nil {
		stored = *hook.OnApprovalRequired
	}
	action, err := h.webhookOnApprovalRequired(ctx, stored)
	if err != nil {
		h.log().Warn("pipelinetriggers: read on_approval_required of a webhook", "err", err)
	}
	view := webhookView{
		ID: hook.ID.String(), Name: hook.Name, Description: hook.Description,
		ApplicationID: hook.ApplicationID, VersionID: hook.VersionID,
		TargetKind: hook.TargetKind, State: hook.State, OwnerID: hook.OwnerID,
		Address: webhookAddressOf(hook), AuthMode: hook.AuthMode, Provider: hook.Provider,
		SignatureHeader: hook.SignatureHeader, Events: hook.EventFilter,
		AllowVariableOverrides: hook.AllowVariableOverrides, OnApprovalRequired: string(action),
		CreatedBy: hook.CreatedBy, CreatedAt: hook.CreatedAt, RotatedAt: hook.RotatedAt,
		RevokedAt: hook.RevokedAt, LastUsedAt: hook.LastUsedAt,
		MaxInFlight: hook.Limits.InFlight, MaxPerWindow: hook.Limits.PerWindow,
		MaxWaitingApproval: hook.Limits.WaitingApproval,
		webhookThreadView:  webhookThreadViewOf(hook),
	}
	if hook.State == webhookStatePendingAcceptance {
		view.PendingOwnerID = hook.PendingOwnerID
		view.OwnerChangeRequestedBy = hook.OwnerChangeRequestedBy
		view.OwnerChangeRequestedAt = hook.OwnerChangeRequestedAt
	}
	if hook.SuspendedReason != nil {
		view.SuspendedReason = *hook.SuspendedReason
	}
	if hook.LastExecutionID != nil {
		view.LastExecutionID = *hook.LastExecutionID
	}
	if hook.PreviousValidUntil != nil && now.Before(*hook.PreviousValidUntil) {
		view.PreviousSecretValidUntil = hook.PreviousValidUntil
	}
	return view
}

// withWebhookSecret adds the credential-bearing fields. A signing webhook
// gets no `secret_url`: the query carrier is a way to present a bearer
// secret, which a signing webhook does not accept.
func withWebhookSecret(view webhookView, secret string) webhookView {
	view.Secret = secret
	if !modeSigns(view.AuthMode) {
		view.SecretURL = view.Address + "?" + TriggerTokenQueryParam + "=" + secret
	}
	return view
}

// createWebhookBody is what a create reads beside the authentication mode
// (authmode.go reads `type`, `provider`, `auth_mode` and `signature_header`)
// and the controls (`events`, `allow_variable_overrides`, `on_approval_required`).
type createWebhookBody struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// TargetKind, when sent, must be the kind of the version.
	TargetKind string `json:"target_kind"`
	// Secret is the signing token GitLab made. Every other webhook gets its
	// secret from the platform, and a body that names one is refused.
	Secret string `json:"secret"`
}

var errInvalidWebhookBody = errors.New("pipelinetriggers: the webhook body is not valid")

// parseCreateWebhookBody reads and checks the name and the description.
func parseCreateWebhookBody(raw []byte) (createWebhookBody, error) {
	var body createWebhookBody
	if len(raw) == 0 || json.Unmarshal(raw, &body) != nil {
		return createWebhookBody{}, errInvalidWebhookBody
	}
	var err error
	if body.Name, err = cleanWebhookName(body.Name); err != nil {
		return createWebhookBody{}, err
	}
	if body.Description, err = cleanWebhookDescription(body.Description); err != nil {
		return createWebhookBody{}, err
	}
	return body, nil
}

// cleanWebhookName trims the name and refuses an empty, a long or a control-
// character name. The database checks the same bounds on the trimmed text.
func cleanWebhookName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if count := utf8.RuneCountInString(name); count < 1 || count > maxWebhookName ||
		strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", errInvalidWebhookBody
	}
	return name, nil
}

func cleanWebhookDescription(description string) (string, error) {
	description = strings.TrimSpace(description)
	if utf8.RuneCountInString(description) > maxWebhookDescription {
		return "", errInvalidWebhookBody
	}
	return description, nil
}

// patchWebhookBody is what a change may carry. Every field is optional; a
// pointer says "named". The version, the owner, the mode and the secret
// cannot be changed here.
type patchWebhookBody struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
}

// moveWebhookBody is the body of Move to version.
type moveWebhookBody struct {
	VersionID objectids.ApplicationVersionID `json:"version_id"`
}

// rotateWebhookBody is the body of rotate and regenerate.
type rotateWebhookBody struct {
	// OverlapHours is how long the previous secret stays valid (rotate only).
	OverlapHours *int `json:"overlap_hours"`
	// Secret is the new secret the sender made, for a webhook whose secret
	// the platform cannot make (a GitLab signing token).
	Secret string `json:"secret"`
}

// webhookThreadView is the thread part of a webhook. Its grant is named
// `thread_grant` because `grant` of a webhook is "run without asking".
type webhookThreadView struct {
	ConversationUUID string           `json:"conversation_uuid,omitempty"`
	Prompt           string           `json:"prompt,omitempty"`
	ThreadGrant      *threadGrantBody `json:"thread_grant,omitempty"`
}

func webhookThreadViewOf(hook webhookRow) webhookThreadView {
	view := threadViewOf(hook.TargetKind, hook.Target)
	return webhookThreadView{ConversationUUID: view.ConversationUUID, Prompt: view.Prompt, ThreadGrant: view.Grant}
}
