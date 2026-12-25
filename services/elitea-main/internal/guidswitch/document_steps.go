package guidswitch

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
)

// The sets of a delegation grant (ADR-0044 amendment 1) name a toolkit inside a
// text, "toolkit:<number>", and the grant pins the SHA-256 of each set. The core
// converts the columns that hold only an id, the callees of the closure and the
// version of the drift. This step does the rest, after the conversion:
//
//   - every toolkit key gets the GUID of its toolkit. A toolkit that is gone
//     leaves the set: no callee can hold it, so the grant covers the same;
//   - a digest that was valid for its set is computed again, as the server
//     compares it with the digest of what the callee holds now. A digest that did
//     not match before still does not match (decision 9 of the ADR);
//   - the closure pins the digests of the grants into the callees further down, so
//     a digest that moved is replaced there as well.
//
// The digest of the drift is of a set that is not stored. It stays, and the next
// check of the drift records the present one.
type delegationGrantSetsStep struct{}

// Name implements Step.
func (delegationGrantSetsStep) Name() string { return "delegation-grant-sets" }

const toolkitKeyPrefix = "toolkit:"

// grantSetsLater says why the core leaves the keys of the sets to this step.
const grantSetsLater = "a text toolkit:<number>, and a digest covers the set: the step delegation-grant-sets"

// Converts implements Converter.
func (delegationGrantSetsStep) Converts() []string {
	return []string{
		"project delegation_grants.grant_set $.toolkits[*].key",
		"project delegation_grants.omitted $[*].toolkit",
		"project delegation_grants.requested_set $.toolkits[*].key",
	}
}

// Units implements Step: one unit for each project.
func (delegationGrantSetsStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	projects, err := renamedProjects(ctx, env.Pool)
	if err != nil {
		return nil, err
	}
	var units []Unit
	for _, p := range projects {
		units = append(units, Unit{Key: projectKey(p.number), Group: groupProject, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			table := pgx.Identifier{p.schema, "delegation_grants"}.Sanitize()
			if exists, err := tableExists(ctx, tx, table); err != nil || !exists {
				return map[string]any{"grants": 0}, err
			}
			detail, err := rewriteGrantSets(ctx, tx, table, p.number)
			if err != nil {
				return nil, fmt.Errorf("guidswitch: the sets of the delegation grants of project %d: %w", p.number, err)
			}
			return detail, nil
		}})
	}
	return units, nil
}

type storedGrant struct {
	id                                 string
	requested, granted, omitted, drift []byte
	closure                            []byte
	requestedDigest, digest            string
}

func rewriteGrantSets(ctx context.Context, tx pgx.Tx, table string, project int64) (map[string]any, error) {
	rows, err := tx.Query(ctx, `
SELECT id::text, requested_set, requested_digest, grant_set, digest, omitted, drift, closure FROM `+table)
	if err != nil {
		return nil, err
	}
	grants, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (storedGrant, error) {
		var g storedGrant
		err := r.Scan(&g.id, &g.requested, &g.requestedDigest, &g.granted, &g.digest, &g.omitted, &g.drift, &g.closure)
		return g, err
	})
	if err != nil || len(grants) == 0 {
		return map[string]any{"grants": len(grants)}, err
	}
	toolkits, err := toolkitKeys(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	moved := map[string]string{}
	var unreadable int
	for i := range grants {
		g := &grants[i]
		for _, set := range []struct {
			raw    *[]byte
			digest *string
		}{{&g.requested, &g.requestedDigest}, {&g.granted, &g.digest}} {
			raw, digest, readable := toolkits.set(*set.raw, *set.digest)
			if !readable {
				unreadable++
				continue
			}
			if digest != *set.digest {
				moved[*set.digest] = digest
			}
			*set.raw, *set.digest = raw, digest
		}
		if g.omitted, err = toolkits.items(g.omitted); err != nil {
			return nil, fmt.Errorf("the omitted items of grant %s: %w", g.id, err)
		}
		if g.drift, err = toolkits.drift(g.drift); err != nil {
			return nil, fmt.Errorf("the drift of grant %s: %w", g.id, err)
		}
	}
	for _, g := range grants {
		closure, err := moveClosure(g.closure, moved)
		if err != nil {
			return nil, fmt.Errorf("the closure of grant %s: %w", g.id, err)
		}
		if _, err := tx.Exec(ctx, `
UPDATE `+table+` SET requested_set = $2::jsonb, requested_digest = $3, grant_set = $4::jsonb, digest = $5,
       omitted = $6::jsonb, drift = $7::jsonb, closure = $8::jsonb
 WHERE id = $1::uuid`, g.id, string(g.requested), g.requestedDigest, string(g.granted), g.digest,
			string(g.omitted), nullableJSON(g.drift), nullableJSON(closure)); err != nil {
			return nil, err
		}
	}
	return map[string]any{"grants": len(grants), "digests": len(moved), "sets that are no grant set": unreadable}, nil
}

