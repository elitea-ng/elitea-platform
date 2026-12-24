package db_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A participant's entity_meta.id is a user's number or an agent's GUID.
// PostgreSQL may evaluate a cast before the test of entity_name beside it, so a
// comparison that casts the id to a number can fail on the row of an agent.
// Compare the text: entity_meta ->> 'id' = $1::bigint::text.
var participantIDCastCompared = regexp.MustCompile(`entity_meta\s*->>\s*'id'\)\s*::\s*(bigint|integer|int)\s*(=|<>|IN\b)`)

func TestNoQueryComparesAParticipantIDAsANumber(t *testing.T) {
	files := 0
	for _, root := range []string{"queries", filepath.Join("..", "infra"), filepath.Join("..", "api"), filepath.Join("..", "agentmonitoring")} {
		require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || strings.HasSuffix(path, "_test.go") ||
				!strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, ".sql") {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files++
			for _, line := range strings.Split(string(raw), "\n") {
				if text := strings.TrimSpace(line); strings.HasPrefix(text, "//") || strings.HasPrefix(text, "--") {
					continue
				}
				if participantIDCastCompared.MatchString(line) {
					t.Errorf("%s: %s", path, strings.TrimSpace(line))
				}
			}
			return nil
		}))
	}
	require.Greater(t, files, 100)
}
