package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectkeys"
)

// keyShredBucket is the platform scope that holds one small object for every
// destruction of project keys (ADR-0063, issue 4522). The object is the second
// record of the destruction outside the database: it survives a restore of the
// database from a backup, which the restore then repeats the destruction from.
// It holds no key and no content of the project.
const keyShredBucket = "key-shreds"

// keyShredEvidence writes the two records of a destruction outside the table:
// the object in the bucket and the audit event. Both are repeatable: the object
// has a name that the row fixes, and the audit event names the row.
type keyShredEvidence struct {
	store    storage.ObjectStore
	recorder audit.Recorder
}

type keyShredObject struct {
	Project    string    `json:"project"`
	ShredID    string    `json:"shred_id"`
	Versions   []int32   `json:"versions"`
	ShreddedAt time.Time `json:"shredded_at"`
}

// Record implements objectkeys.Evidence.
func (e keyShredEvidence) Record(ctx context.Context, shred objectkeys.Shred) error {
	if e.store != nil {
		body, err := json.Marshal(keyShredObject{
			Project: shred.Project.String(), ShredID: shred.ID, Versions: shred.Versions, ShreddedAt: shred.ShreddedAt.UTC(),
		})
		if err != nil {
			return err
		}
		ref, err := storage.NewPlatformObjectRef(keyShredBucket, shred.Project.String()+"/"+shred.ID+".json")
		if err != nil {
			return err
		}
		if _, err := e.store.Put(ctx, ref, bytes.NewReader(body), storage.PutOptions{
			ContentType: "application/json", ContentLength: int64(len(body)),
		}); err != nil {
			return fmt.Errorf("write the record of a destruction of project keys: %w", err)
		}
	}
	if e.recorder != nil {
		status := int32(200)
		project := shred.Project
		e.recorder.Record(context.WithoutCancel(ctx), audit.Event{
			EventType:  audit.EventTypeAdminTask,
			Action:     "project.keys.destroyed",
			StatusCode: &status,
			ProjectID:  &project,
			EntityType: "project",
			// The id of the row of the record: no key, no version, no content.
			EntityName:     shred.ID,
			CredentialKind: audit.CredentialKindSystem,
		})
	}
	return nil
}

var _ objectkeys.Evidence = keyShredEvidence{}
