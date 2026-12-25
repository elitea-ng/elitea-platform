package securitysignal

// Author provenance and account resolution (ADR-0058 decision 3, "Author";
// decision 7, "Strings that an outsider chooses"; story E0.4b, issue #2628).
//
// The author of untrusted content is what Main's own records say, never what
// a producer or a client claims. An envelope header names a source record
// (InputProvenance.SourceRecordID); ingest reads that record in the owning
// project's tenant schema and writes the author's surrogate to
// provenance.author, and self_supplied true when the author is the actor.
// The policy (approved by the owner for #2628):
//   - only a signal with origin server is resolved: its envelope came from a
//     trusted assembler. A client or client_attested signal's provenance is
//     marked claimed: true, its source record id is never resolved and any
//     author or self_supplied it carries is dropped, so a client cannot name
//     a person as the author of an attack;
//   - the record is read in the owning project's tenant schema only; a
//     signal of the platform partition resolves nothing;
//   - resolved kinds: attachment, skill, participant_message. A tool result
//     and a retrieved chunk have no author Main can vouch for; a sub-agent
//     brief has no author record today. For those, and for a record Main
//     does not know, author is omitted and self_supplied left unset.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// AuthorResolver resolves the source record of one provenance kind to the
// user id of the person who wrote it. ok false: Main has no record of the
// author (no such record, or one with no person behind it). An error is a
// database failure.
type AuthorResolver interface {
	ResolveAuthor(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, record SourceRecord) (userID objectids.UserID, ok bool, err error)
}

// AccountResolver resolves the identifier a sign-in attempt named to an
// existing account. ok false: no account matched (or more than one did).
type AccountResolver interface {
	ResolveAccount(ctx context.Context, tx pgx.Tx, identifier string) (userID objectids.UserID, ok bool, err error)
}

// tenantAuthorResolver reads one statement in the project's tenant schema;
// %[1]s is the quoted schema, $1 the record: byID for a decimal row id,
// byUUID for a message group's uuid ("" for a form the kind does not use:
// no author). The statement returns the author's user id as text.
type tenantAuthorResolver struct{ byID, byUUID string }

// The author of an attachment is the user who sent the message group it
// hangs on (chat_messages_attachment has no uploader column; its item
// belongs to the question group the uploader sent). Main marks an
// attachment with that group's uuid (E1.18a, #2566), so the uuid form reads
// the group; the decimal form reads the attachment row, the form of a
// gateway that predates the uuid grammar (E1.18b, #2652).
const attachmentAuthorSQL = `
SELECT author.entity_meta ->> 'id'
  FROM %[1]s.chat_messages_attachment AS attachment
  JOIN %[1]s.chat_message_items AS item ON item.id = attachment.id
  JOIN %[1]s.chat_message_group AS message ON message.id = item.message_group_id
  JOIN %[1]s.chat_participants AS author
       ON author.id = message.author_participant_id AND author.entity_name = 'user'
 WHERE attachment.id = $1`

// The author of the message group an attachment hangs on, or of a
// participant's message, by the group's uuid: its sender, when that sender
// is a person.
const messageGroupAuthorByUUIDSQL = `
SELECT author.entity_meta ->> 'id'
  FROM %[1]s.chat_message_group AS message
  JOIN %[1]s.chat_participants AS author
       ON author.id = message.author_participant_id AND author.entity_name = 'user'
 WHERE message.uuid = $1::uuid`

// The author of a skill is the author of the skill version the run read.
const skillAuthorSQL = `
SELECT author_id::text FROM %[1]s.skill_versions WHERE id::text = $1::bigint::text`

// The same by the version's GUID: after the switch a skill version has no
// number, and the gateway names it by its GUID.
const skillAuthorByUUIDSQL = `
SELECT author_id::text FROM %[1]s.skill_versions WHERE id::text = $1::text`

// The author of another participant's message is its sender, when that
// sender is a person (an agent participant has no author).
const participantMessageAuthorSQL = `
SELECT author.entity_meta ->> 'id'
  FROM %[1]s.chat_message_group AS message
  JOIN %[1]s.chat_participants AS author
       ON author.id = message.author_participant_id AND author.entity_name = 'user'
 WHERE message.id = $1`

