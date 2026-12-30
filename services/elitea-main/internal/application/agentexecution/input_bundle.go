package agentexecution

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"google.golang.org/protobuf/proto"
)

const (
	requestEntryID           = "agent-request"
	agentInputSchemaRevision = "elitea.runtime.agent-execution-input.v1"
)

var ErrInvalidAuthoritativeAgentInput = errors.New("invalid authoritative agent input")

type InputProfile struct {
	Classification        string
	RequiredGrantAudience string
}

func (p InputProfile) validate() error {
	if p.Classification == "" || p.Classification == "synthetic" ||
		p.RequiredGrantAudience == "" {
		return ErrInvalidAuthoritativeAgentInput
	}
	return nil
}

// InputBundleFactory stores the complete resolved agent request as immutable
// protobuf data-plane content. Only its entry reference is eligible for the
// worker command/control plane.
type InputBundleFactory struct {
	profile InputProfile
	newID   executionapp.IDGenerator
}

func NewInputBundleFactory(
	profile InputProfile,
	newID executionapp.IDGenerator,
) (*InputBundleFactory, error) {
	if err := profile.validate(); err != nil {
		return nil, err
	}
	if newID == nil {
		return nil, errors.New("agent input ID generator is required")
	}
	return &InputBundleFactory{profile: profile, newID: newID}, nil
}

func (f *InputBundleFactory) Build(
	ctx context.Context,
	input *runtimev1.AgentExecutionInputV1,
	clientStreamID,
	clientMessageID,
	sioEvent string,
) (executiondomain.InputBundle, executiondomain.AgentExecutionBinding, error) {
	if err := ctx.Err(); err != nil {
		return executiondomain.InputBundle{}, executiondomain.AgentExecutionBinding{}, err
	}
	if err := validateAuthoritativeInput(input); err != nil {
		return executiondomain.InputBundle{}, executiondomain.AgentExecutionBinding{}, err
	}

	content, err := proto.MarshalOptions{Deterministic: true}.Marshal(input)
	if err != nil {
		return executiondomain.InputBundle{}, executiondomain.AgentExecutionBinding{}, ErrInvalidAuthoritativeAgentInput
	}
	return f.BuildFromContent(ctx, input, content, clientStreamID, clientMessageID, sioEvent)
}

// BuildFromContent is Build for an input the caller has already validated
// with validateAuthoritativeInput and marshalled with the deterministic
// options: content MUST be exactly that marshalling of input. Admission uses
// it when nothing changed the input since its first validation (ADR-0074,
// issue 4840), so the request is validated and marshalled once.
func (f *InputBundleFactory) BuildFromContent(
	ctx context.Context,
	input *runtimev1.AgentExecutionInputV1,
	content []byte,
	clientStreamID,
	clientMessageID,
	sioEvent string,
) (executiondomain.InputBundle, executiondomain.AgentExecutionBinding, error) {
	if err := ctx.Err(); err != nil {
		return executiondomain.InputBundle{}, executiondomain.AgentExecutionBinding{}, err
	}
	if len(content) == 0 || len(content) > executiondomain.MaxAgentExecutionInputBytes {
		return executiondomain.InputBundle{}, executiondomain.AgentExecutionBinding{}, ErrInvalidAuthoritativeAgentInput
	}
	bundleID, err := f.newID()
	if err != nil {
		return executiondomain.InputBundle{}, executiondomain.AgentExecutionBinding{}, fmt.Errorf("generate agent input bundle ID: %w", err)
	}
	contentID, err := f.newID()
	if err != nil {
		return executiondomain.InputBundle{}, executiondomain.AgentExecutionBinding{}, fmt.Errorf("generate agent input content ID: %w", err)
	}
	if bundleID == "" || contentID == "" {
		return executiondomain.InputBundle{}, executiondomain.AgentExecutionBinding{}, errors.New("agent input ID generator returned an empty ID")
	}

	contentDigest := runtimedomain.SHA256(content)
	contentVersion := contentDigest.String()
	bundleVersion := "admission:" + bundleID
	manifest, err := proto.MarshalOptions{Deterministic: true}.Marshal(
		&runtimev1.ExecutionInputBundleV1{
			InputBundleId:    bundleID,
			ImmutableVersion: bundleVersion,
			Entries: []*runtimev1.ExecutionInputEntryV1{{
				EntryId:          requestEntryID,
				ImmutableVersion: contentVersion,
				SemanticRole:     executiondomain.AgentExecutionRequestRole,
				Content: &runtimev1.ScopedContentReferenceV1{
					ContentId:             contentID,
					ImmutableVersion:      contentVersion,
					MediaType:             executiondomain.AgentExecutionInputMediaType,
					ByteLength:            uint64(len(content)),
					Digest:                agentDigestProto(contentDigest),
					Classification:        f.profile.Classification,
					RequiredGrantAudience: f.profile.RequiredGrantAudience,
				},
			}},
		},
	)
	if err != nil || len(manifest) == 0 || len(manifest) > 64*1024 {
		return executiondomain.InputBundle{}, executiondomain.AgentExecutionBinding{}, ErrInvalidAuthoritativeAgentInput
	}

	bundle := executiondomain.InputBundle{
		ID:        bundleID,
		Version:   bundleVersion,
		MediaType: executiondomain.InputBundleManifestMediaType,
		Digest:    runtimedomain.SHA256(manifest),
		Manifest:  manifest,
		Entries: []executiondomain.InputEntry{{
			ID:                    requestEntryID,
			Version:               contentVersion,
			SemanticRole:          executiondomain.AgentExecutionRequestRole,
			ContentID:             contentID,
			MediaType:             executiondomain.AgentExecutionInputMediaType,
			Classification:        f.profile.Classification,
			RequiredGrantAudience: f.profile.RequiredGrantAudience,
			ContentDigest:         contentDigest,
			ContentLength:         int64(len(content)),
			Content:               append([]byte(nil), content...),
		}},
	}
	binding := executiondomain.AgentExecutionBinding{
		RequestEntryID:            requestEntryID,
		ClientStreamID:            clientStreamID,
		ClientMessageID:           clientMessageID,
		ClientExecutionGeneration: input.GetExecutionGeneration(),
		SIOEvent:                  sioEvent,
	}
	if err := bundle.Validate(); err != nil {
		return executiondomain.InputBundle{}, executiondomain.AgentExecutionBinding{}, err
	}
	if err := binding.Validate(bundle); err != nil {
		return executiondomain.InputBundle{}, executiondomain.AgentExecutionBinding{}, err
	}
	return bundle, binding, nil
}

