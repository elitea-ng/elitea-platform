package repos

// The agent version that answers a chat turn (ADR-0040 Amendment 1, story 0;
// tenant/0264). The admission writes it on the RESPONSE group in the
// transaction that writes the group, so a monitoring run can score the answers
// of one version and no other. A turn with no recorded version is never read.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

// answeringVersion is the version row and the release id a turn records. A
// release run answers as the version row the release was published as
// (BindingVersionID); any other run answers as the version the turn names.
// The release id is zero when the run executes no release.
func answeringVersion(admission agentexecutionapp.Admission, turnVersionID objectids.ApplicationVersionID) (versionID objectids.ApplicationVersionID, releaseID objectids.ReleaseID) {
	versionID = turnVersionID
	if admission.BindingVersionID.Valid() {
		versionID = admission.BindingVersionID
	}
	if admission.ReleaseID.Valid() {
		releaseID = admission.ReleaseID
	}
	return versionID, releaseID
}

// recordAnsweringVersion writes the answering version on the response group of
// a turn, replacing an earlier answer's (a regeneration may run another
// version). The transaction's search_path is the tenant schema. A version that
// is not positive records nothing, so the turn stays ineligible.
func recordAnsweringVersion(ctx context.Context, tx pgx.Tx, responseMessageID string, versionID objectids.ApplicationVersionID, releaseID objectids.ReleaseID) error {
	var version *objectids.ApplicationVersionID
	var release *objectids.ReleaseID
	if versionID.Valid() {
		version = &versionID
	}
	if versionID.Valid() && releaseID.Valid() {
		release = &releaseID
	}
	tag, err := tx.Exec(ctx, `
UPDATE chat_message_group
SET answering_version_id = $2::uuid, answering_release_id = $3::uuid
WHERE uuid = $1::uuid`, responseMessageID, version, release)
	if err != nil {
		return fmt.Errorf("record the answering version: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("record the answering version: the response group is missing")
	}
	return nil
}
