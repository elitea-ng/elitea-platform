package internaltoolgrpc_test

// The admin assistant's two RPCs (ADR-0064 section 4): the run's bearer names
// the person, the grant credential travels in its own metadata key, and a
// refusal of the executor is a PermissionDenied status with the refusal
// trailer. Through the real platform listener over mutual TLS.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/assistantguard"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth/grpcauthtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/internaltoolgrpc"
)

const (
	adminGrant  = "eag1.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	adminBearer = "eio1.run-of-person-9"
)

// fakeAdminTools records what it was asked and answers a fixed result, or the
// refusal it is given.
type fakeAdminTools struct {
	credential string
	person     objectids.UserID
	name       string
	arguments  string
	calls      int
	refuse     error
	refusals   []string
}

func (f *fakeAdminTools) RecordRefusal(_ context.Context, person objectids.UserID, tool string, code string) {
	f.refusals = append(f.refusals, person.String()+" "+tool+" "+code)
}

func (f *fakeAdminTools) ListAdminTools(_ context.Context, credential string, person objectids.UserID) (json.RawMessage, error) {
	f.calls++
	f.credential, f.person = credential, person
	return json.RawMessage(`{"tools":[{"name":"whoami"}]}`), f.refuse
}

func (f *fakeAdminTools) CallAdminTool(
	_ context.Context, credential string, person objectids.UserID, name string, arguments json.RawMessage,
) (json.RawMessage, error) {
	f.calls++
	f.credential, f.person, f.name, f.arguments = credential, person, name, string(arguments)
	return json.RawMessage(`{"isError":false}`), f.refuse
}

type refusedAs struct{ code string }

func (r refusedAs) Error() string       { return "refused " + r.code }
func (r refusedAs) RefusalCode() string { return r.code }

// fakeRuns answers the person of the one bearer it knows.
type fakeRuns struct{ err error }

func (f fakeRuns) ValidateRunActorGRPC(_ context.Context, token string) (objectids.UserID, error) {
	if f.err != nil {
		return objectids.UserID{}, f.err
	}
	if token != adminBearer {
		return objectids.UserID{}, errors.New("unknown run")
	}
	return objectids.UserIDFromTestNumber(9), nil
}

func adminTurn(ctx context.Context, pairs ...string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, pairs...)
}

func startAdminTools(t *testing.T, tools internaltoolgrpc.AdminToolExecutor, runs internaltoolgrpc.RunActorValidator) (runtimev1.InternalToolServiceClient, *grpcauthtest.PKI) {
	t.Helper()
	pki := grpcauthtest.NewPKI(t)
	address := startConfigured(t, pki, newFake().handler(), func(s *internaltoolgrpc.Server) {
		if tools != nil {
			s.WithAdminTools(tools, runs)
		}
	})
	return client(t, address, pki.ClientTLS(t, workerName)), pki
}

func TestAnAdminToolCallRunsForThePersonOfTheRunWithTheGrantOfTheTurn(t *testing.T) {
	fake := &fakeAdminTools{}
	tools, _ := startAdminTools(t, fake, fakeRuns{})
	ctx := adminTurn(context.Background(), "authorization", "Bearer "+adminBearer, assistantguard.MetadataKey, adminGrant)

	listed, err := tools.ListAdminTools(ctx, &runtimev1.AdminToolListRequestV1{})
	if err != nil || string(listed.GetResultJson()) != `{"tools":[{"name":"whoami"}]}` {
		t.Fatalf("ListAdminTools = %v, %v", listed, err)
	}
	if fake.credential != adminGrant || fake.person != objectids.UserIDFromTestNumber(9) {
		t.Fatalf("the executor was asked for %q, %v", fake.credential, fake.person)
	}
	called, err := tools.CallAdminTool(ctx, &runtimev1.AdminToolCallRequestV1{Name: "read_users", ArgumentsJson: []byte(`{"view":"accounts"}`)})
	if err != nil || string(called.GetResultJson()) != `{"isError":false}` {
		t.Fatalf("CallAdminTool = %v, %v", called, err)
	}
	if fake.name != "read_users" || fake.arguments != `{"view":"accounts"}` {
		t.Fatalf("the executor ran %q with %q", fake.name, fake.arguments)
	}
}