func validateAuthoritativeInput(input *runtimev1.AgentExecutionInputV1) error {
	if input == nil || input.GetSchemaRevision() != agentInputSchemaRevision ||
		len(input.ProtoReflect().GetUnknown()) != 0 || !validCurrentProjectContextSnapshot(input.GetProjectContext()) ||
		(input.GetPlatformPreamble() != nil && !ValidPlatformPreambleSnapshot(input.GetPlatformPreamble())) ||
		(input.GetUnattendedGrant() != nil && !ValidUnattendedGrant(input.GetUnattendedGrant())) {
		return ErrInvalidAuthoritativeAgentInput
	}
	objectFields := [][]byte{
		input.GetLlm(), input.GetApplication(), input.GetMcpTokens(),
		input.GetMeta(), input.GetContextSettings(),
	}
	for _, field := range objectFields {
		if !validJSONKind(field, '{') {
			return ErrInvalidAuthoritativeAgentInput
		}
	}
	arrayFields := [][]byte{
		input.GetChatHistory(), input.GetTools(), input.GetInternalTools(),
		input.GetIgnoredMcpServers(), input.GetUserDeclinedMcpServers(),
		input.GetHitlDecisions(), input.GetInvokedSkills(), input.GetAppliedSkills(),
		input.GetAttachedSkills(), input.GetInputAttachments(),
		input.GetParallelTerminalErrors(),
	}
	for _, field := range arrayFields {
		if !validJSONKind(field, '[') {
			return ErrInvalidAuthoritativeAgentInput
		}
	}
	if !validAgentUserInput(input.GetUserInput()) ||
		!validOptionalJSONObject(input.GetParallelReconcile()) ||
		input.ExecutionGeneration == nil || input.GetExecutionGeneration() == "" ||
		(input.StepsLimit != nil && input.GetStepsLimit() <= 0) ||
		(input.GetHitlResume() && input.HitlAction == nil && !nonEmptyJSONArray(input.GetHitlDecisions())) ||
		!validDelegatedCredentialReferences(input.GetMcpTokenReferences()) ||
		!validSkillExecutionItems(input.GetSkillItems()) {
		return ErrInvalidAuthoritativeAgentInput
	}
	return nil
}

