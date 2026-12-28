package control

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	sandboxGrantDomain           = "elitea.sandbox.job-grant.ed25519.v1\x00"
	skillScriptSpecDigestDomain  = "elitea.sandbox.skill-script-spec.v1\x00"
	maxSkillScriptArgs           = 32
	maxSkillScriptArgBytes       = 1024
	maxSkillScriptInputArtifacts = 16
	maxSkillScriptInputTotal     = uint64(64 * 1024 * 1024)
	maxSkillScriptTimeoutSeconds = uint32(120)
)

var skillScriptPathPattern = regexp.MustCompile(`^scripts/[A-Za-z0-9_./-]+\.py$`)

// SandboxGrantIssuer snapshots the signing key and exact supervisor audiences.
// It is optional: an unconfigured server cannot issue sandbox grants.
type SandboxGrantIssuer struct {
	keyID     string
	key       ed25519.PrivateKey
	audiences map[string]struct{}
	now       func() time.Time
}

func NewSandboxGrantIssuer(keyID string, key ed25519.PrivateKey, audiences []string, now func() time.Time) (*SandboxGrantIssuer, error) {
	if !sandboxIdentity(keyID) || len(key) != ed25519.PrivateKeySize || len(audiences) == 0 || len(audiences) > 16 || now == nil {
		return nil, errors.New("sandbox grant signer configuration is invalid")
	}
	allowed := make(map[string]struct{}, len(audiences))
	for _, audience := range audiences {
		if !sandboxIdentity(audience) {
			return nil, errors.New("sandbox grant audience is invalid")
		}
		allowed[audience] = struct{}{}
	}
	return &SandboxGrantIssuer{keyID: keyID, key: append(ed25519.PrivateKey(nil), key...), audiences: allowed, now: now}, nil
}

func sandboxIdentity(value string) bool {
	return value != "" && len(value) <= 256 && !strings.ContainsAny(value, "\r\n\x00")
}

