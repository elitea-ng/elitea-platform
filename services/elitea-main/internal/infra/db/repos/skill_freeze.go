package repos

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Frozen skill versions (#3714).
//
// A published agent version keeps the skill text it was published with. The
// publish (and the sub-agent embed under it) copies each attached skill version
// into a new skill_versions row with status FrozenSkillVersionStatus and points
// the published version's attachment at the copy. Editing the skill afterwards
// changes the skill's own versions, never the copy, so the published agent, its
// release, its Marketplace snapshot and the publish checks all read the same
// text.
//
// The copy is hidden: the skill reads list the skill's versions without it
// (SkillsRepo.Get), and every write that addresses a version by id refuses it
// (update, files, delete, restore, set default, attach). Chat reads it by id
// through the attachment, as it reads any pinned version
// (internal/db/queries/agent_chat.sql). The status is the one the skill writes
// already refused as read-only; nothing else wrote it before.
//
// Lifecycle: an unpublish reverts the published version to a draft, so its
// attachments are thawed back to the live version the copy was made from
// (ThawSkillAttachmentsTx), and copies that no attachment points at any more
// are deleted (PurgeUnreferencedFrozenSkillVersionsTx). Deleting the skill
// deletes its copies with it (ON DELETE CASCADE), as it deletes the
// attachments.

// FrozenSkillVersionStatus is skill_versions.status of a frozen copy.
const FrozenSkillVersionStatus = "embedded"

// BrokenSkillAttachmentError is an attachment whose pinned skill version is
// not a version of the attached skill. Nothing can be frozen for it, and the
// author can fix it by attaching the skill again.
type BrokenSkillAttachmentError struct {
	SkillID   objectids.SkillID
	SkillName string
}

func (e *BrokenSkillAttachmentError) Error() string {
	return fmt.Sprintf("skills: freeze: the attachment of skill %d pins a version that is not one of its own", e.SkillID)
}

// skillVersionsHaveStatus says whether the schema's skill_versions has the
// status column (tenant/0122). Every migrated tenant has it; a test fixture
// that builds its own tenant schema may not, and it holds no frozen copy.
func skillVersionsHaveStatus(ctx context.Context, tx pgx.Tx, schema string) (bool, error) {
	var hasStatus bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM pg_attribute
               WHERE attrelid = to_regclass($1) AND attname = 'status' AND NOT attisdropped)`,
		schema+".skill_versions").Scan(&hasStatus); err != nil {
		return false, fmt.Errorf("skills: probe skill_versions.status: %w", err)
	}
	return hasStatus, nil
}

// FrozenSkill is one skill text a publish froze: the text the published
// version runs, for the publish checks to judge.
type FrozenSkill struct {
	SkillID      objectids.SkillID
	Name         string
	Instructions string
}

// FreezeSkillAttachmentsTx copies the skill attachments of sourceVersionID onto
// targetVersionID, each one pinned to a new frozen copy of the skill version
// the source attachment pins. An attachment that pins no version is copied as
// it is: there is no text to freeze, and the chat read sends none. It returns
// the frozen texts in attachment order.
//
// schema is the quoted tenant schema of projectID.
func FreezeSkillAttachmentsTx(ctx context.Context, tx pgx.Tx, schema, projectID string, sourceVersionID, targetVersionID objectids.ApplicationVersionID) ([]FrozenSkill, error) {
	type attachment struct {
		entityType     string
		skillID        objectids.SkillID
		skillVersionID *objectids.SkillVersionID
		skillName      string
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT mapping.entity_type, mapping.skill_id, mapping.skill_version_id, COALESCE(skill.name, '')
		FROM %[1]s.entity_skill_mapping AS mapping
		LEFT JOIN %[1]s.skills AS skill ON skill.id = mapping.skill_id
		WHERE mapping.entity_version_id = $1
		ORDER BY mapping.id`, schema), sourceVersionID)
	if err != nil {
		return nil, fmt.Errorf("skills: freeze: read the attachments of version %d: %w", sourceVersionID, err)
	}
	var attachments []attachment
	for rows.Next() {
		var a attachment
		if err := rows.Scan(&a.entityType, &a.skillID, &a.skillVersionID, &a.skillName); err != nil {
			rows.Close()
			return nil, fmt.Errorf("skills: freeze: scan an attachment of version %d: %w", sourceVersionID, err)
		}
		attachments = append(attachments, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("skills: freeze: read the attachments of version %d: %w", sourceVersionID, err)
	}

	hasFiles, hasStatus := false, false
	if len(attachments) > 0 {
		if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, schema+".skill_version_files").Scan(&hasFiles); err != nil {
			return nil, fmt.Errorf("skills: freeze: probe skill files: %w", err)
		}
		if hasStatus, err = skillVersionsHaveStatus(ctx, tx, schema); err != nil {
			return nil, err
		}
	}

	frozen := make([]FrozenSkill, 0, len(attachments))
	for _, a := range attachments {
		pinned := a.skillVersionID
		// A schema with no status column cannot mark a copy frozen (a fixture
		// schema; every migrated tenant has it): the attachment is copied as
		// it is, as before #3714.
		if a.skillVersionID != nil && hasStatus {
			var copyID objectids.SkillVersionID
			var instructions string
			// FOR SHARE: a concurrent edit of the source version waits for the
			// publish, so the copy is the text of one moment. The name is a
			// fresh uuid, so it can never collide with a version the author
			// names.
			err := tx.QueryRow(ctx, fmt.Sprintf(`
				WITH source AS (
					SELECT * FROM %[1]s.skill_versions WHERE id = $1 AND skill_id = $2 FOR SHARE
				)
				INSERT INTO %[1]s.skill_versions
					(skill_id, name, instructions, author_id, status, parent_version_id, uuid, meta,
					 manifest_sha256, frontmatter_json, run_settings, created_at)
				SELECT skill_id, 'frozen-' || gen_random_uuid()::text, instructions, author_id, $3::varchar,
				       CASE WHEN status = $3::varchar THEN parent_version_id ELSE id END,
				       gen_random_uuid(), meta, manifest_sha256, frontmatter_json, run_settings,
				       now() AT TIME ZONE 'UTC'
				FROM source
				RETURNING id, COALESCE(instructions, '')`, schema),
				*a.skillVersionID, a.skillID, FrozenSkillVersionStatus).Scan(&copyID, &instructions)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil, &BrokenSkillAttachmentError{SkillID: a.skillID, SkillName: a.skillName}
				}
				return nil, fmt.Errorf("skills: freeze: copy skill version %d: %w", *a.skillVersionID, err)
			}
			if hasFiles {
				if err := copyVersionFilesInTx(ctx, tx, schema, projectID, strconv.Itoa(int(a.skillID.Int64())), *a.skillVersionID, objectids.SkillVersionIDFromInt64(int64(copyID))); err != nil {
					return nil, fmt.Errorf("skills: freeze: copy the files of skill version %d: %w", *a.skillVersionID, err)
				}
			}
			pinned = &copyID
			frozen = append(frozen, FrozenSkill{SkillID: a.skillID, Name: a.skillName, Instructions: instructions})
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.entity_skill_mapping (entity_version_id, entity_type, skill_id, skill_version_id, created_at)
			VALUES ($1, $2, $3, $4, now() AT TIME ZONE 'UTC')`, schema),
			targetVersionID, a.entityType, a.skillID, pinned); err != nil {
			return nil, fmt.Errorf("skills: freeze: attach skill %d to version %d: %w", a.skillID, targetVersionID, err)
		}
	}
	return frozen, nil
}

// ThawSkillAttachmentsTx points every attachment of versionID that names a
// frozen copy back at the live version of the same skill: the version the copy
// was made from while it exists, else the skill's base, else its newest live
// version. A skill with no live version keeps the copy. It is for a version
// that is (again) a draft: an unpublished version, or a new version copied
// from a published one.
func ThawSkillAttachmentsTx(ctx context.Context, tx pgx.Tx, schema string, versionID objectids.ApplicationVersionID) error {
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL AND to_regclass($2) IS NOT NULL`,
		schema+".skill_versions", schema+".entity_skill_mapping").Scan(&present); err != nil {
		return fmt.Errorf("skills: thaw: probe: %w", err)
	}
	if !present {
		return nil
	}
	if hasStatus, err := skillVersionsHaveStatus(ctx, tx, schema); err != nil || !hasStatus {
		return err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		UPDATE %[1]s.entity_skill_mapping AS mapping
		SET skill_version_id = COALESCE((
				SELECT live.id FROM %[1]s.skill_versions AS live
				WHERE live.skill_id = mapping.skill_id AND live.status <> $2
				ORDER BY (live.id = frozen.parent_version_id) DESC, (live.name = 'base') DESC, live.id DESC
				LIMIT 1), mapping.skill_version_id),
			updated_at = now() AT TIME ZONE 'UTC'
		FROM %[1]s.skill_versions AS frozen
		WHERE mapping.entity_version_id = $1
		  AND frozen.id = mapping.skill_version_id
		  AND frozen.status = $2`, schema), versionID, FrozenSkillVersionStatus); err != nil {
		return fmt.Errorf("skills: thaw the attachments of version %d: %w", versionID, err)
	}
	return nil
}

// PurgeUnreferencedFrozenSkillVersionsTx deletes the frozen copies that no
// attachment names any more, with their package file references. It runs after
// a write that thawed or deleted attachments (unpublish, agent delete).
//
// entity_skill_mapping has no version foreign key, so a path that deletes
// agent versions without their attachments leaves rows that still name a
// copy. An attachment of a version that no longer exists is no reference: the
// purge deletes those that name a frozen copy first, so every path that drops
// versions is cleaned up by the next purge.
//
// A schema without the skill tables (a fixture that builds its own tenant
// schema) has nothing to purge.
func PurgeUnreferencedFrozenSkillVersionsTx(ctx context.Context, tx pgx.Tx, schema, projectID string) error {
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL AND to_regclass($2) IS NOT NULL AND to_regclass($3) IS NOT NULL`,
		schema+".skill_versions", schema+".entity_skill_mapping", schema+".application_versions").Scan(&present); err != nil {
		return fmt.Errorf("skills: purge frozen versions: probe: %w", err)
	}
	if !present {
		return nil
	}
	if hasStatus, err := skillVersionsHaveStatus(ctx, tx, schema); err != nil || !hasStatus {
		return err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM %[1]s.entity_skill_mapping AS mapping
		USING %[1]s.skill_versions AS frozen
		WHERE frozen.id = mapping.skill_version_id
		  AND frozen.status = $1
		  AND NOT EXISTS (SELECT 1 FROM %[1]s.application_versions AS version WHERE version.id = mapping.entity_version_id)`, schema),
		FrozenSkillVersionStatus); err != nil {
		return fmt.Errorf("skills: purge frozen versions: drop the attachments of deleted versions: %w", err)
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT frozen.id FROM %[1]s.skill_versions AS frozen
		WHERE frozen.status = $1
		  AND NOT EXISTS (SELECT 1 FROM %[1]s.entity_skill_mapping AS mapping WHERE mapping.skill_version_id = frozen.id)
		ORDER BY frozen.id
		FOR UPDATE OF frozen`, schema), FrozenSkillVersionStatus)
	if err != nil {
		return fmt.Errorf("skills: purge frozen versions: %w", err)
	}
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("skills: purge frozen versions: scan: %w", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("skills: purge frozen versions: %w", err)
	}
	if len(ids) == 0 {
		return nil
	}
	var hasFiles bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, schema+".skill_version_files").Scan(&hasFiles); err != nil {
		return fmt.Errorf("skills: purge frozen versions: probe skill files: %w", err)
	}
	if hasFiles {
		if _, err := acquireSkillFilesWriteLock(ctx, tx, projectID); err != nil {
			return err
		}
		for _, id := range ids {
			if err := releaseVersionFilesInTx(ctx, tx, schema, projectID, strconv.Itoa(id)); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.skill_versions WHERE id = ANY($1)`, schema), ids); err != nil {
		return fmt.Errorf("skills: purge frozen versions: delete: %w", err)
	}
	return nil
}
