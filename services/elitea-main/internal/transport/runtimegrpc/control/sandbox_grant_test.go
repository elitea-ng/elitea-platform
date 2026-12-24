package control

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"testing"
	"time"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type sandboxVerifierStub struct {
	command *runtimev1.WorkerCommandV1
	err     error
}

func (v sandboxVerifierStub) Verify(context.Context, *runtimev1.SignedWorkerCommandEnvelopeV1) (*runtimev1.WorkerCommandV1, error) {
	return v.command, v.err
}

func TestSandboxGrantBindsVerifiedScopePeerAudienceAndRequest(t *testing.T) {
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	now := time.Unix(1000, 0)
	issuer, err := NewSandboxGrantIssuer("key-1", key, []string{"sandbox-prod"}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"valid", "bundle", "bundle-disabled", "bundle-cancel", "bundle-length", "bundle-stopped", "cancel-running", "cancel-stopped", "cancel-stale", "scope", "audience", "stale-fence", "cancelled", "signature", "capability", "disabled"} {
		t.Run(name, func(t *testing.T) {
			calls := []string{}
			lease := validLease()
			command := &runtimev1.WorkerCommandV1{CommandId: lease.Fence.CommandID, ExecutionId: lease.Fence.ExecutionID, Generation: lease.Fence.Generation, TenantId: "tenant", ResourceProjectId: "00000000-0000-0000-0000-000000000002", CommandType: runtimev1.WorkerCommandTypeV1_WORKER_COMMAND_TYPE_V1_AGENT_EXECUTE_APPLICATION}
			identity := identityForFence(lease.Fence)
			identity.TenantId = "tenant"
			identity.ResourceProjectId = "00000000-0000-0000-0000-000000000002"
			request := &runtimev1.AuthorizeSandboxJobRequestV1{Identity: identity, Fence: fenceProto(lease.Fence), ActivationId: "node/activation-1", RequestDigest: bytes.Repeat([]byte{3}, 32), Audience: "sandbox-prod"}
			verifier := sandboxVerifierStub{command: command}
			config := testControlServerConfig()
			config.SandboxGrants = issuer
			config.SandboxBundles = true
			expected := codes.PermissionDenied
			if name == "bundle" || name == "bundle-disabled" || name == "bundle-cancel" || name == "bundle-length" || name == "bundle-stopped" {
				request.DependencyBundleSha256 = bytes.Repeat([]byte{9}, 32)
			}
			switch name {
			case "bundle-disabled":
				config.SandboxBundles = false
				expected = codes.Unimplemented
			case "bundle-cancel":
				request.CancelOnly = true
				expected = codes.InvalidArgument
			case "bundle-length":
				request.DependencyBundleSha256 = []byte{9}
				expected = codes.InvalidArgument
			case "bundle-stopped":
				lease.DesiredState = "CANCELLED"
			case "cancel-running":
				request.CancelOnly = true
			case "cancel-stopped":
				request.CancelOnly = true
				lease.DesiredState = "CANCELLED"
			case "cancel-stale":
				request.CancelOnly = true
				request.Fence.LeaseEpoch++
			case "scope":
				request.Identity.TenantId = "other"
			case "audience":
				request.Audience = "other"
			case "stale-fence":
				request.Fence.LeaseEpoch++
			case "cancelled":
				lease.DesiredState = "CANCELLED"
			case "signature":
				verifier.err = ErrCommandAuthentication
			case "capability":
				command.CommandType = runtimev1.WorkerCommandTypeV1_WORKER_COMMAND_TYPE_V1_TOOLKIT_CALL_TOOL
			case "disabled":
				config.SandboxGrants = nil
				expected = codes.Unimplemented
			}
			server, err := NewServer(config, workloadAuthorizerStub{calls: &calls}, verifier, claimControllerStub{calls: &calls, lease: lease}, inputResolverStub{calls: &calls, manifest: validManifest()}, &settlementControllerStub{calls: &calls})
			if err != nil {
				t.Fatal(err)
			}
			response, err := server.AuthorizeSandboxJob(context.Background(), request)
			if name != "valid" && name != "bundle" && name != "cancel-running" && name != "cancel-stopped" {
				if status.Code(err) != expected {
					t.Fatalf("got %v; expected %v", err, expected)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			grant := response.GetGrant()
			if grant == nil {
				t.Fatal("missing grant")
			}
			input := append([]byte(sandboxGrantDomain), make([]byte, 8)...)
			binary.BigEndian.PutUint64(input[len(sandboxGrantDomain):], uint64(len(grant.ClaimsBytes)))
			input = append(input, grant.ClaimsBytes...)
			if !ed25519.Verify(key.Public().(ed25519.PublicKey), input, grant.Signature) {
				t.Fatal("invalid signature")
			}
			claims := &runtimev1.SandboxJobGrantClaimsV1{}
			if err := proto.Unmarshal(grant.ClaimsBytes, claims); err != nil {
				t.Fatal(err)
			}
			revision := uint32(1)
			if request.CancelOnly {
				revision = 2
			}
			if name == "bundle" {
				revision = 3
			}
			if claims.CancelOnly != request.CancelOnly || claims.Revision != revision || !bytes.Equal(claims.DependencyBundleSha256, request.DependencyBundleSha256) {
				t.Fatal("incorrect grant purpose")
			}
			if claims.TenantId != "tenant" || claims.ProjectId != "00000000-0000-0000-0000-000000000002" || claims.SubmitterWorkloadIdentity != lease.Fence.WorkloadIdentity || claims.Audience != "sandbox-prod" || claims.ExpiresAtUnixMillis-claims.IssuedAtUnixMillis != 30000 || !bytes.Equal(claims.RequestDigest, request.RequestDigest) {
				t.Fatal("incorrect grant bindings")
			}
		})
	}
}

func TestSandboxGrantSkillScriptSpecBindingAndAirGapValidation(t *testing.T) {
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	now := time.Unix(1000, 0)
	issuer, err := NewSandboxGrantIssuer("key-1", key, []string{"sandbox-prod"}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	validSpec := func() *runtimev1.SkillScriptSpecV1 {
		return &runtimev1.SkillScriptSpecV1{
			SkillVersionId: "00000000-0000-0000-0000-000000000042",
			ManifestSha256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			ScriptPath:     "scripts/run_report.py",
			Args:           []string{"--format", "csv"},
			EnvEmpty:       true,
			NetworkNone:    true,
			TimeoutSeconds: 45,
			InputArtifacts: []*runtimev1.SkillScriptInputArtifactV1{
				{ArtifactId: "att-1", Path: "input.csv", Sha256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", SizeBytes: 512},
			},
		}
	}

	type testCase struct {
		name   string
		mutate func(*runtimev1.AuthorizeSandboxJobRequestV1)
		want   codes.Code
	}
	cases := []testCase{
		{name: "valid", mutate: func(*runtimev1.AuthorizeSandboxJobRequestV1) {}, want: codes.OK},
		{name: "not_airgapped_network", mutate: func(r *runtimev1.AuthorizeSandboxJobRequestV1) { r.SkillScript.NetworkNone = false }, want: codes.InvalidArgument},
		{name: "not_empty_env", mutate: func(r *runtimev1.AuthorizeSandboxJobRequestV1) { r.SkillScript.EnvEmpty = false }, want: codes.InvalidArgument},
		{name: "bad_script_dir", mutate: func(r *runtimev1.AuthorizeSandboxJobRequestV1) { r.SkillScript.ScriptPath = "references/hack.py" }, want: codes.InvalidArgument},
		{name: "script_traversal", mutate: func(r *runtimev1.AuthorizeSandboxJobRequestV1) { r.SkillScript.ScriptPath = "scripts/../hack.py" }, want: codes.InvalidArgument},
		{name: "hidden_script", mutate: func(r *runtimev1.AuthorizeSandboxJobRequestV1) { r.SkillScript.ScriptPath = "scripts/.hidden.py" }, want: codes.InvalidArgument},
		{name: "trailing_dot_dir", mutate: func(r *runtimev1.AuthorizeSandboxJobRequestV1) { r.SkillScript.ScriptPath = "scripts/dir./hack.py" }, want: codes.InvalidArgument},
		{name: "timeout_zero", mutate: func(r *runtimev1.AuthorizeSandboxJobRequestV1) { r.SkillScript.TimeoutSeconds = 0 }, want: codes.InvalidArgument},
		{name: "timeout_over_max", mutate: func(r *runtimev1.AuthorizeSandboxJobRequestV1) { r.SkillScript.TimeoutSeconds = 121 }, want: codes.InvalidArgument},
		{name: "dup_input_case", mutate: func(r *runtimev1.AuthorizeSandboxJobRequestV1) {
			r.SkillScript.InputArtifacts = append(r.SkillScript.InputArtifacts, &runtimev1.SkillScriptInputArtifactV1{
				ArtifactId: "att-2", Path: "INPUT.csv", Sha256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", SizeBytes: 16,
			})
		}, want: codes.InvalidArgument},
		{name: "too_many_args", mutate: func(r *runtimev1.AuthorizeSandboxJobRequestV1) { r.SkillScript.Args = make([]string, 33) }, want: codes.InvalidArgument},
		{name: "cancel_only_rejected", mutate: func(r *runtimev1.AuthorizeSandboxJobRequestV1) { r.CancelOnly = true }, want: codes.InvalidArgument},
		{name: "bundle_mixed_rejected", mutate: func(r *runtimev1.AuthorizeSandboxJobRequestV1) {
			r.DependencyBundleSha256 = bytes.Repeat([]byte{9}, 32)
		}, want: codes.InvalidArgument},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := []string{}
			lease := validLease()
			command := &runtimev1.WorkerCommandV1{
				CommandId:         lease.Fence.CommandID,
				ExecutionId:       lease.Fence.ExecutionID,
				Generation:        lease.Fence.Generation,
				TenantId:          "tenant",
				ResourceProjectId: "00000000-0000-0000-0000-000000000002",
				CommandType:       runtimev1.WorkerCommandTypeV1_WORKER_COMMAND_TYPE_V1_AGENT_EXECUTE_APPLICATION,
			}
			identity := identityForFence(lease.Fence)
			identity.TenantId = "tenant"
			identity.ResourceProjectId = "00000000-0000-0000-0000-000000000002"
			req := &runtimev1.AuthorizeSandboxJobRequestV1{
				Identity:      identity,
				Fence:         fenceProto(lease.Fence),
				ActivationId:  "node/skill-1",
				RequestDigest: bytes.Repeat([]byte{4}, 32),
				Audience:      "sandbox-prod",
				SkillScript:   validSpec(),
			}
			tc.mutate(req)
			cfg := testControlServerConfig()
			cfg.SandboxGrants = issuer
			cfg.SandboxBundles = true
			srv, err := NewServer(cfg, workloadAuthorizerStub{calls: &calls}, sandboxVerifierStub{command: command}, claimControllerStub{calls: &calls, lease: lease}, inputResolverStub{calls: &calls, manifest: validManifest()}, &settlementControllerStub{calls: &calls})
			if err != nil {
				t.Fatal(err)
			}
			resp, err := srv.AuthorizeSandboxJob(context.Background(), req)
			if tc.want != codes.OK {
				if status.Code(err) != tc.want {
					t.Fatalf("%s: got %v, want %v", tc.name, status.Code(err), tc.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			claims := &runtimev1.SandboxJobGrantClaimsV1{}
			if err := proto.Unmarshal(resp.GetGrant().GetClaimsBytes(), claims); err != nil {
				t.Fatal(err)
			}
			expectedDigest, err := validateAndDigestSkillScriptSpec(req.SkillScript, req.CancelOnly, len(req.DependencyBundleSha256) > 0)
			if err != nil {
				t.Fatal(err)
			}
			if claims.Revision != 1 || !bytes.Equal(claims.SkillScriptSha256, expectedDigest) {
				t.Fatalf("grant claims mismatch: rev=%d len=%d", claims.Revision, len(claims.SkillScriptSha256))
			}
		})
	}
}