func validSkillExecutionItems(items []*runtimev1.SkillExecutionItemV1) bool {
	if len(items) > 64 {
		return false
	}
	for _, item := range items {
		if item == nil || len(item.ProtoReflect().GetUnknown()) != 0 ||
			strings.TrimSpace(item.GetName()) == "" ||
			len(item.GetName()) > 256 ||
			len(item.GetArgumentHint()) > 256 ||
			len(item.GetFilesManifest()) > 256 {
			return false
		}
		if trust := item.GetTrustState(); trust != "" && trust != "trusted" && trust != "untrusted" {
			return false
		}
		if manifest := item.GetManifestSha256(); manifest != "" && !validHexSHA256(manifest) {
			return false
		}
		for _, entry := range item.GetFilesManifest() {
			if entry == nil || len(entry.ProtoReflect().GetUnknown()) != 0 ||
				entry.GetPath() == "" || len(entry.GetPath()) > 256 ||
				strings.Contains(entry.GetPath(), "..") ||
				strings.HasPrefix(entry.GetPath(), "/") ||
				!validHexSHA256(entry.GetSha256()) {
				return false
			}
		}
		if len(item.GetAllowedTools()) > 128 {
			return false
		}
		for _, tool := range item.GetAllowedTools() {
			if strings.TrimSpace(tool) == "" || len(tool) > 256 || strings.ContainsAny(tool, "\x00\r\n") {
				return false
			}
		}
		if rs := item.GetRunSettings(); rs != nil {
			if len(rs.ProtoReflect().GetUnknown()) != 0 {
				return false
			}
			if rs.ModelName != nil && (strings.TrimSpace(rs.GetModelName()) == "" || len(rs.GetModelName()) > 256 || strings.ContainsAny(rs.GetModelName(), "\x00\r\n")) {
				return false
			}
			if rs.Temperature != nil && (math.IsNaN(rs.GetTemperature()) || math.IsInf(rs.GetTemperature(), 0) || rs.GetTemperature() < 0 || rs.GetTemperature() > 2.0) {
				return false
			}
			if rs.MaxTokens != nil && (rs.GetMaxTokens() == 0 || rs.GetMaxTokens() > 1_000_000) {
				return false
			}
			if rs.ReasoningEffort != nil {
				switch strings.ToLower(strings.TrimSpace(rs.GetReasoningEffort())) {
				case "", "none", "low", "medium", "high", "auto":
				default:
					return false
				}
			}
		}
	}
	return true
}

func validHexSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validDelegatedCredentialReferences bounds a wake's mcp_token_references
// (FU-250): at most the open-card cap, one per resource, each an opaque
// 32-byte base64url store reference bound to a positive toolkit, revision 1
// and an https resource. Shape only: the materializer resolves each one for
// the claim's actor.
func validDelegatedCredentialReferences(references []*runtimev1.McpTokenReferenceV1) bool {
	if len(references) > 16 {
		return false
	}
	seen := make(map[string]bool, len(references))
	for _, reference := range references {
		raw, err := base64.RawURLEncoding.DecodeString(reference.GetReference())
		resource := reference.GetResource()
		if reference == nil || err != nil || len(raw) != 32 || reference.GetRevision() != 1 ||
			!validToolkitReference(reference.GetToolkitId()) ||
			!strings.HasPrefix(resource, "https://") || len(resource) > 4096 ||
			strings.ContainsAny(resource, "\x00\r\n") || seen[resource] ||
			len(reference.ProtoReflect().GetUnknown()) != 0 {
			return false
		}
		seen[resource] = true
	}
	return true
}

func nonEmptyJSONArray(value []byte) bool {
	var decoded []json.RawMessage
	return json.Unmarshal(value, &decoded) == nil && len(decoded) > 0
}

// validJSONKind reports whether value is one valid JSON document whose top
// level is an object (prefix '{') or an array (prefix '['). A valid document
// starts, after its optional whitespace, with the byte of its kind, so the
// check needs no decode.
func validJSONKind(value []byte, prefix byte) bool {
	if prefix != '{' && prefix != '[' {
		return false
	}
	if len(value) == 0 || !json.Valid(value) {
		return false
	}
	for _, c := range value {
		switch c {
		case ' ', '\t', '\r', '\n':
			continue
		}
		return c == prefix
	}
	return false
}

func validAgentUserInput(value []byte) bool {
	if len(value) == 0 || !json.Valid(value) {
		return false
	}
	var decoded any
	if json.Unmarshal(value, &decoded) != nil {
		return false
	}
	switch decoded.(type) {
	case string, []any:
		return true
	default:
		return false
	}
}

func validOptionalJSONObject(value []byte) bool {
	if string(value) == "null" {
		return true
	}
	return validJSONKind(value, '{')
}

func agentDigestProto(digest runtimedomain.Digest) *runtimev1.DigestV1 {
	return &runtimev1.DigestV1{
		Algorithm: runtimev1.DigestAlgorithmV1_DIGEST_ALGORITHM_V1_SHA256,
		Value:     append([]byte(nil), digest[:]...),
	}
}
