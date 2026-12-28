package eliteacore_test

// Round 1 of the review: a hand-edited archive in the places that a normal
// create would refuse or that carry power, and a round trip that is compared
// object by object.

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// firstAgent returns the import_uuid and the first version name of the first
// application of the file.
func firstAgent(t *testing.T, h *hostileHarness) (string, string) {
	t.Helper()
	if len(h.defs.Applications) == 0 {
		t.Fatal("the seed has no application")
	}
	app := h.defs.Applications[0]
	versions, _ := app["versions"].([]any)
	version, _ := versions[0].(map[string]any)
	uuidText, _ := app["import_uuid"].(string)
	name, _ := version["name"].(string)
	return uuidText, name
}

// Removing the sanitising of the lists lets a file switch on a schedule, a
// webhook, or bring a token for it. Both come back off, and no planted value is
// stored anywhere.
func TestHostileFileCannotSwitchOnATriggerOrBringItsSecret(t *testing.T) {
	h := newHostileHarness(t)
	agent, version := firstAgent(t, h)
	h.defs.Schedules = append(h.defs.Schedules, map[string]any{
		"application": agent, "version": version, "cron": "*/5 * * * *", "active": true, "enabled": true, "user_input": "go",
	})
	h.defs.Webhooks = append(h.defs.Webhooks, map[string]any{
		"application": agent, "version": version, "name": "planted hook", "target_kind": "agent", "auth_mode": "token", "provider": "custom",
		"state": "active", "enabled": true, "secret": canaryToken, "token": canaryToken, "secret_hash": canaryPassword,
	})
	if state, err := h.restore(t, h.defs); err != nil {
		t.Fatalf("the restore failed (%s): %v", state, err)
	}
	if n := h.count(t, `SELECT count(*) FROM %s.pipeline_schedules WHERE active`); n != 0 {
		t.Errorf("%d schedules came back switched on", n)
	}
	if n := h.count(t, `SELECT count(*) FROM %s.inbound_webhooks WHERE state <> 'paused'`); n != 0 {
		t.Errorf("%d webhooks came back switched on", n)
	}
	if n := h.count(t, `SELECT count(*) FROM %s.inbound_webhooks`); n == 0 {
		t.Error("the webhook was not restored (paused) at all: the test does not reach its check")
	}
	for _, table := range []string{"inbound_webhooks", "pipeline_schedules"} {
		query := fmt.Sprintf(`SELECT count(*) FROM %%s.%s t WHERE t::text LIKE '%%%%%s%%%%' OR t::text LIKE '%%%%%s%%%%'`, table, canaryToken, canaryPassword)
		if n := h.count(t, query); n != 0 {
			t.Errorf("a planted secret was stored in %s", table)
		}
	}
}

// Unknown fields, and a toolkit that names another project, a configuration of
// another project or a secret by reference: the restore either refuses the file
// with nothing written, or writes none of the planted values.
func TestHostileFileWithUnknownFieldsAndForeignReferencesWritesNoneOfThem(t *testing.T) {
	h := newHostileHarness(t)
	other := uuid.NewString()
	const marker = "planted-unknown-marker-7731"
	for _, app := range h.defs.Applications {
		app["surprise_field"] = marker
		versions, _ := app["versions"].([]any)
		for _, raw := range versions {
			version, _ := raw.(map[string]any)
			version["surprise_field"] = marker
			version["llm_settings"] = map[string]any{"model_name": "gpt-4o", "configuration_uuid": other, "configuration_project_id": other, "model_project_id": other}
		}
	}
	for _, toolkit := range h.defs.Toolkits {
		toolkit["surprise_field"] = marker
		toolkit["settings"] = map[string]any{
			"url": "https://example.invalid", "configuration_uuid": other, "configuration_project_id": other,
			"token": "{{secret.stolen_from_" + other + "}}",
		}
	}
	state, err := h.restore(t, h.defs)
	if err != nil || state != "succeeded" {
		// A refusal is a valid answer; then nothing may be written.
		if n := h.count(t, `SELECT count(*) FROM %s.applications`); n != 0 {
			t.Fatalf("a refused restore left %d applications (state %s, %v)", n, state, err)
		}
		return
	}
	for _, query := range []string{
		`SELECT count(*) FROM %s.applications t WHERE t::text LIKE '%%` + marker + `%%'`,
		`SELECT count(*) FROM %s.application_versions t WHERE t::text LIKE '%%` + marker + `%%' OR t::text LIKE '%%` + other + `%%'`,
		`SELECT count(*) FROM %s.elitea_tools t WHERE t::text LIKE '%%` + marker + `%%' OR t::text LIKE '%%configuration_uuid%%' OR t::text LIKE '%%configuration_project_id%%'`,
	} {
		if n := h.count(t, query); n != 0 {
			t.Errorf("a planted value was written (%d rows): %s", n, query)
		}
	}
}

