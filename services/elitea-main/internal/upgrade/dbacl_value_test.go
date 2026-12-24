package upgrade

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// A list-quoted value is put into the statement as it is. A record that a hand or
// a fault damaged must not be able to add a statement.
func TestAListSettingThatCouldAddAStatementIsNotReplayed(t *testing.T) {
	for _, bad := range []string{`search_path=public; DROP DATABASE x`, `search_path=a -- b`, `search_path=a\b`} {
		rec := aclRecord{ConnLimit: -1, Settings: []settingEntry{{Config: []string{bad}}}}
		err := replay(context.Background(), nil, "d", rec)
		require.ErrorContains(t, err, "holds a character that is not replayed", bad)
	}
}

func TestAListSettingOfNamesPassesTheCheck(t *testing.T) {
	for _, ok := range []string{`public`, `"$user", public`, `"my schema", public`} {
		require.True(t, listValue.MatchString(ok), ok)
	}
}
