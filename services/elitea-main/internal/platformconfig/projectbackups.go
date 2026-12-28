package platformconfig

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// SectionProjectBackups is the policy of project backups (issue 3920). Both
// keys are off by default: a backup that holds passwords and keys, or the
// private chats of other members, is an export of what the platform keeps
// closed, so an administrator must choose it.
const SectionProjectBackups = "project_backups"

// KeyBackupSecrets allows a backup, and a restore, to carry the passwords and
// keys of a project. The archive is always encrypted with a passphrase.
const KeyBackupSecrets = "allow_secrets"

// KeyBackupOthersChats allows a backup to carry the private chats of members
// other than the person who makes the backup.
const KeyBackupOthersChats = "allow_chats_of_others"

// ProjectBackupPolicy is the setting as read.
type ProjectBackupPolicy struct {
	Secrets     bool
	OthersChats bool
}

// ProjectBackupPolicyFromValues reads the setting. A value that is not true is
// off, so a hand-written row never widens the policy.
func ProjectBackupPolicyFromValues(values Values) ProjectBackupPolicy {
	return ProjectBackupPolicy{
		Secrets:     values.Bool(KeyBackupSecrets, false),
		OthersChats: values.Bool(KeyBackupOthersChats, false),
	}
}

// LoadProjectBackupPolicy reads the setting. A database without the table
// never saved it: both off, no error. Any other read error answers both off
// and the error, so a database fault never widens the policy.
func LoadProjectBackupPolicy(ctx context.Context, pool *pgxpool.Pool) (ProjectBackupPolicy, error) {
	if pool == nil {
		return ProjectBackupPolicy{}, nil
	}
	values, err := Load(ctx, pool, SectionProjectBackups)
	if UndefinedTable(err) {
		return ProjectBackupPolicy{}, nil
	}
	if err != nil {
		return ProjectBackupPolicy{}, err
	}
	return ProjectBackupPolicyFromValues(values), nil
}

// ProjectBackupWidened lists the keys that a save turns on from off.
func ProjectBackupWidened(prior Values, saved map[string]any) []string {
	var keys []string
	for _, key := range []string{KeyBackupSecrets, KeyBackupOthersChats} {
		after := Values(saved).Bool(key, prior.Bool(key, false))
		if after && !prior.Bool(key, false) {
			keys = append(keys, key)
		}
	}
	return keys
}
