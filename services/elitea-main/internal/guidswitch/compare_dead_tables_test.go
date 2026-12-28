package guidswitch_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
)

// A database the legacy runtime built has no tenant social_pins and
// social_feedbacks (Main keeps pins and feedback in centry), so the comparison
// with a fresh install must not call them missing. Any other missing tenant
// table is still reported.
func TestTheTenantTablesMainNeverUsesMayBeMissingFromAnUpgradedDatabase(t *testing.T) {
	fresh := guidswitch.Signature{
		"table p_*.social_pins":                  "r",
		"column p_*.social_pins.created_at":      "timestamp without time zone",
		"constraint p_*.social_pins.pins_pkey":   "p columns=id",
		"index p_*.social_feedbacks.fb_pkey":     "unique columns=id",
		"column p_*.social_feedbacks.comment":    "text",
		"column p_*.social_likes.entity_id":      "integer",
		"column p_*.social_pinsx.created_at":     "text",
		"column p_*.social_feedbacksx.entity_id": "text",
	}
	converted := guidswitch.Signature{}
	differences, err := guidswitch.Compare(converted, fresh, []byte(`[]`))
	require.NoError(t, err)
	require.Len(t, differences, 3, "%v", differences)
	for _, d := range differences {
		require.Regexp(t, `social_(likes|pinsx|feedbacksx)`, d)
	}
}
