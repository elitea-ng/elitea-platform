package pipelinetriggers

import (
	"errors"
	"math"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// The spend limit of a grant may be lowered by the owner and never lifted: a
// value above the platform maximum, "no limit" under a cap, and a value that
// is not a number are all refused (ADR-0069 decision 14, story 4589).
func TestGrantSpendLimit(t *testing.T) {
	number := func(v float64) *float64 { return &v }
	cases := []struct {
		name      string
		requested *float64
		platform  float64
		want      float64
		refused   bool
	}{
		{"absent takes the platform maximum", nil, 12.5, 12.5, false},
		{"absent with no cap stays no limit", nil, 0, 0, false},
		{"lower than the maximum is kept", number(3), 12.5, 3, false},
		{"equal to the maximum is kept", number(12.5), 12.5, 12.5, false},
		{"above the maximum is refused", number(12.51), 12.5, 0, true},
		{"no limit under a cap is refused", number(0), 12.5, 0, true},
		{"negative is refused", number(-1), 0, 0, true},
		{"not a number is refused", number(math.NaN()), 0, 0, true},
		{"infinite is refused", number(math.Inf(1)), 0, 0, true},
		{"any amount is kept when the platform sets no cap", number(40), 0, 40, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := grantSpendLimit(c.requested, c.platform)
			if c.refused {
				if !errors.Is(err, repos.ErrWebhookGrantInvalid) {
					t.Fatalf("err = %v, want a refusal", err)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("got %v, %v; want %v", got, err, c.want)
			}
		})
	}
}