// grantToolkits gives the GUID of a toolkit by its old number, both as text.
type grantToolkits map[string]string

func toolkitKeys(ctx context.Context, tx pgx.Tx, project int64) (grantToolkits, error) {
	rows, err := tx.Query(ctx, `SELECT old_id::text, guid::text FROM elitea_switch.guid_map WHERE kind = $1 AND project_id = $2`, KindToolkit, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := grantToolkits{}
	for rows.Next() {
		var number, guid string
		if err := rows.Scan(&number, &guid); err != nil {
			return nil, err
		}
		out[number] = guid
	}
	return out, rows.Err()
}

// key rewrites "toolkit:<number>". Any other key ("builtin:<type>") stays. ok is
// false when the toolkit is gone.
func (t grantToolkits) key(old string) (key string, ok bool) {
	number, isToolkit := strings.CutPrefix(old, toolkitKeyPrefix)
	if !isToolkit || number == "" || strings.Trim(number, "0123456789") != "" {
		return old, true
	}
	guid, ok := t[number]
	return toolkitKeyPrefix + guid, ok
}

// set rewrites one stored set and gives its digest. A value that is no grant set
// stays as it is: the server cannot read it either.
func (t grantToolkits) set(raw []byte, digest string) (_ []byte, _ string, readable bool) {
	set, err := dg.ParseGrantSet(raw)
	if err != nil {
		return raw, digest, false
	}
	valid := set.Digest() == digest
	kept := set.Toolkits[:0]
	for _, toolkit := range set.Toolkits {
		if key, ok := t.key(toolkit.Key); ok {
			toolkit.Key = key
			kept = append(kept, toolkit)
		}
	}
	set.Toolkits = kept
	if valid {
		digest = set.Digest()
	}
	return set.Canonical(), digest, true
}

// items rewrites a list of items. An item of a toolkit that is gone leaves it.
func (t grantToolkits) items(raw []byte) ([]byte, error) {
	var items []dg.Item
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	kept := make([]dg.Item, 0, len(items))
	for _, item := range items {
		toolkit, ok := t.key(item.Toolkit)
		if ok && item.Kind == dg.ItemToolkit {
			item.Name, ok = t.key(item.Name)
		}
		if ok {
			item.Toolkit = toolkit
			kept = append(kept, item)
		}
	}
	return json.Marshal(kept)
}

func (t grantToolkits) drift(raw []byte) ([]byte, error) {
	var drift map[string]json.RawMessage
	if len(raw) == 0 {
		return raw, nil
	}
	if err := json.Unmarshal(raw, &drift); err != nil {
		return nil, err
	}
	added, ok := drift["added"]
	if !ok {
		return raw, nil
	}
	items, err := t.items(added)
	if err != nil {
		return nil, err
	}
	drift["added"] = items
	return json.Marshal(drift)
}

func moveClosure(raw []byte, moved map[string]string) ([]byte, error) {
	var closure map[string]string
	if len(raw) == 0 {
		return raw, nil
	}
	if err := json.Unmarshal(raw, &closure); err != nil {
		return nil, err
	}
	for callee, digest := range closure {
		if fresh, ok := moved[digest]; ok {
			closure[callee] = fresh
		}
	}
	return json.Marshal(closure)
}

func nullableJSON(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	return string(raw)
}

// invokedSkillsStep keeps the names of the skills that an old answer used and
// that are deleted since. The core gave the others their GUID and left a deleted
// one empty, and the server refuses a list with an entry without an id. Such an
// entry gets a GUID that names nothing.
type invokedSkillsStep struct{}

// Name implements Step.
func (invokedSkillsStep) Name() string { return "invoked-skills" }

// Units implements Step: one unit for each project.
func (invokedSkillsStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	projects, err := renamedProjects(ctx, env.Pool)
	if err != nil {
		return nil, err
	}
	var units []Unit
	for _, p := range projects {
		units = append(units, Unit{Key: projectKey(p.number), Group: groupProject, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			table := pgx.Identifier{p.schema, "chat_message_group"}.Sanitize()
			if exists, err := tableExists(ctx, tx, table); err != nil || !exists {
				return map[string]any{"answers": 0}, err
			}
			var answers int64
			err := withoutSyncTriggers(ctx, tx, table, func() error {
				tag, err := tx.Exec(ctx, `
UPDATE `+table+` AS answer
   SET meta = jsonb_set(answer.meta::jsonb, '{invoked_skills}', (
         SELECT jsonb_agg(CASE WHEN jsonb_typeof(skill) = 'object' AND skill ->> 'skill_id' IS NULL
                               THEN skill || jsonb_build_object('skill_id', gen_random_uuid()) ELSE skill END ORDER BY place)
           FROM jsonb_array_elements(answer.meta::jsonb -> 'invoked_skills') WITH ORDINALITY AS used (skill, place)))
 WHERE answer.meta::jsonb @? '$.invoked_skills[*] ? (@.skill_id == null)'`)
				answers = tag.RowsAffected()
				return err
			})
			if err != nil {
				return nil, fmt.Errorf("guidswitch: the deleted skills of the answers of project %d: %w", p.number, err)
			}
			return map[string]any{"answers": answers}, nil
		}})
	}
	return units, nil
}

