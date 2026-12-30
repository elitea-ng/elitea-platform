package guidswitch

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTiedFindsAColumnThatACheckComparesWithOthers(t *testing.T) {
	for definition, want := range map[string]bool{
		"CHECK ((((resumed_at IS NULL) AND (who IS NULL)) OR ((resumed_at IS NOT NULL) AND (who IS NOT NULL))))": true,
		"CHECK (((handled_at IS NULL) = (who IS NULL)))":                                                         true,
		"CHECK ((((who IS NULL) = (approved_at IS NULL)) AND ((who IS NULL) OR (who > 0))))":                     true,
		"CHECK (((state = 'done'::text) = ((who IS NOT NULL) AND (decided_at IS NOT NULL))))":                    true,
		"CHECK (((who IS NULL) OR (who > 0)))":                                                                   false,
		"CHECK (((who IS NULL) OR (who <> requested_by)))":                                                       false,
		"CHECK (((handled_who IS NOT NULL) OR (kind = 'note'::text)))":                                           false,
	} {
		require.Equal(t, want, tied(definition, "who"), definition)
	}
}
