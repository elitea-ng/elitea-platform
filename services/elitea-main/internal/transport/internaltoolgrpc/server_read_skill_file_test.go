package internaltoolgrpc_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	v2skills "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth/grpcauthtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/internaltoolgrpc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type skillFileFixture struct {
	contentType string
	isText      bool
	body        []byte
}

type fakeVerifiedSkillReader struct {
	manifestSHA string
	files       map[string]skillFileFixture
}

func (f *fakeVerifiedSkillReader) GetVersionFileVerified(
	_ context.Context,
	projectID, skillID, versionID, path, expectedManifestSHA256 string,
	offsetBytes uint64,
	maxBytes uint32,
	allowBinary bool,
) (v2skills.VerifiedSkillFileSlice, error) {
	if projectID != "00000000-0000-0000-0000-000000000007" || skillID != "00000000-0000-0000-0000-000000000001" || versionID != "00000000-0000-0000-0000-000000000001" {
		return v2skills.VerifiedSkillFileSlice{}, apierr.NotFound("skill version not found")
	}
	if expectedManifestSHA256 == "" || expectedManifestSHA256 != f.manifestSHA {
		return v2skills.VerifiedSkillFileSlice{}, &apierr.APIError{
			Status:  http.StatusConflict,
			Code:    "manifest_drift",
			Message: "manifest_sha256 mismatch",
		}
	}
	file, ok := f.files[path]
	if !ok {
		return v2skills.VerifiedSkillFileSlice{}, apierr.NotFound("file not found")
	}
	if !file.isText && !allowBinary {
		return v2skills.VerifiedSkillFileSlice{}, &apierr.APIError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "non_text_file",
			Message: "file is binary",
		}
	}
	sum := sha256.Sum256(file.body)
	start := int(offsetBytes)
	if start > len(file.body) {
		start = len(file.body)
	}
	limit := int(maxBytes)
	if limit <= 0 || limit > v2skills.MaxSkillFileSliceTextBytes {
		limit = v2skills.MaxSkillFileSliceTextBytes
	}
	end := start + limit
	if end > len(file.body) {
		end = len(file.body)
	}
	return v2skills.VerifiedSkillFileSlice{
		Entry: v2skills.SkillFileEntry{
			Path:        path,
			Size:        int64(len(file.body)),
			ContentType: file.contentType,
			IsText:      file.isText,
			SHA256:      hex.EncodeToString(sum[:]),
		},
		ManifestSHA256: f.manifestSHA,
		Content:        file.body[start:end],
		OffsetBytes:    offsetBytes,
		EOF:            end >= len(file.body),
		Truncated:      end < len(file.body),
	}, nil
}

type skillPermResolver struct{}

func (skillPermResolver) ResolvePermissions(_ context.Context, user auth.User, _ string, projectID string) (auth.PermissionResolution, error) {
	if projectID == "00000000-0000-0000-0000-000000000007" && user.UserID == "00000000-0000-0000-0000-000000000011" {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{"models.applications.skills.details"}}, nil
	}
	return auth.PermissionResolution{}, nil
}

type skillPrincipalValidator struct{}

func (skillPrincipalValidator) ValidatePrincipal(_ context.Context, user auth.User) (auth.User, error) {
	if user.ID == "" {
		return auth.User{}, errors.New("unauthenticated")
	}
	return user, nil
}

type skillRunTokenValidator struct{}

func (skillRunTokenValidator) ValidateRunToken(_ context.Context, token, audience string) (auth.User, runtoken.Binding, error) {
	if audience != runtoken.AudienceArtifacts || token != "elmrt_skill_p7" {
		return auth.User{}, runtoken.Binding{}, errors.New("invalid run token")
	}
	return auth.User{ID: "00000000-0000-0000-0000-000000000011", UserID: "00000000-0000-0000-0000-000000000011"}, runtoken.Binding{ProjectID: objectids.ProjectIDFromTestNumber(7), ExecutionID: "exec-7"}, nil
}

func startWithSkillHandler(t *testing.T, pki *grpcauthtest.PKI, skillHandler http.Handler) string {
	t.Helper()
	service, err := internaltoolgrpc.NewServer(newFake().handler(), nil)
	if err != nil {
		t.Fatal(err)
	}
	service.WithSkillFileHandler(skillHandler)
	clients, err := grpcauth.NewAllowlist([]string{"dns:" + workerName})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server, err := runtimegrpc.NewPlatformServer(runtimegrpc.PlatformServerConfig{
		Address: listener.Addr().String(),
		TLS:     pki.ServerTLS(t),
		Policy:  runtimegrpc.DefaultPlatformGRPCPolicy(),
	}, service.PlatformService(clients))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
	return listener.Addr().String()
}