func TestAnAdminToolCallWithoutBothCredentialsIsRefusedBeforeTheExecutor(t *testing.T) {
	for name, md := range map[string][]string{
		"no grant":                {"authorization", "Bearer " + adminBearer},
		"no run":                  {assistantguard.MetadataKey, adminGrant},
		"a grant that is not":     {"authorization", "Bearer " + adminBearer, assistantguard.MetadataKey, "eio1.nope"},
		"two grants":              {"authorization", "Bearer " + adminBearer, assistantguard.MetadataKey, adminGrant, assistantguard.MetadataKey, adminGrant},
		"a run of nobody known":   {"authorization", "Bearer eio1.someone-else", assistantguard.MetadataKey, adminGrant},
		"a run token, not an OBO": {"authorization", "Bearer elmrt_run", assistantguard.MetadataKey, adminGrant},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeAdminTools{}
			tools, _ := startAdminTools(t, fake, fakeRuns{})
			_, err := tools.CallAdminTool(adminTurn(context.Background(), md...), &runtimev1.AdminToolCallRequestV1{Name: "whoami"})
			if code := status.Code(err); code != codes.Unauthenticated && code != codes.PermissionDenied {
				t.Fatalf("status %v (%v), want Unauthenticated or PermissionDenied", code, err)
			}
			if fake.calls != 0 {
				t.Fatalf("the executor ran %d times", fake.calls)
			}
		})
	}
}

func TestAnExecutorRefusalIsAPermissionDeniedWithItsCodeInTheTrailer(t *testing.T) {
	fake := &fakeAdminTools{refuse: refusedAs{code: "admin_assistant.elevation_active"}}
	tools, _ := startAdminTools(t, fake, fakeRuns{})
	ctx := adminTurn(context.Background(), "authorization", "Bearer "+adminBearer, assistantguard.MetadataKey, adminGrant)
	var trailer metadata.MD
	_, err := tools.CallAdminTool(ctx, &runtimev1.AdminToolCallRequestV1{Name: "whoami"}, grpc.Trailer(&trailer))
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("status %v (%v), want PermissionDenied", status.Code(err), err)
	}
	values := trailer.Get(internaltoolgrpc.RefusalTrailer)
	refusal := &runtimev1.InternalToolRefusalV1{}
	if len(values) != 1 || proto.Unmarshal([]byte(values[0]), refusal) != nil || refusal.GetHttpStatus() != 403 ||
		string(refusal.GetBody()) != `{"code":"admin_assistant.elevation_active"}` {
		t.Fatalf("refusal trailer %v", values)
	}
}

func TestAnExecutorFailureIsUnavailableAndNamesNothing(t *testing.T) {
	fake := &fakeAdminTools{refuse: errors.New("password=hunter2 in the sql")}
	tools, _ := startAdminTools(t, fake, fakeRuns{})
	ctx := adminTurn(context.Background(), "authorization", "Bearer "+adminBearer, assistantguard.MetadataKey, adminGrant)
	_, err := tools.ListAdminTools(ctx, &runtimev1.AdminToolListRequestV1{})
	if status.Code(err) != codes.Unavailable || status.Convert(err).Message() == "" ||
		strings.Contains(status.Convert(err).Message(), "hunter2") {
		t.Fatalf("status %v: %q", status.Code(err), status.Convert(err).Message())
	}
}

