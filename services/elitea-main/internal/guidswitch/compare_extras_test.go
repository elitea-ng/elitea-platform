package guidswitch_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
)

// What an operator added beside the tables of the product must not stop an
// upgrade; what is missing, or takes part in each write, must.
func TestOnlyExtrasThatNoWriteMeetsAreHarmless(t *testing.T) {
	fresh := guidswitch.Signature{
		"table centry.audit_events":         "r",
		"index centry.audit_events.by_time": "unique=false columns=timestamp",
	}
	converted := guidswitch.Signature{
		"table centry.audit_events":              "r",
		"index centry.audit_events.by_model":     "unique=false columns=model_name",
		"index centry.audit_events.only_one":     "unique=true columns=model_name",
		"column centry.audit_events.note":        "text notnull=true default=",
		"constraint centry.audit_events.c_note":  "c columns=note",
		"trigger centry.audit_events.t_note":     "enabled=O",
		"table reports.usage":                    "v",
		"column reports.usage.project":           "view column",
		"index reports.usage_copy.usage_copy_pk": "unique=true columns=project",
		"function reports.refresh()":             "",
	}
	differences, err := guidswitch.Compare(converted, fresh, []byte(`[]`))
	require.NoError(t, err)
	blocking, harmless := guidswitch.SplitHarmless(differences, converted, fresh)
	require.Equal(t, []string{
		"column centry.audit_events.note: only in the converted database",
		"constraint centry.audit_events.c_note: only in the converted database",
		"index centry.audit_events.by_time: missing in the converted database",
		"index centry.audit_events.only_one: only in the converted database",
		"trigger centry.audit_events.t_note: only in the converted database",
	}, blocking)
	require.Equal(t, []string{
		"column reports.usage.project: only in the converted database",
		"function reports.refresh(): only in the converted database",
		"index centry.audit_events.by_model: only in the converted database",
		"index reports.usage_copy.usage_copy_pk: only in the converted database",
		"table reports.usage: only in the converted database",
	}, harmless)
}
