package repos

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func TestRetentionShortenedIsTheSignalChangeKind(t *testing.T) {
	if changeRetentionShortened != securitysignal.ChangeRetentionShortened {
		t.Fatalf("%q, want securitysignal.ChangeRetentionShortened %q", changeRetentionShortened, securitysignal.ChangeRetentionShortened)
	}
}

func TestRetentionShortened(t *testing.T) {
	d := func(n int) *int { return &n }
	for _, c := range []struct {
		before, after *int
		want          bool
	}{
		{d(400), d(200), true}, {nil, d(400), true}, {d(200), d(400), false}, {d(200), nil, false}, {nil, nil, false}, {d(30), d(30), false},
	} {
		if got := retentionShortened(c.before, c.after); got != c.want {
			t.Errorf("%v -> %v: %v, want %v", c.before, c.after, got, c.want)
		}
	}
}

func TestCredentialGovernanceUsesTheCatalogChangeKind(t *testing.T) {
	if changeCredentialGovernanceWeakened != securitysignal.ChangeCredentialGovernanceWeakened {
		t.Fatalf("%q, want securitysignal.ChangeCredentialGovernanceWeakened %q",
			changeCredentialGovernanceWeakened, securitysignal.ChangeCredentialGovernanceWeakened)
	}
}
