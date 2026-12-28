package eliteacore_test

// Saved credentials in a project backup (issue 3920, passwords and keys). The
// rows travel with their values in the sealed entry only; a restore writes new
// rows with new names, binds the toolkits to them, and calls nothing.

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

const (
	canaryCredA = "CanaryCredentialValueAlphaT5y6u7"
	canaryCredB = "CanaryCredentialValueBravoH8j9k0"
	hiddenOldA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hiddenOldB  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func credentialCanaries() []string { return append(allCanaries(), canaryCredA, canaryCredB) }

// credentialsHarness is the secrets harness with the credential store of the
// platform and a project that holds two credentials of its own, one that it
// shares out, and a toolkit that names a credential and a hidden value.
func credentialsHarness(t *testing.T) (*hostileHarness, *fakeVault, *fakePolicy, *bytes.Buffer) {
	t.Helper()
	h, vault, policy, logs := secretsHarness(t)
	h.service.Credentials = eliteacore.NewBackupCredentials(eliteacore.NewHandler(h.pool))
	vault.hidden = append(vault.hidden, hiddenOldA, hiddenOldB)
	vault.hiddenValues = []projectbackup.SecretItem{
		{Name: hiddenOldA, Value: canaryCredA, AllowedHosts: hosts("cred.example.invalid")},
		{Name: hiddenOldB, Value: canaryCredB},
	}
	insert := func(title, kind, section string, data map[string]any, shared, ok bool) {
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		roundTripExec(t, h.pool, `INSERT INTO `+schemaOf(1)+`.configuration
			(id, project_id, label, elitea_title, type, section, data, meta, shared, status_ok, source, author_id, created_at)
			VALUES (gen_random_uuid(), $1, $2, $2, $3, $4, $5::jsonb, '{}'::jsonb, $6, $7, 'user', $8, now() AT TIME ZONE 'UTC')`,
			projectOf(1), title, kind, section, string(raw), shared, ok, importLinkPrincipal)
	}
	insert("work github", "github", "credentials", map[string]any{"username": "u", "password": "{{secret." + hiddenOldA + "}}"}, false, true)
	insert("work model", "llm_model", "llm", map[string]any{"name": "work-model"}, false, true)
	insert("shared out", "github", "credentials", map[string]any{"username": "shared"}, true, true)
	roundTripExec(t, h.pool, `INSERT INTO `+schemaOf(1)+`.elitea_tools (name, type, settings, owner_id, author_id, description, meta, created_at)
		VALUES ('credential toolkit', 'github', $1::jsonb, '00000000-0000-0000-0000-000000000001', $2, 'uses a credential', '{}'::jsonb, now() AT TIME ZONE 'UTC')`,
		`{"github_configuration": {"elitea_title": "work github", "private": false, "configuration_type": "github"}, "token": "{{secret.`+hiddenOldB+`}}"}`,
		importLinkPrincipal)
	return h, vault, policy, logs
}

func credentialRows(t *testing.T, h *hostileHarness, project int) map[string]map[string]string {
	t.Helper()
	rows, err := h.pool.Query(context.Background(), `SELECT elitea_title, data::text, status_ok::text, COALESCE(meta ->> 'restored_by_job', ''), id::text
		FROM `+schemaOf(project)+`.configuration ORDER BY elitea_title`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]map[string]string{}
	for rows.Next() {
		var title, data, ok, job, id string
		if err := rows.Scan(&title, &data, &ok, &job, &id); err != nil {
			t.Fatal(err)
		}
		out[title] = map[string]string{"data": data, "ok": ok, "job": job, "id": id}
	}
	return out
}

func toolkitSettings(t *testing.T, h *hostileHarness, project int, name string) string {
	t.Helper()
	var settings string
	if err := h.pool.QueryRow(context.Background(), `SELECT settings::text FROM `+schemaOf(project)+`.elitea_tools WHERE name = $1`, name).Scan(&settings); err != nil {
		t.Fatalf("toolkit %q of project %d: %v", name, project, err)
	}
	return settings
}

func backupWithCredentials(t *testing.T, h *hostileHarness) projectbackup.Archive {
	t.Helper()
	cats := []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}
	job, err := queueSecretsBackup(t, h, cats, secretPass)
	if err != nil || job.State != projectbackup.StateSucceeded || job.ArchiveID == nil {
		t.Fatalf("backup: %v %+v", err, job)
	}
	archive, err := h.service.Store.Archive(context.Background(), h.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	return archive
}

// Without the sealed entry of the credentials, or with a value in the manifest
// or the definitions, a canary is found in a plain part and this test fails. The
// credential that the project shares out is not carried and is counted.
func TestCredentialsAreCarriedInTheSealedEntryOnlyAndTheLeftOutIsCounted(t *testing.T) {
	h, _, _, logs := credentialsHarness(t)
	ctx := context.Background()
	archive := backupWithCredentials(t, h)
	raw := h.blobs.data[h.source+"/"+archive.ObjectKey]
	for _, canary := range credentialCanaries() {
		if strings.Contains(string(raw), canary) {
			t.Errorf("the stored archive holds %q in clear", canary)
		}
	}
	key, err := h.service.KeyFor(ctx, h.source, archive, secretPass)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := h.service.OpenArchive(ctx, h.source, archive, key)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	manifest, err := json.Marshal(opened.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	defs, err := opened.Reader.ReadAll(projectbackup.DefinitionsName, projectbackup.MaxDefinitionsBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, plain := range [][]byte{manifest, defs, archive.Summary} {
		for _, canary := range credentialCanaries() {
			if strings.Contains(string(plain), canary) {
				t.Errorf("a plain part holds %q", canary)
			}
		}
	}
	data, err := opened.Reader.ReadAll(projectbackup.SecretsName, projectbackup.MaxSecretsBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"work github", "work model", canaryCredA, canaryCredB} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the sealed entry lacks %q", want)
		}
	}
	if strings.Contains(string(data), "shared out") {
		t.Error("a credential that the project shares out was carried")
	}
	left := string(manifest)
	if !strings.Contains(left, "shared_credentials") || strings.Contains(left, `"configuration"`) {
		t.Errorf("the left-out lines are wrong when the credentials travel: %s", left)
	}
	if place := h.leaks(t, logs, credentialCanaries()...); len(place) > 0 {
		t.Errorf("a value is in a row, an audit event or a log: %v", place)
	}
}

// Without the pre-apply write the toolkit lands unbound; without the new names
// the toolkit points at a secret of the source; without the new row the
// binding points at the source. The binding is by the title of the NEW row.
func TestAToolkitIsBoundToTheRestoredCredentialNeverToTheSource(t *testing.T) {
	h, vault, _, logs := credentialsHarness(t)
	archive := backupWithCredentials(t, h)
	source := credentialRows(t, h, 1)
	done := restoreSecrets(t, h, archive, []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}, secretPass)
	if done.State != projectbackup.StateSucceeded {
		t.Fatalf("restore: %s %q", done.State, done.ErrorReason)
	}
	target := credentialRows(t, h, 2)
	if len(target) != 2 || target["work github"] == nil || target["work model"] == nil || target["shared out"] != nil {
		t.Fatalf("the restored credentials are %v", target)
	}
	for title, row := range target {
		if row["id"] == source[title]["id"] {
			t.Errorf("%s: the restored row has the id of the source", title)
		}
		if row["job"] != done.ID {
			t.Errorf("%s: the row is not marked with the restore", title)
		}
		if row["ok"] != source[title]["ok"] {
			t.Errorf("%s: the status was changed", title)
		}
	}
	// New names for the hidden values, and the rows point at them.
	if len(vault.writtenHidden) != 2 {
		t.Fatalf("hidden values written: %d", len(vault.writtenHidden))
	}
	names := map[string]string{}
	for _, item := range vault.writtenHidden {
		if item.Name == hiddenOldA || item.Name == hiddenOldB {
			t.Errorf("a hidden value kept the name of the source")
		}
		names[item.Value] = item.Name
	}
	if !strings.Contains(target["work github"]["data"], "{{secret."+names[canaryCredA]+"}}") || strings.Contains(target["work github"]["data"], hiddenOldA) {
		t.Errorf("the credential does not point at the new secret: %s", target["work github"]["data"])
	}
	for _, item := range vault.writtenHidden {
		if item.Value == canaryCredA && (item.AllowedHosts == nil || len(*item.AllowedHosts) != 1) {
			t.Error("the allowed hosts of the hidden value did not travel")
		}
	}
	settings := toolkitSettings(t, h, 2, "credential toolkit")
	if !strings.Contains(settings, `"elitea_title": "work github"`) && !strings.Contains(settings, `"elitea_title":"work github"`) {
		t.Errorf("the toolkit lost its credential: %s", settings)
	}
	if !strings.Contains(settings, "{{secret."+names[canaryCredB]+"}}") || strings.Contains(settings, hiddenOldB) {
		t.Errorf("the toolkit does not point at the new secret: %s", settings)
	}
	if strings.Contains(settings, h.source) {
		t.Errorf("the toolkit names the source project: %s", settings)
	}
	if place := h.leaks(t, logs, credentialCanaries()...); len(place) > 0 {
		t.Errorf("a value is in a row, an audit event or a log: %v", place)
	}
}