// forkPointsStep names the message a chat was forked at by its GUID. The marker
// always held the GUID beside the number (message_uuid), so the number needs no
// lookup. A marker without it loses the number: the fork keeps its source chat.
type forkPointsStep struct{}

// Name implements Step.
func (forkPointsStep) Name() string { return "fork-points" }

// Units implements Step: one unit for each project.
func (forkPointsStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	projects, err := renamedProjects(ctx, env.Pool)
	if err != nil {
		return nil, err
	}
	var units []Unit
	for _, p := range projects {
		units = append(units, Unit{Key: projectKey(p.number), Group: groupProject, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			table := pgx.Identifier{p.schema, "chat_conversations"}.Sanitize()
			if exists, err := tableExists(ctx, tx, table); err != nil || !exists {
				return map[string]any{"chats": 0}, err
			}
			var chats int64
			err := withoutSyncTriggers(ctx, tx, table, func() error {
				tag, err := tx.Exec(ctx, `
UPDATE `+table+` SET meta = CASE
         WHEN meta #>> '{forked_from,message_uuid}' IS NULL THEN (meta::jsonb #- '{forked_from,message_id}')
         ELSE jsonb_set(meta::jsonb, '{forked_from,message_id}', meta::jsonb #> '{forked_from,message_uuid}') END
 WHERE meta #>> '{forked_from,message_id}' ~ '^[0-9]+$'`)
				chats = tag.RowsAffected()
				return err
			})
			if err != nil {
				return nil, fmt.Errorf("guidswitch: the fork points of the chats of project %d: %w", p.number, err)
			}
			return map[string]any{"chats": chats}, nil
		}})
	}
	return units, nil
}

// teamMemberVersionsStep names the pinned version of each member of a team
// listing. The number of a version belongs to the listing of the member, which
// another key of the same element names, so a line of the list cannot say it. It
// runs after the core gave listing_id its GUID and before the digests of the
// listing versions are computed again.
type teamMemberVersionsStep struct{}

// Name implements Step.
func (teamMemberVersionsStep) Name() string { return "team-member-versions" }

// Units implements Step.
func (teamMemberVersionsStep) Units(context.Context, *Env) ([]Unit, error) {
	return []Unit{{Key: "versions", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		if exists, err := tableExists(ctx, tx, listingVersionsTable); err != nil || !exists {
			return map[string]any{"listing versions": 0}, err
		}
		tag, err := tx.Exec(ctx, `
UPDATE `+listingVersionsTable+` AS team
   SET definition = jsonb_set(team.definition, '{members}', (
         SELECT jsonb_agg(CASE WHEN member ->> 'version_id' ~ '^[0-9]{1,18}$'
                  THEN jsonb_set(member, '{version_id}', COALESCE((
                         SELECT to_jsonb(version.guid)
                           FROM elitea_switch.guid_map AS listing
                           JOIN elitea_switch.guid_map AS version
                             ON version.kind = $2 AND version.project_id = listing.old_id
                            AND version.old_id = (member ->> 'version_id')::bigint
                          WHERE listing.kind = $1 AND listing.guid::text = member ->> 'listing_id'), 'null'::jsonb))
                  ELSE member END ORDER BY place)
           FROM jsonb_array_elements(team.definition -> 'members') WITH ORDINALITY AS list (member, place)))
 WHERE team.definition @? '$.members[*].version_id'`, KindListing, KindListingVersion)
		if err != nil {
			return nil, fmt.Errorf("guidswitch: name the versions of the members of team listings: %w", err)
		}
		return map[string]any{"listing versions": tag.RowsAffected()}, nil
	}}}, nil
}