// A wrong checksum: one changed byte inside the definitions file. Removing the
// check of the hash of each entry (or of the zip) lets the changed file in.
func TestHostileFileWithAWrongChecksumIsRefusedAndWritesNothing(t *testing.T) {
	h := newHostileHarness(t)
	var buf bytes.Buffer
	w := projectbackup.NewWriter(&buf)
	if err := w.AddJSON(projectbackup.DefinitionsName, h.defs); err != nil {
		t.Fatal(err)
	}
	manifest := projectbackup.Manifest{
		CreatedAt: time.Now().UTC(), PlatformVersion: "test", SourceProject: h.source,
		Categories: []projectbackup.CategoryRecord{{Category: projectbackup.CategoryDefinitions, Included: true, Count: h.defs.ObjectCount()}},
	}
	if err := w.Close(manifest); err != nil {
		t.Fatal(err)
	}
	data := append([]byte(nil), buf.Bytes()...)
	at := bytes.Index(data, []byte(projectbackup.DefinitionsName))
	if at < 0 || at+len(projectbackup.DefinitionsName)+40 >= len(data) {
		t.Fatal("cannot find the definitions entry")
	}
	for _, offset := range []int{20, 24, 28, 32} {
		data[at+len(projectbackup.DefinitionsName)+offset] ^= 0xff
	}
	state, err := h.restoreBytes(t, data)
	if err == nil && state == "succeeded" {
		t.Fatal("a changed archive was restored")
	}
	if n := h.count(t, `SELECT count(*) FROM %s.applications`); n != 0 {
		t.Errorf("a refused restore left %d applications", n)
	}
}

// backupRowsOf formats the rows of a query, run in the schema of project n, as lines.
func backupRowsOf(t *testing.T, h *hostileHarness, n int, query string) string {
	t.Helper()
	rows, err := h.pool.Query(context.Background(), strings.ReplaceAll(query, "%s", schemaOf(n)))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprint(values...))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "\n")
}

