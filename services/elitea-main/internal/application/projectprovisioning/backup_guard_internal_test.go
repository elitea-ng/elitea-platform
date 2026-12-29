package projectprovisioning

import (
	"strings"
	"testing"
)

// The delete waits for a backup or restore job of the project, and for a
// restore that writes into it. Removing either side of the OR, or a state,
// makes this test fail.
func TestDeleteGuardCountsBothSidesOfAJobAndBothActiveStates(t *testing.T) {
	for _, part := range []string{"project_guid = $1 OR target_project_guid = $1", "'queued'", "'running'", "to_regclass('centry.project_backup_jobs')"} {
		if !strings.Contains(backupJobActiveSQL, part) {
			t.Errorf("backupJobActiveSQL lacks %q:\n%s", part, backupJobActiveSQL)
		}
	}
}