func TestReadSkillFileEndToEndThroughInternalSkillRoute(t *testing.T) {
	manifest := strings.Repeat("a", 64)
	guideBytes := []byte("# Multi Artifact Guide\nStep 1: generate\n")
	binaryBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x01}

	reader := &fakeVerifiedSkillReader{
		manifestSHA: manifest,
		files: map[string]skillFileFixture{
			"references/guide.md":        {contentType: "text/markdown", isText: true, body: guideBytes},
			"scripts/generate.py":        {contentType: "text/x-python", isText: true, body: []byte("print('ok')\n")},
			"assets/template-banner.png": {contentType: "image/png", isText: false, body: binaryBytes},
		},
	}

	authCfg := apimw.AuthConfig{
		PrincipalValidator: skillPrincipalValidator{},
		FormSessions:       authtest.FormSessions{},
		Validator:          authtest.Tokens{},
	}
	skillRoute, err := v2skills.NewInternalSkillFileReadRoute(reader, authCfg, skillRunTokenValidator{}, skillPermResolver{})
	if err != nil {
		t.Fatalf("NewInternalSkillFileReadRoute: %v", err)
	}

	pki := grpcauthtest.NewPKI(t)
	addr := startWithSkillHandler(t, pki, skillRoute)
	tools := client(t, addr, pki.ClientTLS(t, workerName))

	t.Run("reads text slice with query params preserved", func(t *testing.T) {
		resp, err := tools.ReadSkillFile(bearer(context.Background(), "elmrt_skill_p7"), &runtimev1.ReadSkillFileRequestV1{
			ProjectId:      "00000000-0000-0000-0000-000000000007",
			SkillId:        "00000000-0000-0000-0000-000000000001",
			SkillVersionId: "00000000-0000-0000-0000-000000000001",
			ManifestSha256: manifest,
			Path:           "references/guide.md",
			OffsetBytes:    2,
			MaxBytes:       14,
		})
		if err != nil {
			t.Fatalf("ReadSkillFile: %v", err)
		}
		if got, want := string(resp.GetContent()), string(guideBytes[2:16]); got != want {
			t.Fatalf("content mismatch: got %q, want %q", got, want)
		}
		if resp.GetManifestSha256() != manifest || !resp.GetTruncated() || resp.GetEof() {
			t.Fatalf("unexpected slice metadata: %+v", resp)
		}
	})

	t.Run("reads binary file only when allow_binary is true", func(t *testing.T) {
		resp, err := tools.ReadSkillFile(bearer(context.Background(), "elmrt_skill_p7"), &runtimev1.ReadSkillFileRequestV1{
			ProjectId:      "00000000-0000-0000-0000-000000000007",
			SkillId:        "00000000-0000-0000-0000-000000000001",
			SkillVersionId: "00000000-0000-0000-0000-000000000001",
			ManifestSha256: manifest,
			Path:           "assets/template-banner.png",
			AllowBinary:    true,
		})
		if err != nil {
			t.Fatalf("ReadSkillFile binary: %v", err)
		}
		if !bytes.Equal(resp.GetContent(), binaryBytes) {
			t.Fatalf("binary bytes mismatch")
		}
	})

	t.Run("manifest drift propagates 409 refusal", func(t *testing.T) {
		var trailer metadata.MD
		_, err := tools.ReadSkillFile(bearer(context.Background(), "elmrt_skill_p7"), &runtimev1.ReadSkillFileRequestV1{
			ProjectId:      "00000000-0000-0000-0000-000000000007",
			SkillId:        "00000000-0000-0000-0000-000000000001",
			SkillVersionId: "00000000-0000-0000-0000-000000000001",
			ManifestSha256: strings.Repeat("b", 64),
			Path:           "references/guide.md",
		}, grpc.Trailer(&trailer))
		if err == nil {
			t.Fatal("expected manifest drift error")
		}
		vals := trailer.Get(internaltoolgrpc.RefusalTrailer)
		refusal := &runtimev1.InternalToolRefusalV1{}
		if len(vals) != 1 || proto.Unmarshal([]byte(vals[0]), refusal) != nil || refusal.GetHttpStatus() != http.StatusConflict {
			t.Fatalf("expected 409 refusal trailer, got %v (err=%v)", vals, err)
		}
	})

	t.Run("rejects traversal and query/fragment smuggling", func(t *testing.T) {
		for _, badPath := range []string{"references/guide.md?foo=1", "references/guide.md#frag", "../references/guide.md", "references/%2e%2e/x"} {
			_, err := tools.ReadSkillFile(bearer(context.Background(), "elmrt_skill_p7"), &runtimev1.ReadSkillFileRequestV1{
				ProjectId:      "00000000-0000-0000-0000-000000000007",
				SkillId:        "00000000-0000-0000-0000-000000000001",
				SkillVersionId: "00000000-0000-0000-0000-000000000001",
				ManifestSha256: manifest,
				Path:           badPath,
			})
			if status.Code(err) != codes.InvalidArgument {
				t.Errorf("badPath %q: got %v, want InvalidArgument", badPath, err)
			}
		}
	})
}