// A restore into the project that holds the credential gives the new one a free
// title and binds the new toolkit to it, never to the old one.
func TestAClashOfCredentialTitlesGetsRestoredAndTheToolkitFollows(t *testing.T) {
	h, _, _, _ := credentialsHarness(t)
	archive := backupWithCredentials(t, h)
	done := restoreSecretsInto(t, h, archive, []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}, secretPass, projectbackup.TargetThisProject)
	if done.State != projectbackup.StateSucceeded {
		t.Fatalf("restore: %s %q", done.State, done.ErrorReason)
	}
	rows := credentialRows(t, h, 1)
	if rows["work github (restored)"] == nil || rows["work model (restored)"] == nil || rows["work github"]["job"] != "" {
		t.Fatalf("the clash was not renamed or the old row was touched: %v", rows)
	}
	settings := toolkitSettings(t, h, 1, "credential toolkit (restored)")
	if !strings.Contains(settings, "work github (restored)") {
		t.Errorf("the restored toolkit is not bound to the restored credential: %s", settings)
	}
	if strings.Contains(settings, `"work github"`) {
		t.Errorf("the restored toolkit is bound to the old credential: %s", settings)
	}
}

// The right to read and to create credentials is asked as every right of the
// secrets: without it nothing is read, with the setting off a restore writes
// nothing.
func TestCredentialsAreRefusedWithoutTheRightAndWhenTheSettingIsOffBeforeTheRestore(t *testing.T) {
	h, vault, policy, _ := credentialsHarness(t)
	cats := []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}
	policy.may = false
	if _, err := queueSecretsBackup(t, h, cats, secretPass); err == nil {
		t.Error("a person without the right backed up credentials")
	}
	if vault.hiddenReads != 0 {
		t.Error("hidden values were read for a person without the right")
	}
	policy.may = true
	archive := backupWithCredentials(t, h)
	policy.allow = false
	done := restoreSecrets(t, h, archive, cats, secretPass)
	if done.State == projectbackup.StateSucceeded {
		t.Fatal("a restore ran with the platform setting off")
	}
	if len(credentialRows(t, h, 2)) != 0 || len(vault.writtenHidden) != 0 {
		t.Error("a refused restore wrote credentials")
	}
}

