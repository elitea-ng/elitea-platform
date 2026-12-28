package guidswitch

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

// mediaURLPattern finds a stored URL that names a project by its number: the
// project of a stored file of the agent media, or of an object or a bucket of
// the artifacts. Group 1 is the path up to the project, group 2 the number, and
// group 3 what ends it (a slash, a query, the end of a JSON string, the end of
// the text). The server asks for these addresses by the GUID after the switch, so
// a stored address with a number leads to nothing (ADR-0068).
var mediaURLPattern = regexp.MustCompile(`(/api/v2/(?:agent_media|artifacts/objects|artifacts/buckets)/)([0-9]+)(/|\?|"|\\|$)`)

// mediaURLFilter is the same shape for PostgreSQL. It picks the rows to read, so
// a table is not read in full.
const mediaURLFilter = `/api/v2/(agent_media|artifacts/(objects|buckets))/[0-9]+(/|\?|"|\\|$)`

// rewriteMediaURLs puts the GUID of the project into every stored URL of text
// that names a project by its number. resolve answers the GUID of a project
// number, and false for a project that no longer exists: such a URL stays as it
// is, and it is counted, because no object under it can be found any more.
func rewriteMediaURLs(text string, resolve func(number string) (string, bool, error)) (out string, rewritten, kept int, err error) {
	var failure error
	out = mediaURLPattern.ReplaceAllStringFunc(text, func(match string) string {
		parts := mediaURLPattern.FindStringSubmatch(match)
		guid, ok, lookupErr := resolve(parts[2])
		if lookupErr != nil {
			failure = errors.Join(failure, lookupErr)
			return match
		}
		if !ok {
			kept++
			return match
		}
		rewritten++
		return parts[1] + guid + parts[3]
	})
	return out, rewritten, kept, failure
}

// mediaColumn is one column that can hold such a URL. schema is empty for a
// column of a project schema.
type mediaColumn struct{ schema, table, column string }

// mediaTenantColumns are the columns of a project schema. A URL is kept in the
// pack and the icon of an agent or a skill, in the icon of the project, in the
// settings that a chat keeps of its participants, in a toolkit, and in a chat
// message (its text, its attachments and the items that carry them).
var mediaTenantColumns = []mediaColumn{
	{"", "application_versions", "avatar_pack"},
	{"", "application_versions", "meta"},
	{"", "applications", "meta"},
	{"", "applications", "icon"},
	{"", "skill_versions", "meta"},
	{"", "skills", "meta"},
	{"", "elitea_tools", "settings"},
	{"", "elitea_tools", "meta"},
	{"", "configuration", "data"},
	{"", "chat_participant_mapping", "entity_settings"},
	{"", "chat_participants", "meta"},
	{"", "chat_participants", "entity_meta"},
	{"", "chat_message_group", "meta"},
	{"", "chat_message_items", "meta"},
	{"", "chat_message_trace_step", "attrs"},
	{"", "chat_messages_text", "content"},
	{"", "chat_messages_attachment", "content"},
}

// mediaSharedColumns are the columns outside the projects: the snapshots of the
// lifecycle, the listings of the Marketplace, the settings of the platform
// (branding) and the avatar of a person.
var mediaSharedColumns = []mediaColumn{
	{"elitea_lifecycle", "version_revisions", "snapshot"},
	{"elitea_marketplace", "listing_versions", "definition"},
	{"elitea_marketplace", "listings", "icon"},
	{"centry", "platform_config", "value"},
	{"centry", "social_users", "avatar"},
}

// What the step does not touch, and why:
//
//   - centry.audit_events, elitea_identity.security_audit_events and the other
//     chained audit tables hold evidence under a hash. A URL in them keeps the
//     number it had when it was written (decision 6 of the ADR for evidence).
//   - elitea_lifecycle.application_releases.definition is rewritten by the step
//     "digests" (rewriteReleaseDefinitions), because the row is guarded and its
//     digest is computed there from the version this step has already changed.
//   - The digest of a listing version covers its definition. This step runs
//     before marketplace_digests, which computes the digest again for every
//     version whose old digest was valid (readDigestVersions names the versions
//     that hold such a URL as well).

// mediaURLsStep is the step "media-urls". It runs after the schemas have their new
// names and before the digests are computed again, so every digest is taken over
// the content that stays.
type mediaURLsStep struct{}

func (mediaURLsStep) Name() string { return "media-urls" }

func (mediaURLsStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	rows, err := env.Pool.Query(ctx, `SELECT guid::text FROM elitea_switch.guid_map WHERE kind = 'project' AND project_id = old_id ORDER BY old_id`)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the map: %w", err)
	}
	guids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	units := []Unit{{Key: "shared", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		return rewriteMediaColumns(ctx, tx, mediaSharedColumns, "")
	}}}
	for _, guid := range guids {
		name, err := tenantschema.GUIDName(guid)
		if err != nil {
			return nil, err
		}
		units = append(units, Unit{Key: "project:" + guid, Group: groupProject, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return rewriteMediaColumns(ctx, tx, mediaTenantColumns, name)
		}})
	}
	return units, nil
}