func TestWithoutAnExecutorTheTwoRPCsRefuseEveryCall(t *testing.T) {
	tools, _ := startAdminTools(t, nil, nil)
	ctx := adminTurn(context.Background(), "authorization", "Bearer "+adminBearer, assistantguard.MetadataKey, adminGrant)
	if _, err := tools.ListAdminTools(ctx, &runtimev1.AdminToolListRequestV1{}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("ListAdminTools = %v", err)
	}
	if _, err := tools.CallAdminTool(ctx, &runtimev1.AdminToolCallRequestV1{Name: "whoami"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("CallAdminTool = %v", err)
	}
}

func TestAnAdminToolCallWithABadNameOrArgumentsIsInvalid(t *testing.T) {
	fake := &fakeAdminTools{}
	tools, _ := startAdminTools(t, fake, fakeRuns{})
	ctx := adminTurn(context.Background(), "authorization", "Bearer "+adminBearer, assistantguard.MetadataKey, adminGrant)
	for name, request := range map[string]*runtimev1.AdminToolCallRequestV1{
		"no name":   {},
		"bad json":  {Name: "whoami", ArgumentsJson: []byte(`{`)},
		"long name": {Name: string(make([]byte, 300))},
	} {
		if _, err := tools.CallAdminTool(ctx, request); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	if fake.calls != 0 {
		t.Fatalf("the executor ran %d times", fake.calls)
	}
}

func TestARunVerifierThatCannotAnswerIsUnavailable(t *testing.T) {
	fake := &fakeAdminTools{}
	tools, _ := startAdminTools(t, fake, fakeRuns{err: auth.ErrCredentialValidationUnavailable})
	ctx := adminTurn(context.Background(), "authorization", "Bearer "+adminBearer, assistantguard.MetadataKey, adminGrant)
	if _, err := tools.ListAdminTools(ctx, &runtimev1.AdminToolListRequestV1{}); status.Code(err) != codes.Unavailable {
		t.Fatalf("ListAdminTools = %v", err)
	}
	if fake.calls != 0 {
		t.Fatalf("the executor ran %d times", fake.calls)
	}
}

// A call whose grant is absent or not shaped like one is refused after the run's
// bearer named the person, and leaves its row; a call whose bearer names no one
// has no person to name and leaves none here.
func TestARefusalOfTheTransportLeavesARowForThePersonOfTheRun(t *testing.T) {
	person := objectids.UserIDFromTestNumber(9).String()
	for name, test := range map[string]struct {
		md   []string
		want []string
	}{
		"no grant":            {[]string{"authorization", "Bearer " + adminBearer}, []string{person + " read_users admin_assistant.grant_invalid"}},
		"a grant that is not": {[]string{"authorization", "Bearer " + adminBearer, assistantguard.MetadataKey, "eio1.nope"}, []string{person + " read_users admin_assistant.grant_invalid"}},
		"two grants": {[]string{"authorization", "Bearer " + adminBearer, assistantguard.MetadataKey, adminGrant, assistantguard.MetadataKey, adminGrant},
			[]string{person + " read_users admin_assistant.grant_invalid"}},
		"a run of nobody known": {[]string{"authorization", "Bearer eio1.someone-else", assistantguard.MetadataKey, adminGrant}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeAdminTools{}
			tools, _ := startAdminTools(t, fake, fakeRuns{})
			if _, err := tools.CallAdminTool(adminTurn(context.Background(), test.md...), &runtimev1.AdminToolCallRequestV1{Name: "read_users"}); err == nil {
				t.Fatal("the call was admitted")
			}
			if strings.Join(fake.refusals, "|") != strings.Join(test.want, "|") {
				t.Fatalf("rows = %q, want %q", fake.refusals, test.want)
			}
			for _, row := range fake.refusals {
				if strings.Contains(row, "eag1.") {
					t.Fatalf("a row names the credential: %q", row)
				}
			}
		})
	}
	// The listing names `tools/list`.
	fake := &fakeAdminTools{}
	tools, _ := startAdminTools(t, fake, fakeRuns{})
	if _, err := tools.ListAdminTools(adminTurn(context.Background(), "authorization", "Bearer "+adminBearer), &runtimev1.AdminToolListRequestV1{}); err == nil {
		t.Fatal("the listing was admitted")
	}
	if want := []string{person + " tools/list admin_assistant.grant_invalid"}; strings.Join(fake.refusals, "|") != strings.Join(want, "|") {
		t.Fatalf("rows = %q, want %q", fake.refusals, want)
	}
}
