package guidswitch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const configurationEventsTable = "elitea_runtime.configuration_lifecycle_outbox"

// configurationEventsStep (Options.After) writes the GUIDs into the changes of
// configurations that no server has handled yet (story #4681). The server reads
// the snapshot of such a change after the upgrade and compares its digest with
// the exact text, so the step writes both. A change that was handled or given up
// is history, and its text stays as it was written.
//
// A change whose person is gone cannot be handled: the server needs the person
// and would stop at the row. It is given up, with a reason.
type configurationEventsStep struct{}

// Name implements Step.
func (configurationEventsStep) Name() string { return "configuration-events" }

// Units implements Step: one unit, the table is short.
func (configurationEventsStep) Units(context.Context, *Env) ([]Unit, error) {
	return []Unit{{Key: configurationEventsTable, Group: groupShared, Run: rewriteConfigurationEvents}}, nil
}

type configurationEvent struct {
	id, project, actor string
	snapshot           []byte
}

func rewriteConfigurationEvents(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
	detail := map[string]any{"rewritten": 0, "given up (the person is gone)": int64(0)}
	if exists, err := tableExists(ctx, tx, configurationEventsTable); err != nil || !exists {
		return detail, err
	}
	gone, err := tx.Exec(ctx, `
UPDATE `+configurationEventsTable+`
   SET state = 'DEAD', dead_at = clock_timestamp(), last_error_code = 'ACTOR_NOT_FOUND', updated_at = clock_timestamp(),
       attempt_count = greatest(attempt_count, 1), last_attempt_at = COALESCE(last_attempt_at, clock_timestamp()),
       lease_owner = NULL, lease_expires_at = NULL
 WHERE state NOT IN ('DELIVERED', 'DEAD') AND NOT EXISTS (SELECT 1 FROM public.auth_core__user AS person WHERE person.id = actor_id)`)
	if err != nil {
		return nil, fmt.Errorf("guidswitch: give up the configuration changes of people who are gone: %w", err)
	}
	detail["given up (the person is gone)"] = gone.RowsAffected()

	rows, err := tx.Query(ctx, `
SELECT event_id::text, resource_project_id::text, actor_id::text, sanitized_snapshot::text
  FROM `+configurationEventsTable+` WHERE state NOT IN ('DELIVERED', 'DEAD') ORDER BY event_id`)
	if err != nil {
		return nil, fmt.Errorf("guidswitch: read the open configuration changes: %w", err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (configurationEvent, error) {
		var e configurationEvent
		return e, row.Scan(&e.id, &e.project, &e.actor, &e.snapshot)
	})
	if err != nil {
		return nil, fmt.Errorf("guidswitch: read the open configuration changes: %w", err)
	}
	rewritten := 0
	for _, event := range events {
		text, changed, err := rewriteConfigurationEvent(event, func(number string) (*string, error) {
			var guid *string
			err := tx.QueryRow(ctx, `SELECT guid::text FROM elitea_switch.guid_map WHERE kind = $1 AND old_id::text = $2`, KindUser, number).Scan(&guid)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, nil
			}
			return guid, err
		})
		if err != nil {
			return nil, fmt.Errorf("guidswitch: configuration change %s: %w", event.id, err)
		}
		if !changed {
			continue
		}
		digest := sha256.Sum256(text)
		if _, err := tx.Exec(ctx, `UPDATE `+configurationEventsTable+` SET sanitized_snapshot = $2::text::json, snapshot_digest = $3 WHERE event_id = $1::uuid`,
			event.id, string(text), digest[:]); err != nil {
			return nil, fmt.Errorf("guidswitch: write configuration change %s: %w", event.id, err)
		}
		rewritten++
	}
	detail["rewritten"] = rewritten
	return detail, nil
}

// rewriteConfigurationEvent puts the GUIDs in the text of one change. person
// gives the GUID of a person by the number, or nil for one who is gone. A text
// that has them already is not changed, so the step can run again.
func rewriteConfigurationEvent(event configurationEvent, person func(number string) (*string, error)) ([]byte, bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(event.snapshot))
	decoder.UseNumber()
	var envelope map[string]any
	if err := decoder.Decode(&envelope); err != nil || envelope == nil {
		return nil, false, errors.New("the snapshot is not a JSON object")
	}
	if _, isNumber := envelope["actor_id"].(json.Number); !isNumber {
		return nil, false, nil
	}
	envelope["actor_id"] = event.actor
	for _, side := range []string{"before", "after"} {
		snapshot, ok := envelope[side].(map[string]any)
		if !ok {
			continue
		}
		guid, ok := snapshot["uuid"].(string)
		if !ok || guid == "" {
			return nil, false, fmt.Errorf("the %s part has no GUID", side)
		}
		delete(snapshot, "uuid")
		snapshot["id"], snapshot["project_id"] = guid, event.project
		if author, ok := snapshot["author_id"].(json.Number); ok {
			guid, err := person(author.String())
			if err != nil {
				return nil, false, err
			}
			snapshot["author_id"] = guid
		}
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(envelope); err != nil {
		return nil, false, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), true, nil
}