// mediaProjectGUID answers the GUID of the project that the old number names.
func mediaProjectGUID(ctx context.Context, tx pgx.Tx, cache map[string]string) func(string) (string, bool, error) {
	return func(number string) (string, bool, error) {
		if guid, ok := cache[number]; ok {
			return guid, guid != "", nil
		}
		var guid string
		err := tx.QueryRow(ctx, `SELECT guid::text FROM elitea_switch.guid_map WHERE kind = 'project' AND project_id = old_id AND old_id::text = $1`, number).Scan(&guid)
		if errors.Is(err, pgx.ErrNoRows) {
			cache[number] = ""
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		cache[number] = guid
		return guid, true, nil
	}
}

func rewriteMediaColumns(ctx context.Context, tx pgx.Tx, columns []mediaColumn, tenant string) (map[string]any, error) {
	detail := map[string]any{"rewritten": 0, "kept (project gone)": 0}
	resolve := mediaProjectGUID(ctx, tx, map[string]string{})
	var rewrittenTotal, keptTotal int
	for _, c := range columns {
		schema := c.schema
		if schema == "" {
			schema = tenant
		}
		rewritten, kept, err := rewriteMediaColumn(ctx, tx, schema, c.table, c.column, resolve)
		if err != nil {
			return nil, fmt.Errorf("rewrite the stored URLs of %s.%s.%s: %w", schema, c.table, c.column, err)
		}
		rewrittenTotal += rewritten
		keptTotal += kept
		if rewritten+kept > 0 {
			detail[c.table+"."+c.column] = fmt.Sprintf("%d rewritten, %d kept", rewritten, kept)
		}
	}
	detail["rewritten"], detail["kept (project gone)"] = rewrittenTotal, keptTotal
	return detail, nil
}

// rewriteMediaColumn rewrites the URLs of one column, row by row, and reports
// how many it rewrote and how many it left because the project is gone. A table
// or a column that this database does not have is skipped. A second run finds no
// URL with a number and changes nothing.
func rewriteMediaColumn(ctx context.Context, tx pgx.Tx, schema, table, column string, resolve func(string) (string, bool, error)) (rewritten, kept int, err error) {
	var dataType string
	err = tx.QueryRow(ctx, `SELECT data_type FROM information_schema.columns WHERE table_schema = $1 AND table_name = $2 AND column_name = $3`, schema, table, column).Scan(&dataType)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	cast := ""
	switch dataType {
	case "jsonb", "json":
		cast = "::" + dataType
	case "text", "character varying":
	default:
		return 0, 0, nil
	}
	qualified := pgx.Identifier{schema, table}.Sanitize()
	quoted := pgx.Identifier{column}.Sanitize()
	type row struct{ table, ctid, text string }
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT tableoid::text, ctid::text, %[1]s::text FROM %[2]s WHERE %[1]s::text ~ $1 FOR UPDATE`, quoted, qualified), mediaURLFilter)
	if err != nil {
		return 0, 0, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var v row
		err := r.Scan(&v.table, &v.ctid, &v.text)
		return v, err
	})
	if err != nil {
		return 0, 0, err
	}
	if len(list) == 0 {
		return 0, 0, nil
	}
	if err := pauseChatSync(ctx, tx, qualified); err != nil {
		return 0, 0, err
	}
	defer func() {
		if resumeErr := resumeChatSync(ctx, tx, qualified); err == nil {
			err = resumeErr
		}
	}()
	for _, r := range list {
		next, did, left, err := rewriteMediaURLs(r.text, resolve)
		if err != nil {
			return rewritten, kept, err
		}
		kept += left
		if did == 0 {
			continue
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s = $3%s WHERE tableoid = $1::text::oid AND ctid = $2::text::tid`, qualified, quoted, cast), r.table, r.ctid, next); err != nil {
			return rewritten, kept, err
		}
		rewritten += did
	}
	return rewritten, kept, nil
}

// pauseChatSync turns off the sync triggers of a chat table while it is
// rewritten, as convertTable does: a rewrite of a URL is not a change that a
// client has to read again.
func pauseChatSync(ctx context.Context, tx pgx.Tx, qualified string) error {
	return alterChatSync(ctx, tx, qualified, "DISABLE", "O")
}

func resumeChatSync(ctx context.Context, tx pgx.Tx, qualified string) error {
	return alterChatSync(ctx, tx, qualified, "ENABLE", "D")
}

func alterChatSync(ctx context.Context, tx pgx.Tx, qualified, verb, from string) error {
	rows, err := tx.Query(ctx, `
SELECT tgname FROM pg_trigger
 WHERE tgrelid = $1::regclass AND NOT tgisinternal AND tgenabled = $2 AND tgname LIKE 'chat\_sync\_%'`, qualified, from)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range names {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE %s %s TRIGGER %s`, qualified, verb, pgx.Identifier{name}.Sanitize())); err != nil {
			return err
		}
	}
	return nil
}
