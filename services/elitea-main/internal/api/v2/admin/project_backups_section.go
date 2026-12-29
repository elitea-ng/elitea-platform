package admin

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// projectBackupsSection is the Configuration section of project backups
// (issue 3920): two switches, both off until an administrator turns them on.
func projectBackupsSection() map[string]any {
	const section = platformconfig.SectionProjectBackups
	return map[string]any{
		"id":     section,
		"access": platformConfigAccess(adminaccess.AreaPlatform),
		"title":  "Project backups",
		"description": "What a project backup may hold besides the definitions. Both switches are off by default. " +
			"Turning one on needs a reason and a recent sign-in, and raises a security signal.",
		"order": 18,
		"icon":  "archive",
		"fields": []map[string]any{
			{
				"key":         platformconfig.KeyBackupSecrets,
				"type":        "boolean",
				"title":       "Project backups may contain passwords and keys",
				"description": "Off: a backup and a restore never carry a password or a key.",
				"section":     section,
				"default":     false,
			},
			{
				"key":         platformconfig.KeyBackupOthersChats,
				"type":        "boolean",
				"title":       "Project backups may contain the chats of other members",
				"description": "Off: a backup holds only the shared chats and the private chats of the person who makes it.",
				"section":     section,
				"default":     false,
			},
		},
	}
}

func readProjectBackupsPriorTx(ctx context.Context, tx pgx.Tx, section string) (platformconfig.Values, error) {
	if section != platformconfig.SectionProjectBackups {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('centry.platform_config:project_backups'))`); err != nil {
		return nil, err
	}
	return platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return tx.Query(ctx, sql, args...)
	}, section)
}

func recordProjectBackupsTx(ctx context.Context, tx pgx.Tx, section string, prior platformconfig.Values, values map[string]any, author string) error {
	if section != platformconfig.SectionProjectBackups {
		return nil
	}
	return signalconfig.RecordProjectBackupsConfigChangeTx(ctx, tx, prior, values, markdownImagesPrincipal(ctx, author))
}

// errProjectBackupsReasonRequired refuses a save that turns a switch on and
// carries no reason code.
var errProjectBackupsReasonRequired = errors.New("a save that widens project backups needs a reason_code")

// requireProjectBackupsReason is the handler half of the reason check
// (adminaccess.ReasonInHandler).
func requireProjectBackupsReason(ctx context.Context, section string, prior platformconfig.Values, values map[string]any) error {
	if section != platformconfig.SectionProjectBackups {
		return nil
	}
	outcome := adminaccess.ProjectBackupsAction(len(platformconfig.ProjectBackupWidened(prior, values)) > 0)
	if outcome != adminaccess.OutcomeNarrow && audit.ReasonCodeFromContext(ctx) == "" {
		return errProjectBackupsReasonRequired
	}
	return nil
}