// A backup and a restore without changes keep, object by object, the versions,
// the tool bindings with their selected tools, the variables, the tags and the
// skill that a version pins. A published version comes back as a draft: a
// restore never brings a publish state, which is a decision of a person in the
// target project (the query below reads it as such, and the docs say so). Without any of them in the archive or in the
// restore the two projects differ and the test names the object.
func TestRoundTripKeepsBindingsAndPinsObjectByObject(t *testing.T) {
	h := newHostileHarness(t)
	seedFrozenRoundTripAgent(t, h.pool, true)
	// A second backup, now that the project holds the pinned skill too.
	defs := h.backupDefinitions(t)
	if state, err := h.restore(t, defs); err != nil || state != "succeeded" {
		t.Fatalf("restore: %s %v", state, err)
	}
	for name, query := range map[string]string{
		"versions": `SELECT a.name, v.name, CASE WHEN v.status = 'published' THEN 'draft' ELSE v.status END, v.agent_type, v.instructions, v.llm_settings::text, v.conversation_starters::text
			FROM %s.applications a JOIN %s.application_versions v ON v.application_id = a.id ORDER BY a.name, v.name`,
		"tool bindings": `SELECT a.name, v.name, t.name, t.type, m.selected_tools::text
			FROM %s.entity_tool_mapping m JOIN %s.application_versions v ON v.id = m.entity_version_id
			JOIN %s.applications a ON a.id = v.application_id JOIN %s.elitea_tools t ON t.id = m.tool_id ORDER BY 1, 2, 3`,
		"variables": `SELECT a.name, v.name, x.name, x.value
			FROM %s.application_variables x JOIN %s.application_versions v ON v.id = x.application_version_id
			JOIN %s.applications a ON a.id = v.application_id ORDER BY 1, 2, 3`,
		"tags": `SELECT a.name, v.name, g.name
			FROM %s.application_version_tag_association x JOIN %s.application_versions v ON v.id = x.version_id
			JOIN %s.applications a ON a.id = v.application_id JOIN %s.tags g ON g.id = x.tag_id ORDER BY 1, 2, 3`,
		"skill pins": `SELECT a.name, v.name, s.name
			FROM %s.entity_skill_mapping m JOIN %s.application_versions v ON v.id = m.entity_version_id
			JOIN %s.applications a ON a.id = v.application_id JOIN %s.skills s ON s.id = m.skill_id ORDER BY 1, 2, 3`,
	} {
		source, target := backupRowsOf(t, h, 1, query), backupRowsOf(t, h, 2, query)
		if source == "" {
			t.Errorf("%s: the seed holds none, so the test checks nothing", name)
		}
		if source != target {
			t.Errorf("%s differ after the round trip.\nsource:\n%s\ntarget:\n%s", name, source, target)
		}
	}
}

// A project with every kind of object, attached and standalone: after a backup
// and a restore each table holds as many rows as before. A toolkit that no
// agent uses, and a skill that no agent pins, are the ones that a backup built
// from the agents alone loses without a word.
func TestRoundTripKeepsTheCountOfEveryKindOfObjectAttachedOrNot(t *testing.T) {
	h := newHostileHarness(t)
	ctx := context.Background()
	seedFrozenRoundTripAgent(t, h.pool, true)
	seedRoundTripSkill(t, ctx, h.pool, "standalone skill no agent pins", map[string]string{"base": "stands alone"}, objectids.ObjectID{})
	for _, name := range []string{"standalone toolkit one", "standalone toolkit two"} {
		roundTripExec(t, h.pool, `INSERT INTO `+schemaOf(1)+`.elitea_tools (name, type, settings, owner_id, author_id, description, meta, created_at)
			VALUES ($1, 'github', '{"url": "https://example.invalid"}'::jsonb, '00000000-0000-0000-0000-000000000001', $2, 'standalone', '{}'::jsonb, now() AT TIME ZONE 'UTC')`,
			name, importLinkPrincipal)
	}
	defs := h.backupDefinitions(t)
	standalone := 0
	for _, toolkit := range defs.Toolkits {
		if name, _ := toolkit["name"].(string); strings.HasPrefix(name, "standalone toolkit") {
			standalone++
		}
	}
	if standalone != 2 {
		t.Fatalf("the backup holds %d of the 2 standalone toolkits", standalone)
	}
	if state, err := h.restore(t, defs); err != nil || state != "succeeded" {
		t.Fatalf("restore: %s %v", state, err)
	}
	for _, table := range []string{
		"applications", "application_versions", "elitea_tools", "entity_tool_mapping", "application_variables",
		"tags", "application_version_tag_association", "skills",
	} {
		query := `SELECT count(*) FROM %s.` + table
		var before int
		if err := h.pool.QueryRow(ctx, fmt.Sprintf(query, schemaOf(1))).Scan(&before); err != nil {
			t.Fatal(err)
		}
		if before == 0 {
			t.Errorf("%s: the seed holds none, so the test checks nothing", table)
		}
		if after := h.count(t, query); after != before {
			t.Errorf("%s: %d rows before the round trip, %d after", table, before, after)
		}
	}
}
