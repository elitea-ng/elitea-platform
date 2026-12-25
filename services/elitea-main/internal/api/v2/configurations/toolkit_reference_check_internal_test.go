package configurations

// The decision half of CheckToolkitCredentialReference (issue 3721): what a
// toolkit's credential reference reports to the agent's version validator.
// Each case asserts what the resolver and the probe RECEIVED, not only the
// verdict, because "reported nothing" and "checked nothing" look the same.

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func githubReference() map[string]any {
	return map[string]any{"elitea_title": "qa5-tk-cred-bad", "private": false}
}

func TestAToolkitReferenceTheProviderRejectsIsReportedAsFailed(t *testing.T) {
	resolver := &recordingStoredResolver{resolved: map[string]any{
		"credential": map[string]any{
			"elitea_title":       "qa5-tk-cred-bad",
			"access_token":       "{{secret.qa5_tk_missing_secret}}",
			"configuration_type": "github",
		},
	}}
	checker := &recordingToolkitChecker{outcome: ToolkitCheckOutcome{
		Reason: ToolkitCheckReasonAuthFailed, Message: toolkitCheckAuthFailedMessage,
	}}
	handler := storedCheckHandler(WithStoredConfigurationResolver(resolver), WithToolkitConnectionChecker(checker))
	user := objectids.UserIDFromTestNumber(4964)

	verdict := handler.CheckToolkitCredentialReference(context.Background(), objectids.ProjectIDFromTestNumber(16), &user, "github", githubReference())

	if !verdict.Failed || verdict.Unresolved || verdict.Reason != ToolkitCheckReasonAuthFailed {
		t.Fatalf("verdict = %+v, want a failed auth_failed verdict", verdict)
	}
	if verdict.Message != toolkitCheckAuthFailedMessage {
		t.Fatalf("message = %q, want the probe's fixed message", verdict.Message)
	}
	if len(resolver.requests) != 1 {
		t.Fatalf("resolver called %d times, want 1", len(resolver.requests))
	}
	request := resolver.requests[0]
	if request.ProjectID != objectids.ProjectIDFromTestNumber(16) || request.AuthorID == nil || *request.AuthorID != objectids.UserIDFromTestNumber(4964) {
		t.Fatalf("resolution = %+v, want project 16 and the caller as the private-reference user", request)
	}
	if got, _ := request.Data["credential"].(map[string]any); got["elitea_title"] != "qa5-tk-cred-bad" {
		t.Fatalf("the resolver was not handed the reference: %v", request.Data)
	}
	if len(checker.types) != 1 || checker.types[0] != "github" {
		t.Fatalf("probe types = %v, want one github probe", checker.types)
	}
}

func TestAToolkitReferenceThatDoesNotResolveIsReportedWithoutAProbe(t *testing.T) {
	resolver := &recordingStoredResolver{err: errors.New("opaque")}
	checker := &recordingToolkitChecker{}
	handler := storedCheckHandler(WithStoredConfigurationResolver(resolver), WithToolkitConnectionChecker(checker))

	verdict := handler.CheckToolkitCredentialReference(context.Background(), objectids.ProjectIDFromTestNumber(16), nil, "github", githubReference())

	if !verdict.Unresolved || verdict.Message != toolkitReferenceUnresolvedMessage {
		t.Fatalf("verdict = %+v, want unresolved with the stored check's wording", verdict)
	}
	if len(checker.types) != 0 {
		t.Fatalf("an unresolved reference must not be probed, got %v", checker.types)
	}
}

func TestAToolkitReferenceReportsNothingWithoutAVerdictAboutTheCredential(t *testing.T) {
	resolved := map[string]any{"credential": map[string]any{"access_token": "t", "configuration_type": "github"}}
	for _, reason := range []string{ToolkitCheckReasonOK, ToolkitCheckReasonUnreachable, ToolkitCheckReasonUnsupportedType, ""} {
		checker := &recordingToolkitChecker{outcome: ToolkitCheckOutcome{Reason: reason, Message: "m"}}
		handler := storedCheckHandler(
			WithStoredConfigurationResolver(&recordingStoredResolver{resolved: resolved}),
			WithToolkitConnectionChecker(checker))
		if verdict := handler.CheckToolkitCredentialReference(context.Background(), objectids.ProjectIDFromTestNumber(16), nil, "github", githubReference()); verdict.Reported() {
			t.Fatalf("reason %q reported %+v; only auth_failed is a verdict about the credential", reason, verdict)
		}
	}

	// A type with no toolkit probe is never resolved at all.
	resolver := &recordingStoredResolver{resolved: resolved}
	handler := storedCheckHandler(WithStoredConfigurationResolver(resolver), WithToolkitConnectionChecker(&recordingToolkitChecker{}))
	if verdict := handler.CheckToolkitCredentialReference(context.Background(), objectids.ProjectIDFromTestNumber(16), nil, "pgvector", githubReference()); verdict.Reported() {
		t.Fatalf("an unprobed type reported %+v", verdict)
	}
	if len(resolver.requests) != 0 {
		t.Fatalf("an unprobed type was resolved %d times", len(resolver.requests))
	}

	// No resolver composed: nothing is checked, nothing is reported.
	if verdict := storedCheckHandler().CheckToolkitCredentialReference(context.Background(), objectids.ProjectIDFromTestNumber(16), nil, "github", githubReference()); verdict.Reported() {
		t.Fatalf("an uncomposed check reported %+v", verdict)
	}
}