func (s *Server) AuthorizeSandboxJob(ctx context.Context, request *runtimev1.AuthorizeSandboxJobRequestV1) (*runtimev1.AuthorizeSandboxJobResponseV1, error) {
	issuer := s.config.SandboxGrants
	if issuer == nil {
		return nil, status.Error(codes.Unimplemented, "Sandbox admission is not enabled.")
	}
	if request == nil || hasUnknownFields(request.ProtoReflect()) || request.GetFence() == nil || request.GetIdentity() == nil || !sandboxIdentity(request.GetActivationId()) || len(request.GetRequestDigest()) != 32 {
		return nil, status.Error(codes.InvalidArgument, "The sandbox authorization request is malformed.")
	}
	bundle := request.GetDependencyBundleSha256()
	if len(bundle) != 0 && (len(bundle) != 32 || request.GetCancelOnly()) {
		return nil, status.Error(codes.InvalidArgument, "Bundle storage requires one SHA-256 root and cannot authorize cancellation.")
	}
	if len(bundle) != 0 && !s.config.SandboxBundles {
		return nil, status.Error(codes.Unimplemented, "Sandbox dependency storage is not enabled.")
	}
	skillScriptDigest, err := validateAndDigestSkillScriptSpec(request.GetSkillScript(), request.GetCancelOnly(), len(bundle) != 0)
	if err != nil {
		return nil, err
	}
	if _, ok := issuer.audiences[request.GetAudience()]; !ok {
		return nil, status.Error(codes.PermissionDenied, "The sandbox supervisor is not authorized.")
	}
	peer, err := s.authorizer.AuthorizeWorkload(ctx, request.GetFence().GetWorkloadSessionId(), request.GetFence().GetProducerId())
	if err != nil || !sandboxIdentity(peer) {
		return nil, s.workloadRefusalStatus(ctx, "AuthorizeSandboxJob", request.GetIdentity().GetExecutionId(), err)
	}
	fence, err := fenceDomain(request.GetIdentity(), request.GetFence(), peer)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "The execution fence is malformed.")
	}
	observed, err := s.claims.ObserveDesiredState(ctx, fence)
	desired := observed.DesiredState
	if err != nil || (desired != runtimedomain.DesiredRunning && (!request.GetCancelOnly() || desired != runtimedomain.DesiredCancelled)) {
		return nil, status.Error(codes.PermissionDenied, "The execution is no longer authorized to start sandbox work.")
	}
	command, err := s.verifier.Verify(ctx, request.GetSignedCommand())
	if errors.Is(err, ErrCommandAuthentication) {
		// The signed command did not verify; the answer below is unchanged.
		// Its fields are unauthenticated bytes, so no execution id is kept.
		s.refused(ctx, "AuthorizeSandboxJob", runtimesignal.ReasonCommandAuthentication, "")
	}
	if err != nil || command == nil || command.GetCommandId() != fence.CommandID || command.GetExecutionId() != fence.ExecutionID || command.GetGeneration() != fence.Generation || command.GetTenantId() != request.GetIdentity().GetTenantId() || command.GetResourceProjectId() != request.GetIdentity().GetResourceProjectId() {
		return nil, status.Error(codes.PermissionDenied, "The sandbox request does not match its signed execution scope.")
	}
	if command.GetCommandType() != runtimev1.WorkerCommandTypeV1_WORKER_COMMAND_TYPE_V1_AGENT_EXECUTE_APPLICATION && command.GetCommandType() != runtimev1.WorkerCommandTypeV1_WORKER_COMMAND_TYPE_V1_AGENT_EXECUTE_ADHOC {
		return nil, status.Error(codes.PermissionDenied, "The execution capability does not permit sandbox work.")
	}
	project, projectOK := objectids.Param[objectids.ProjectID](command.GetResourceProjectId())
	if !projectOK || !sandboxIdentity(command.GetTenantId()) || !sandboxIdentity(fence.ExecutionID) {
		return nil, status.Error(codes.PermissionDenied, "The sandbox execution scope is invalid.")
	}
	revision := uint32(1)
	if request.GetCancelOnly() {
		revision = 2
	}
	if len(bundle) != 0 {
		revision = 3
	}
	now := issuer.now().UTC()
	claims := &runtimev1.SandboxJobGrantClaimsV1{
		Revision: revision, CancelOnly: request.GetCancelOnly(), TenantId: command.GetTenantId(), ProjectId: project.String(), ExecutionId: fence.ExecutionID,
		ActivationId: request.GetActivationId(), RequestDigest: append([]byte(nil), request.GetRequestDigest()...),
		SubmitterWorkloadIdentity: peer, Audience: request.GetAudience(), IssuedAtUnixMillis: now.UnixMilli(),
		ExpiresAtUnixMillis: now.Add(30 * time.Second).UnixMilli(), Generation: fence.Generation,
		DependencyBundleSha256: append([]byte(nil), bundle...),
		SkillScriptSha256:      skillScriptDigest,
	}
	exact, err := proto.MarshalOptions{Deterministic: true}.Marshal(claims)
	if err != nil || len(exact) > 4096 {
		return nil, status.Error(codes.Internal, "The sandbox authorization could not be encoded.")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	input := make([]byte, len(sandboxGrantDomain)+8+len(exact))
	offset := copy(input, sandboxGrantDomain)
	binary.BigEndian.PutUint64(input[offset:offset+8], uint64(len(exact)))
	copy(input[offset+8:], exact)
	return &runtimev1.AuthorizeSandboxJobResponseV1{Grant: &runtimev1.SignedSandboxJobGrantV1{
		KeyId: issuer.keyID, ClaimsBytes: exact, Signature: ed25519.Sign(issuer.key, input),
	}}, nil
}