// Without passwords and keys the credentials stay by name and the line says so.
func TestWithoutPasswordsAndKeysOnlyTheNamesAreInTheBackup(t *testing.T) {
	h, _, _, _ := credentialsHarness(t)
	job, err := queueSecretsBackup(t, h, []projectbackup.Category{projectbackup.CategoryDefinitions}, "")
	if err != nil || job.State != projectbackup.StateSucceeded {
		t.Fatalf("backup: %v", err)
	}
	archive, err := h.service.Store.Archive(context.Background(), h.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	summary := string(archive.Summary)
	if !strings.Contains(summary, "Only the names are in this backup") || !strings.Contains(summary, `"configuration"`) {
		t.Errorf("the left-out line of the credentials is wrong: %s", summary)
	}
	for _, canary := range credentialCanaries() {
		if strings.Contains(summary, canary) {
			t.Errorf("the summary holds %q", canary)
		}
	}
}

// The evaluation set-up comes back whole: dimensions and suites with their
// changes bound to the NEW dimensions. What is not carried is counted. A
// project that exists keeps its own settings.
func TestTheEvaluationSetUpAndTheSettingsRoundTrip(t *testing.T) {
	h := newHostileHarness(t)
	ctx := context.Background()
	s := schemaOf(1)
	var dimension string
	if err := h.pool.QueryRow(ctx, `INSERT INTO `+s+`.eval_dimensions (name, description, tier, allowed_engines, scale_type, scale_min, scale_max, polarity, default_weight)
		VALUES ('accuracy', 'is it right', 'project', ARRAY['ai'], 'continuous', 0, 10, 'higher_better', 1) RETURNING id::text`).Scan(&dimension); err != nil {
		t.Fatal(err)
	}
	roundTripExec(t, h.pool, `INSERT INTO `+s+`.eval_dimensions (name, tier, allowed_engines, scale_type, scale_min, scale_max, polarity, default_weight)
		VALUES ('from the catalogue', 'platform', ARRAY['ai'], 'binary', 0, 1, 'higher_better', 1)`)
	roundTripExec(t, h.pool, `INSERT INTO `+s+`.eval_suites (name, description, token_limit_per_run, on_run_limit, execution_mode, dimension_overrides, excluded_case_ids)
		VALUES ('nightly', 'every night', 1000, 'stop', 'predict_blocking', $1::jsonb, '["a-case"]'::jsonb)`, `{"`+dimension+`": {"weight": 2}}`)
	roundTripExec(t, h.pool, `INSERT INTO `+s+`.project_proactivity_settings (id, proactive_agents_enabled) VALUES (1, false)`)
	roundTripExec(t, h.pool, `INSERT INTO `+s+`.inbound_webhook_project_settings (singleton, webhook_grants) VALUES (true, true)`)

	defs := h.backupDefinitions(t)
	if len(defs.Dimensions) != 1 || len(defs.Suites) != 1 {
		t.Fatalf("the backup holds %d dimensions and %d suites", len(defs.Dimensions), len(defs.Suites))
	}
	if defs.Settings["proactive_agents_enabled"] != false || defs.Settings["webhook_run_without_asking"] != true {
		t.Fatalf("the settings of the backup are %v", defs.Settings)
	}
	if state, err := h.restore(t, defs); err != nil || state != "succeeded" {
		t.Fatalf("restore: %s %v", state, err)
	}
	var newDimension, overrides, excluded string
	if err := h.pool.QueryRow(ctx, `SELECT id::text FROM `+schemaOf(2)+`.eval_dimensions WHERE name = 'accuracy'`).Scan(&newDimension); err != nil {
		t.Fatalf("the dimension did not come back: %v", err)
	}
	if err := h.pool.QueryRow(ctx, `SELECT dimension_overrides::text, excluded_case_ids::text FROM `+schemaOf(2)+`.eval_suites WHERE name = 'nightly'`).Scan(&overrides, &excluded); err != nil {
		t.Fatalf("the suite did not come back: %v", err)
	}
	if newDimension == dimension || !strings.Contains(overrides, newDimension) || strings.Contains(overrides, dimension) {
		t.Errorf("the suite is not bound to the new dimension: %s (new %s, old %s)", overrides, newDimension, dimension)
	}
	if strings.Contains(excluded, "a-case") {
		t.Errorf("excluded cases were carried: %s", excluded)
	}
	if h.count(t, `SELECT count(*) FROM `+schemaOf(2)+`.eval_dimensions`) != 1 {
		t.Error("a dimension of the catalogue was carried")
	}
	// An existing project keeps its settings: nothing of the archive is written.
	if h.count(t, `SELECT count(*) FROM `+schemaOf(2)+`.project_proactivity_settings`) != 0 ||
		h.count(t, `SELECT count(*) FROM `+schemaOf(2)+`.inbound_webhook_project_settings WHERE webhook_grants`) != 0 {
		t.Error("a restore into a project that exists changed its settings")
	}
	excludedLines, _, err := eliteacore.NewBackupSource(eliteacore.NewHandler(h.pool)).LeftOut(ctx, projectOf(1))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, line := range excludedLines {
		if line.Code == "" || line.Reason == "" {
			t.Errorf("the line %q has no code or no reason", line.Type)
		}
		found[line.Type] = true
	}
	for _, want := range []string{"eval_dimensions_not_project", "eval_suite_excluded_cases"} {
		if !found[want] {
			t.Errorf("the left-out line %s is missing: %v", want, found)
		}
	}
}

// The result is never silent about a difference to the preview: a category that
// the file holds and the person did not choose is named, and one that was
// chosen has its row. Removing either makes this test fail.
func TestTheResultNamesWhatWasNotChosenAndShowsWhatWasChosen(t *testing.T) {
	h, _, _, _ := credentialsHarness(t)
	archive := backupWithCredentials(t, h)
	report := func(done projectbackup.Job) (types []string, notChosen string) {
		var r struct {
			Objects []struct {
				Type string `json:"type"`
			} `json:"objects"`
			NotChosen json.RawMessage `json:"not_chosen"`
		}
		if err := json.Unmarshal(done.Report, &r); err != nil {
			t.Fatal(err)
		}
		for _, o := range r.Objects {
			types = append(types, o.Type)
		}
		return types, string(r.NotChosen)
	}
	notChosen := restoreSecrets(t, h, archive, []projectbackup.Category{projectbackup.CategoryDefinitions}, secretPass)
	types, left := report(notChosen)
	if !strings.Contains(left, `"secrets"`) || strings.Contains(strings.Join(types, " "), "secret") || strings.Contains(strings.Join(types, " "), "credential") {
		t.Errorf("not chosen: %s rows %v", left, types)
	}
	if len(credentialRows(t, h, 2)) != 0 {
		t.Error("credentials were written without the category")
	}
	chosen := restoreSecrets(t, h, archive, []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}, secretPass)
	types, left = report(chosen)
	joined := strings.Join(types, " ")
	if !strings.Contains(joined, "secret") || !strings.Contains(joined, "credential") || strings.Contains(left, `"secrets"`) {
		t.Errorf("chosen: %s rows %v", left, types)
	}
}
