package migrate

import (
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCanonicalRowReadsReleasedAndCurrentAndNothingElse(t *testing.T) {
	current := [32]byte{1, 2, 3}
	manifest := []Migration{
		{Scope: ScopeTenant, Version: 151, Name: "current_name", Checksum: current},
		{Scope: ScopeTenant, Version: 152, Name: "later", Checksum: [32]byte{9}},
	}
	canon := CanonicalRow(manifest)
	released, err := hex.DecodeString(releasedTexts[ScopeTenant][151].checksum)
	require.NoError(t, err)

	name, sum, ok := canon(151, "released_name", released)
	require.True(t, ok, "the released text of a rewritten migration is the same migration")
	require.Equal(t, "current_name", name)
	require.Equal(t, current[:], sum)

	_, _, ok = canon(151, "current_name", current[:])
	require.True(t, ok, "the current text")
	_, _, ok = canon(151, "current_name", []byte("another text of that version 000"))
	require.False(t, ok, "a checksum that is neither is drift")
	_, _, ok = canon(152, "later", released)
	require.False(t, ok, "the released checksum of another version is drift")
	_, _, ok = canon(999, "unknown", current[:])
	require.False(t, ok, "a version this binary does not have is drift")
	_, _, ok = canon(152, "other name", []byte{9})
	require.False(t, ok)
}