// BuiltinAuthorResolvers are the resolvers of the provenance kinds Main has
// records for, keyed by provenance kind.
func BuiltinAuthorResolvers() map[string]AuthorResolver {
	return map[string]AuthorResolver{
		"attachment":          tenantAuthorResolver{byID: attachmentAuthorSQL, byUUID: messageGroupAuthorByUUIDSQL},
		"skill":               tenantAuthorResolver{byID: skillAuthorSQL, byUUID: skillAuthorByUUIDSQL},
		"participant_message": tenantAuthorResolver{byID: participantMessageAuthorSQL, byUUID: messageGroupAuthorByUUIDSQL},
	}
}

func (r tenantAuthorResolver) ResolveAuthor(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, record SourceRecord) (objectids.UserID, bool, error) {
	query, arg := r.byID, any(record.ID)
	if record.UUID != "" {
		query, arg = r.byUUID, record.UUID
	} else if record.ID <= 0 {
		return objectids.UserID{}, false, nil
	}
	if projectID.IsZero() || query == "" {
		return objectids.UserID{}, false, nil
	}
	schema := tenantschema.QuoteOrInvalid(projectID.String())
	var raw *string
	err := tx.QueryRow(ctx, fmt.Sprintf(query, schema), arg).Scan(&raw)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return objectids.UserID{}, false, nil
	case err != nil:
		// A missing tenant schema or table is decided by resolveAuthor,
		// after its savepoint is rolled back.
		return objectids.UserID{}, false, err
	}
	if raw == nil {
		return objectids.UserID{}, false, nil
	}
	id, ok := objectids.Param[objectids.UserID](*raw)
	if !ok {
		return objectids.UserID{}, false, nil
	}
	return id, true, nil
}

// missingRelation is an undefined table or schema.
func missingRelation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}

// emailAccountResolver matches an account by its email, ignoring case, as
// the sign-in does. Shared migration 0297 indexes lower(email), so a burst
// of sign-ins for addresses that do not exist costs an index probe each,
// not a scan of the account table. Two accounts whose emails differ only in case match
// nobody: ingest never picks one.
type emailAccountResolver struct{}

const accountByEmailSQL = `
SELECT id FROM public.auth_core__user WHERE lower(email) = lower($1) LIMIT 2`

// BuiltinAccountResolver matches the identifier against the accounts'
// emails.
func BuiltinAccountResolver() AccountResolver { return emailAccountResolver{} }

func (emailAccountResolver) ResolveAccount(ctx context.Context, tx pgx.Tx, identifier string) (objectids.UserID, bool, error) {
	rows, err := tx.Query(ctx, accountByEmailSQL, identifier)
	if err != nil {
		return objectids.UserID{}, false, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[objectids.UserID])
	if err != nil {
		return objectids.UserID{}, false, err
	}
	if len(ids) != 1 || !ids[0].Valid() {
		return objectids.UserID{}, false, nil
	}
	return ids[0], true, nil
}

// resolveAuthor runs one resolver under a savepoint, so a failing read
// leaves the caller's transaction usable. A project with no tenant schema,
// or a schema without the table, has no record of the author.
func resolveAuthor(ctx context.Context, tx pgx.Tx, r AuthorResolver, projectID objectids.ProjectID, record SourceRecord) (objectids.UserID, bool, error) {
	var (
		id objectids.UserID
		ok bool
	)
	err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		var err error
		id, ok, err = r.ResolveAuthor(ctx, sp, projectID, record)
		return err
	})
	if missingRelation(err) {
		return objectids.UserID{}, false, nil
	}
	if err != nil {
		return objectids.UserID{}, false, fmt.Errorf("%w: resolve author: %w", ErrAppendFailed, err)
	}
	return id, ok, nil
}

// resolveAccount runs the account resolver under a savepoint. A missing
// account table matches nobody.
func resolveAccount(ctx context.Context, tx pgx.Tx, r AccountResolver, identifier string) (objectids.UserID, bool, error) {
	var (
		id objectids.UserID
		ok bool
	)
	err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		var err error
		id, ok, err = r.ResolveAccount(ctx, sp, identifier)
		return err
	})
	if missingRelation(err) {
		return objectids.UserID{}, false, nil
	}
	if err != nil {
		return objectids.UserID{}, false, fmt.Errorf("%w: resolve account: %w", ErrAppendFailed, err)
	}
	return id, ok, nil
}
