package repos

// A deleted person and the project backups (issue 3920). The jobs and the
// archives name the person who made them; the attempts name the person who tried
// a passphrase. The account delete calls EraseProjectBackupPeople in its own
// transaction, so a failure rolls the delete back: the attempts of the people go,
// and the jobs and archives they made read as made by nobody. The files of an
// archive are not rewritten: an archive lives at most 7 days and an administrator
// can delete it at once.

import (
	"context"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// nobodyUUID is the person that an erased row names.
const nobodyUUID = "00000000-0000-0000-0000-000000000000"

// EraseProjectBackupPeople erases the people from the project backup rows.
func EraseProjectBackupPeople(ctx context.Context, tx NotificationEraseExecer, userIDs []objectids.UserID) (int64, error) {
	if len(userIDs) == 0 {
		return 0, nil
	}
	var total int64
	for _, statement := range []string{
		`DELETE FROM centry.project_backup_attempts WHERE person = ANY($1::uuid[])`,
		`UPDATE centry.project_backup_jobs SET created_by = '` + nobodyUUID + `' WHERE created_by = ANY($1::uuid[])`,
		`UPDATE centry.project_backup_archives SET created_by = '` + nobodyUUID + `' WHERE created_by = ANY($1::uuid[])`,
	} {
		tag, err := tx.Exec(ctx, statement, objectids.PGs(userIDs))
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
	}
	return total, nil
}
