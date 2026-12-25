package internaltoolgrpc_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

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
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/projectskills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth/grpcauthtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/internaltoolgrpc"
)

// searchPermResolver grants the skills list to the one person of the fake run
// token, in the one project.
type searchPermResolver struct{ permission string }

func (r searchPermResolver) ResolvePermissions(_ context.Context, user auth.User, _ string, projectID string) (auth.PermissionResolution, error) {
	if projectID == "00000000-0000-0000-0000-000000000007" && user.UserID == "00000000-0000-0000-0000-000000000011" {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{r.permission}}, nil
	}
	return auth.PermissionResolution{}, nil
}

// fakeSkillSearcher records what it was asked and answers a fixed result.
type fakeSkillSearcher struct {
	project objectids.ProjectID
	person  objectids.UserID
	query   string
	calls   int
}

func (f *fakeSkillSearcher) SearchActorVisibleProjectSkills(_ context.Context, project objectids.ProjectID, person objectids.UserID, query string) (projectskills.SearchResult, error) {
	f.project, f.person, f.query = project, person, query
	f.calls++
	return projectskills.SearchResult{
		Hits: []projectskills.SearchHit{{
			SkillID: objectids.SkillIDFromTestNumber(3), VersionID: objectids.SkillVersionIDFromTestNumber(4),
			Name: "deploy-helper", Description: "Ships a release", ArgumentHint: "[env]",
		}},
		Total: 70, Capped: true,
	}, nil
}

// #3656: SearchSkills runs the internal search route as the run token's
// person, with the skills list permission, and answers its entries and counts.
func TestSearchSkillsThroughTheInternalSkillRoute(t *testing.T) {
	searcher := &fakeSkillSearcher{}
	pki := grpcauthtest.NewPKI(t)
	authCfg := apimw.AuthConfig{PrincipalValidator: skillPrincipalValidator{}, FormSessions: authtest.FormSessions{}, Validator: authtest.Tokens{}}
	route, err := v2skills.NewInternalSkillFileReadRoute(&fakeVerifiedSkillReader{}, authCfg, skillRunTokenValidator{},
		searchPermResolver{permission: "models.applications.skills.list"}, v2skills.WithInternalSkillSearch(searcher))
	if err != nil {
		t.Fatal(err)
	}
	tools := client(t, startWithSkillHandler(t, pki, route), pki.ClientTLS(t, workerName))

	resp, err := tools.SearchSkills(bearer(context.Background(), "elmrt_skill_p7"), &runtimev1.SearchSkillsRequestV1{
		ProjectId: "00000000-0000-0000-0000-000000000007", Query: "  ship a release ",
	})
	if err != nil {
		t.Fatalf("SearchSkills: %v", err)
	}
	if searcher.calls != 1 || searcher.project != objectids.ProjectIDFromTestNumber(7) ||
		searcher.person != objectids.UserIDFromTestNumber(11) || searcher.query != "ship a release" {
		t.Fatalf("the route asked %+v", searcher)
	}
	if len(resp.GetSkills()) != 1 || resp.GetTotalMatching() != 70 || !resp.GetCapped() {
		t.Fatalf("answer = %+v", resp)
	}
	entry := resp.GetSkills()[0]
	if entry.GetSkillId() != objectids.SkillIDFromTestNumber(3).String() ||
		entry.GetSkillVersionId() != objectids.SkillVersionIDFromTestNumber(4).String() ||
		entry.GetName() != "deploy-helper" || entry.GetDescription() != "Ships a release" || entry.GetArgumentHint() != "[env]" {
		t.Fatalf("entry = %+v", entry)
	}

	t.Run("a query past the bound is refused", func(t *testing.T) {
		_, err := tools.SearchSkills(bearer(context.Background(), "elmrt_skill_p7"), &runtimev1.SearchSkillsRequestV1{
			ProjectId: "00000000-0000-0000-0000-000000000007", Query: strings.Repeat("a", projectskills.SearchMaxQueryBytes+1),
		})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("err = %v, want InvalidArgument", err)
		}
	})
	t.Run("a project that is not a GUID is refused", func(t *testing.T) {
		_, err := tools.SearchSkills(bearer(context.Background(), "elmrt_skill_p7"), &runtimev1.SearchSkillsRequestV1{ProjectId: "7"})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("err = %v, want InvalidArgument", err)
		}
	})
	t.Run("another project's run token is refused", func(t *testing.T) {
		var trailer metadata.MD
		_, err := tools.SearchSkills(bearer(context.Background(), "elmrt_skill_p7"), &runtimev1.SearchSkillsRequestV1{
			ProjectId: "00000000-0000-0000-0000-000000000008",
		}, grpc.Trailer(&trailer))
		if err == nil {
			t.Fatal("a token of project 7 searched project 8")
		}
		vals := trailer.Get(internaltoolgrpc.RefusalTrailer)
		refusal := &runtimev1.InternalToolRefusalV1{}
		if len(vals) != 1 || proto.Unmarshal([]byte(vals[0]), refusal) != nil ||
			(refusal.GetHttpStatus() != http.StatusForbidden && refusal.GetHttpStatus() != http.StatusUnauthorized) {
			t.Fatalf("refusal = %v (err=%v)", vals, err)
		}
	})
}

func TestSearchSkillsWithoutTheListPermissionIsRefused(t *testing.T) {
	searcher := &fakeSkillSearcher{}
	pki := grpcauthtest.NewPKI(t)
	authCfg := apimw.AuthConfig{PrincipalValidator: skillPrincipalValidator{}, FormSessions: authtest.FormSessions{}, Validator: authtest.Tokens{}}
	route, err := v2skills.NewInternalSkillFileReadRoute(&fakeVerifiedSkillReader{}, authCfg, skillRunTokenValidator{},
		searchPermResolver{permission: "models.applications.skills.details"}, v2skills.WithInternalSkillSearch(searcher))
	if err != nil {
		t.Fatal(err)
	}
	tools := client(t, startWithSkillHandler(t, pki, route), pki.ClientTLS(t, workerName))
	_, err = tools.SearchSkills(bearer(context.Background(), "elmrt_skill_p7"), &runtimev1.SearchSkillsRequestV1{
		ProjectId: "00000000-0000-0000-0000-000000000007",
	})
	if err == nil || searcher.calls != 0 {
		t.Fatalf("err = %v, searches = %d; a person without the list permission searched", err, searcher.calls)
	}
}
