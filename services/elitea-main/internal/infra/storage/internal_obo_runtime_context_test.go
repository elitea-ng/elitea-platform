package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type oboTestAuthorizer struct {
	auth RuntimeContextAuthorization
}

func (a oboTestAuthorizer) AuthorizeRuntimeContext(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
	return a.auth, nil
}

type oboTestIssuer struct{}

func (oboTestIssuer) MintActorToken(context.Context, objectids.UserID) (string, error) {
	return "pat_user_41", nil
}

type oboTestValidator struct{}

func (oboTestValidator) ValidateToken(context.Context, string) (auth.User, error) {
	return auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041", TokenID: "00000000-0000-0000-0000-000000000009", AuthType: "token"}, nil
}

type oboTestSecretsHeader struct{}

func (oboTestSecretsHeader) ResolveProjectSecretsHeaderValue(context.Context, objectids.ProjectID) (string, error) {
	return "", nil
}

type recordingOBOIssuer struct {
	calls     int
	lastActor objectids.UserID
	lastProj  objectids.ProjectID
	lastExec  string
	lastGen   uint64
	lastLease time.Time
}

func (r *recordingOBOIssuer) MintForClaim(_ context.Context, actorUserID objectids.UserID, projectID objectids.ProjectID, executionID string, generation uint64, leaseExp time.Time) (string, error) {
	r.calls++
	r.lastActor = actorUserID
	r.lastProj = projectID
	r.lastExec = executionID
	r.lastGen = generation
	r.lastLease = leaseExp
	return fmt.Sprintf("eio1.u%s.p%s.%s.%d", actorUserID, projectID, executionID, generation), nil
}

func TestResolveAcceptingMintsInternalOBORunTokenOnlyWhenAccepted(t *testing.T) {
	lease := time.Now().UTC().Add(5 * time.Minute)
	service, err := NewEliteaClientTokenService(
		oboTestAuthorizer{auth: RuntimeContextAuthorization{
			ResourceProjectID: objectids.ProjectIDFromTestNumber(7),
			ActorID:           "00000000-0000-0000-0000-000000000041",
			Initiator:         runtimeContextInitiatorUser,
			LeaseExpiresAt:    lease,
		}},
		oboTestIssuer{},
		oboTestValidator{},
		oboTestSecretsHeader{},
	)
	if err != nil {
		t.Fatal(err)
	}
	issuer := &recordingOBOIssuer{}
	service.WithInternalOBO(issuer)

	claim := ContentClaim{
		ClaimID:     "claim-1",
		ExecutionID: "exec-1",
		Generation:  3,
		FenceToken:  []byte("1"),
	}

	// Rolling older workers that omit "internal-run-token" do NOT receive the field.
	withoutOBO, err := service.ResolveAccepting(context.Background(), claim, RuntimeContextAccept{})
	if err != nil {
		t.Fatal(err)
	}
	if withoutOBO.InternalRunToken != "" || issuer.calls != 0 {
		t.Fatalf("expected empty internal_run_token and 0 mint calls when unaccepted, got %q calls=%d", withoutOBO.InternalRunToken, issuer.calls)
	}

	// Workers requesting "internal-run-token" receive a bound eio1. token tied to the active claim.
	withOBO, err := service.ResolveAccepting(context.Background(), claim, RuntimeContextAccept{InternalRunToken: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(withOBO.InternalRunToken, "eio1.") || issuer.calls != 1 {
		t.Fatalf("expected eio1. internal_run_token and 1 call, got %q calls=%d", withOBO.InternalRunToken, issuer.calls)
	}
	if issuer.lastActor != objectids.UserIDFromTestNumber(41) || issuer.lastProj != objectids.ProjectIDFromTestNumber(7) || issuer.lastExec != "exec-1" || issuer.lastGen != 3 || !issuer.lastLease.Equal(lease) {
		t.Fatalf("unexpected bound OBO mint args: actor=%s proj=%s exec=%q gen=%d lease=%v",
			issuer.lastActor, issuer.lastProj, issuer.lastExec, issuer.lastGen, issuer.lastLease)
	}
}