func validateAndDigestSkillScriptSpec(spec *runtimev1.SkillScriptSpecV1, cancelOnly, bundleContentOnly bool) ([]byte, error) {
	if spec == nil {
		return nil, nil
	}
	if cancelOnly || bundleContentOnly || hasUnknownFields(spec.ProtoReflect()) {
		return nil, status.Error(codes.InvalidArgument, "The skill script specification is incompatible with this grant type.")
	}
	if _, ok := objectids.Param[objectids.SkillVersionID](spec.GetSkillVersionId()); !ok || !isLowerHexSHA256(spec.GetManifestSha256()) ||
		!spec.GetEnvEmpty() || !spec.GetNetworkNone() {
		return nil, status.Error(codes.InvalidArgument, "The skill script specification failed air-gap or manifest invariants.")
	}
	scriptPath := spec.GetScriptPath()
	if !isValidSkillScriptPath(scriptPath) {
		return nil, status.Error(codes.InvalidArgument, "The skill script path is invalid.")
	}
	if spec.GetTimeoutSeconds() < 1 || spec.GetTimeoutSeconds() > maxSkillScriptTimeoutSeconds {
		return nil, status.Error(codes.InvalidArgument, "The skill script timeout must be between 1 and 120 seconds.")
	}
	if dep := spec.GetDependencyBundleSha256(); dep != "" && !isLowerHexSHA256(dep) {
		return nil, status.Error(codes.InvalidArgument, "The skill script dependency_bundle_sha256 is invalid.")
	}
	if stdinSHA := spec.GetStdinSha256(); stdinSHA != "" && !isLowerHexSHA256(stdinSHA) {
		return nil, status.Error(codes.InvalidArgument, "The skill script stdin_sha256 is invalid.")
	}
	if len(spec.GetArgs()) > maxSkillScriptArgs {
		return nil, status.Error(codes.InvalidArgument, "The skill script args exceed the argument count limit.")
	}
	for _, arg := range spec.GetArgs() {
		if len(arg) > maxSkillScriptArgBytes || strings.ContainsRune(arg, '\x00') {
			return nil, status.Error(codes.InvalidArgument, "A skill script argument exceeds bounds or contains NUL.")
		}
	}
	if len(spec.GetInputArtifacts()) > maxSkillScriptInputArtifacts {
		return nil, status.Error(codes.InvalidArgument, "The skill script input_artifacts exceed the count limit.")
	}
	var totalBytes uint64
	seenInputs := make(map[string]struct{}, len(spec.GetInputArtifacts()))
	for _, item := range spec.GetInputArtifacts() {
		if item == nil || hasUnknownFields(item.ProtoReflect()) ||
			!sandboxIdentity(item.GetArtifactId()) ||
			!isCleanRelPath(item.GetPath(), 256) ||
			!isLowerHexSHA256(item.GetSha256()) {
			return nil, status.Error(codes.InvalidArgument, "A skill script input artifact is malformed.")
		}
		lowerPath := strings.ToLower(item.GetPath())
		if _, dup := seenInputs[lowerPath]; dup {
			return nil, status.Error(codes.InvalidArgument, "Duplicate skill script input artifact path.")
		}
		seenInputs[lowerPath] = struct{}{}
		if item.GetSizeBytes() > maxSkillScriptInputTotal-totalBytes {
			return nil, status.Error(codes.InvalidArgument, "The skill script input_artifacts exceed the 64 MiB total limit.")
		}
		totalBytes += item.GetSizeBytes()
	}
	encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(spec)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "The skill script specification could not be serialized.")
	}
	h := sha256.New()
	_, _ = h.Write([]byte(skillScriptSpecDigestDomain))
	_, _ = h.Write(encoded)
	sum := h.Sum(nil)
	return sum, nil
}

func isLowerHexSHA256(value string) bool {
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

func isValidSkillScriptPath(path string) bool {
	if len(path) == 0 || len(path) > 256 || !skillScriptPathPattern.MatchString(path) {
		return false
	}
	return isCleanRelPath(path, 256)
}

func isCleanRelPath(path string, maxBytes int) bool {
	if len(path) == 0 || len(path) > maxBytes || strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") ||
		strings.ContainsAny(path, "\\\x00\r\n") {
		return false
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") || strings.HasSuffix(seg, ".") {
			return false
		}
	}
	return true
}
