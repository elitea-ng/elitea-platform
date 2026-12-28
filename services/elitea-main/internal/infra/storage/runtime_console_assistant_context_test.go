package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type fakeConsoleGrants struct {
	hidden     bool
	credential string
	err        error
	calls      int
}

func (f *fakeConsoleGrants) IssueConsoleAssistantGrant(context.Context, objectids.ProjectID, string, objectids.UserID) (string, bool, error) {
	f.calls++
	return f.credential, f.hidden, f.err
}

func consoleGrantService(issuer ConsoleAssistantGrantIssuer) *EliteaClientTokenService {
	return (&EliteaClientTokenService{}).WithConsoleAssistantGrants(issuer)
}

func TestTheConsoleAssistantGrantIsServedOnlyForTheHiddenProjectToAWorkerThatAcceptsIt(t *testing.T) {
	ctx := context.Background()
	claim, authorization := ContentClaim{ExecutionID: "exec-1"}, RuntimeContextAuthorization{ActorID: objectids.UserIDFromTestNumber(5).String()}
	cases := []struct {
		name    string
		issuer  *fakeConsoleGrants
		accept  bool
		want    string
		wantErr error
	}{
		{"another project's run has no field", &fakeConsoleGrants{hidden: false}, true, "", nil},
		{"another project's run has none, accepted or not", &fakeConsoleGrants{hidden: false}, false, "", nil},
		{"the hidden project's run has the field", &fakeConsoleGrants{hidden: true, credential: "eag1.x"}, true, "eag1.x", nil},
		{"a worker that does not carry the grant is refused", &fakeConsoleGrants{hidden: true, credential: "eag1.x"}, false, "", ErrContentUnauthorized},
		{"a turn with no open panel is refused", &fakeConsoleGrants{hidden: true, err: ErrConsoleAssistantNotIssued}, true, "", ErrContentUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var value EliteaClientTokenContext
			err := consoleGrantService(tc.issuer).resolveConsoleAssistant(
				ctx, claim, authorization, RuntimeContextAccept{ConsoleAssistantGrant: tc.accept}, &value)
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
				t.Fatalf("error %v, want %v", err, tc.wantErr)
			}
			if value.ConsoleAssistantGrant != tc.want {
				t.Fatalf("field %q, want %q", value.ConsoleAssistantGrant, tc.want)
			}
		})
	}
	// A database that cannot answer fails the redemption without naming a cause.
	err := consoleGrantService(&fakeConsoleGrants{hidden: true, err: errors.New("down")}).resolveConsoleAssistant(
		ctx, claim, authorization, RuntimeContextAccept{ConsoleAssistantGrant: true}, &EliteaClientTokenContext{})
	if err == nil || errors.Is(err, ErrContentUnauthorized) {
		t.Fatalf("an unreadable database gave %v", err)
	}
}

func TestWithoutAnIssuerNoGrantIsServed(t *testing.T) {
	var value EliteaClientTokenContext
	if err := (&EliteaClientTokenService{}).resolveConsoleAssistant(
		context.Background(), ContentClaim{}, RuntimeContextAuthorization{}, RuntimeContextAccept{}, &value); err != nil || value.ConsoleAssistantGrant != "" {
		t.Fatalf("served %q with %v", value.ConsoleAssistantGrant, err)
	}
}
