// toolkit_reference_check.go checks the credential a TOOLKIT names, for the
// agent's version validator (issue 3721).
//
// A toolkit does not hold a credential; it holds a reference to one:
// `{"github_configuration": {"elitea_title": "...", "private": false}}`. The
// toolkit page checks the credential the user picked through the stored check
// (stored_check.go). The agent page shows the same toolkit as a card, and that
// card had nothing to ask: the version validator only checked that the version
// exists. This file answers the card's question with the same two pieces the
// stored check uses, in the same order: the stored resolver redeems the
// reference and its secrets, then the toolkit probe asks the provider.
//
// What it reports, and what it does not:
//
//   - a reference that does not resolve (the credential is gone, or a secret
//     it names does not redeem) is reported as unresolved;
//   - a probe that answers auth_failed is reported as failed, with the probe's
//     fixed message. That is the one probe reason that is a verdict ABOUT THE
//     CREDENTIAL; unreachable, an unsupported method and a check this build
//     cannot run are not, and are reported as nothing, exactly as the toolkit
//     page's save warning does (features/credentials credentialValidationStatus);
//   - nothing else. It writes nothing, and the resolved plaintext goes to the
//     probe and is dropped: no message carries provider text or secret material.
package configurations

import (
	"context"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ToolkitCredentialVerdict is the answer for ONE credential reference of a
// toolkit. The zero value means "nothing to report": the reference was not
// checked, or the check reached no verdict about the credential.
type ToolkitCredentialVerdict struct {
	// Unresolved is true when the reference or a secret it names does not
	// resolve.
	Unresolved bool
	// Failed is true when the provider rejected the credential (auth_failed).
	Failed bool
	// Reason is the probe's reason for a failed check (auth_failed).
	Reason string
	// Message is a fixed, user-facing sentence. It never carries provider
	// text or credential material.
	Message string
}

// Reported reports whether the verdict is something to show.
func (v ToolkitCredentialVerdict) Reported() bool { return v.Unresolved || v.Failed }

// toolkitReferenceUnresolvedMessage is the stored check's own wording for the
// same condition, so the toolkit page and the agent card say the same thing.
const toolkitReferenceUnresolvedMessage = "This credential could not be resolved. Check that its secret and any referenced configuration still exist."

// toolkitReferenceKey is the key the reference is resolved under. Only the
// reference object is handed to the resolver, never the toolkit's whole
// settings: nothing else in the toolkit needs redeeming for this answer.
const toolkitReferenceKey = "credential"

// CheckToolkitCredentialReference resolves and probes ONE credential reference
// a toolkit holds. credentialType is the reference's key without its
// `_configuration` suffix; reference is the stored object
// (`{"elitea_title", "private"}`). userID resolves a private reference against
// that user's personal project; nil leaves a private reference unresolved.
//
// A type this build has no toolkit probe for, and a deployment that does not
// compose the resolver or the probe, answer the zero verdict: absence of a
// check is not evidence about the credential.
//
// It implements eliteacore.ToolkitCredentialChecker, whose project is still a
// number (#4465); the first line gives it its type.
func (h *Handler) CheckToolkitCredentialReference(
	ctx context.Context,
	project int32,
	userID *int32,
	credentialType string,
	reference map[string]any,
) ToolkitCredentialVerdict {
	projectID := project
	if h == nil || h.storedResolver == nil || h.toolkitChecker == nil || projectID <= 0 || reference == nil {
		return ToolkitCredentialVerdict{}
	}
	if !IsToolkitCheckableType(credentialType) {
		return ToolkitCredentialVerdict{}
	}

	resolved, err := h.storedResolver.ResolveStoredConfiguration(ctx, StoredConfigurationResolution{
		ProjectID: objectids.ProjectIDFromInt64(int64(projectID)),
		AuthorID:  userID,
		Data:      map[string]any{toolkitReferenceKey: cloneReference(reference)},
	})
	if ctx.Err() != nil {
		// No answer was reached: the request ended or the budget ran out.
		return ToolkitCredentialVerdict{}
	}
	credential, _ := resolved[toolkitReferenceKey].(map[string]any)
	if err != nil || credential == nil {
		slog.WarnContext(ctx, "version_validator: a toolkit credential reference did not resolve",
			"type", credentialType, "project_id", projectID, "err", err)
		return ToolkitCredentialVerdict{Unresolved: true, Message: toolkitReferenceUnresolvedMessage}
	}

	// The row the reference named decides the probe, not the key it sat under.
	configType := credentialType
	if named, ok := credential["configuration_type"].(string); ok && named != "" {
		configType = named
	}
	if !IsToolkitCheckableType(configType) {
		return ToolkitCredentialVerdict{}
	}
	outcome := h.toolkitChecker.CheckToolkit(ctx, configType, credential)
	if outcome.Reason != ToolkitCheckReasonAuthFailed {
		return ToolkitCredentialVerdict{}
	}
	return ToolkitCredentialVerdict{Failed: true, Reason: outcome.Reason, Message: outcome.Message}
}

// cloneReference copies the reference's top level, so the resolver's
// expansion cannot write into the caller's settings map.
func cloneReference(reference map[string]any) map[string]any {
	clone := make(map[string]any, len(reference))
	for key, value := range reference {
		clone[key] = value
	}
	return clone
}
