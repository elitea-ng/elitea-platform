package githubmint

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialbroker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
)

type fakeMint struct {
	token string
	err   error
}

func (f fakeMint) MintReadToken(context.Context, string, string, string, string) (string, time.Time, error) {
	return f.token, time.Unix(100, 0), f.err
}

func (fakeMint) RevokeReadToken(context.Context, string, string) {}

func TestMintErrorsMapToTheBrokersTwoAnswers(t *testing.T) {
	if token, _, err := New(fakeMint{token: "t"}).MintReadToken(context.Background(), "b", "a", "k", "o/r"); err != nil || token != "t" {
		t.Fatalf("token %q err %v", token, err)
	}
	if _, _, err := New(fakeMint{err: githubci.ErrTransient}).MintReadToken(context.Background(), "b", "a", "k", "o/r"); !errors.Is(err, credentialbroker.ErrGitHubMintUnavailable) {
		t.Fatalf("a transient mint = %v, want unavailable", err)
	}
	for _, failure := range []error{githubci.ErrEgressRefused, githubci.ErrInvalid} {
		_, _, err := New(fakeMint{err: failure}).MintReadToken(context.Background(), "b", "a", "k", "o/r")
		if err == nil || errors.Is(err, credentialbroker.ErrGitHubMintUnavailable) {
			t.Fatalf("%v = %v, want a refusal", failure, err)
		}
	}
}
