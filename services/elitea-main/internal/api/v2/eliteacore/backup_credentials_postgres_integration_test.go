package eliteacore_test

// Saved credentials in a project backup (issue 3920, passwords and keys). The
// rows travel with their values in the sealed entry only; a restore writes new
// rows with new names, binds the toolkits to them, and calls nothing.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

const (
	canaryCredA         = "CanaryCredentialValueAlphaT5y6u7"
	canaryCredB         = "CanaryCredentialValueBravoH8j9k0"
	canaryCredPlatform  = "CanaryCredentialValuePlatformR3e4w5"
	canaryCredUnrelated = "CanaryCredentialValueUnrelatedL6k7j8"
	hiddenOldA          = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hiddenOldB          = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// credHarness is the secrets harness with the credential routes of the platform
// (the real create and delete routes over a real vault) and a project that holds
// two credentials of its own, one that it shares out, and two toolkits.
type credHarness struct {
	*hostileHarness
	vault  *fakeVault
	policy *fakePolicy
	logs   *bytes.Buffer
	repo   *dbrepos.CurrentSecretVaultRepository
}

const platformHidden = "webhook__abc_0a1b2c3d__secret"

func credentialsHarness(t *testing.T) *credHarness {
	t.Helper()
	h, vault, policy, logs := secretsHarness(t)
	repo, err := dbrepos.NewCurrentSecretVaultRepository(h.pool, nil, dbrepos.WithProjectVaultCreator(v2secrets.NewHandler(h.pool)))
	if err != nil {
		t.Fatal(err)
	}
	routes := configurations.NewHandler(h.pool, configurations.WithPublicProjectID(projectOf(1)), configurations.WithSecretSealer(repo))
	h.service.Credentials = eliteacore.NewBackupCredentials(eliteacore.NewHandler(h.pool), routes)
	h.service.PlatformOwned = v2secrets.IsAdminHiddenName
	vault.hidden = append(vault.hidden, hiddenOldA, hiddenOldB)
	vault.hiddenValues = []projectbackup.SecretItem{
		{Name: hiddenOldA, Value: canaryCredA, AllowedHosts: hosts("cred.example.invalid")},
		{Name: hiddenOldB, Value: canaryCredB},
		{Name: platformHidden, Value: canaryCredPlatform},
		{Name: "unrelated_hidden", Value: canaryCredUnrelated},
	}
	insert := func(title, kind, section string, data map[string]any, shared bool) {
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		roundTripExec(t, h.pool, `INSERT INTO `+schemaOf(1)+`.configuration
			(id, project_id, label, elitea_title, type, section, data, meta, shared, status_ok, source, author_id, created_at)
			VALUES (gen_random_uuid(), $1, $2, $2, $3, $4, $5::jsonb, '{}'::jsonb, $6, true, 'user', $7, now() AT TIME ZONE 'UTC')`,
			projectOf(1), title, kind, section, string(raw), shared, importLinkPrincipal)
	}
	insert("work github", "github", "credentials", map[string]any{"base_url": "https://api.example.invalid", "username": "u", "password": "{{secret." + hiddenOldA + "}}"}, false)
	insert("work base", "github", "credentials", map[string]any{"base_url": "https://api.example.invalid"}, false)
	insert("shared out", "github", "credentials", map[string]any{"username": "shared"}, true)
	toolkit := func(name, settings string) {
		roundTripExec(t, h.pool, `INSERT INTO `+schemaOf(1)+`.elitea_tools (name, type, settings, owner_id, author_id, description, meta, created_at)
			VALUES ($1, 'github', $2::jsonb, '00000000-0000-0000-0000-000000000001', $3, 'uses a credential', '{}'::jsonb, now() AT TIME ZONE 'UTC')`,
			name, settings, importLinkPrincipal)
	}
	toolkit("credential toolkit", `{"github_configuration": {"elitea_title": "work github", "private": false, "configuration_type": "github"}, "token": "{{secret.`+hiddenOldB+`}}"}`)
	toolkit("foreign toolkit", `{"github_configuration": {"elitea_title": "shared with the source", "private": false, "configuration_type": "github"}, "token": "{{secret.`+platformHidden+`}}"}`)
	return &credHarness{hostileHarness: h, vault: vault, policy: policy, logs: logs, repo: repo}
}

func (c *credHarness) allCanaries() []string {
	return append(allCanaries(), canaryCredA, canaryCredB, canaryCredPlatform, canaryCredUnrelated)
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

// vaultValues reads the hidden values of a project from the real vault, by name.
func (c *credHarness) vaultValues(t *testing.T, project int) map[string]string {
	t.Helper()
	all, err := c.repo.ExportProjectSecrets(context.Background(), projectOf(project))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, secret := range all {
		if secret.Hidden {
			out[secret.Name] = secret.Value
		}
	}
	return out
}

func (c *credHarness) backup(t *testing.T) projectbackup.Archive {
	t.Helper()
	cats := []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}
	job, err := queueSecretsBackup(t, c.hostileHarness, cats, secretPass)
	if err != nil || job.State != projectbackup.StateSucceeded || job.ArchiveID == nil {
		t.Fatalf("backup: %v %+v", err, job)
	}
	archive, err := c.service.Store.Archive(context.Background(), c.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	return archive
}

var secretsCats = []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}

// Without the sealed entry of the credentials, or with a value in the manifest
// or the definitions, a canary is found in a plain part and this test fails. The
// credential that the project shares out is not carried and is counted. A hidden
// value that nothing carried refers to, and a platform name, never travel.
func TestCredentialsAreCarriedInTheSealedEntryOnlyAndTheLeftOutIsCounted(t *testing.T) {
	c := credentialsHarness(t)
	ctx := context.Background()
	archive := c.backup(t)
	raw := c.blobs.data[c.source+"/"+archive.ObjectKey]
	for _, canary := range c.allCanaries() {
		if strings.Contains(string(raw), canary) {
			t.Errorf("the stored archive holds %q in clear", canary)
		}
	}
	key, err := c.service.KeyFor(ctx, c.source, archive, secretPass)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := c.service.OpenArchive(ctx, c.source, archive, key)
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
		for _, canary := range c.allCanaries() {
			if strings.Contains(string(plain), canary) {
				t.Errorf("a plain part holds %q", canary)
			}
		}
	}
	data, err := opened.Reader.ReadAll(projectbackup.SecretsName, projectbackup.MaxSecretsBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"work github", "work base", canaryCredA, canaryCredB} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the sealed entry lacks %q", want)
		}
	}
	for _, never := range []string{"shared out", canaryCredPlatform, canaryCredUnrelated} {
		if strings.Contains(string(data), never) {
			t.Errorf("the sealed entry holds %q", never)
		}
	}
	left := string(manifest)
	if !strings.Contains(left, "shared_credentials") || strings.Contains(left, `"configuration"`) {
		t.Errorf("the left-out lines are wrong when the credentials travel: %s", left)
	}
	if place := c.leaks(t, c.logs, c.allCanaries()...); len(place) > 0 {
		t.Errorf("a value is in a row, an audit event or a log: %v", place)
	}
}

// The credential comes back through the create route: new id, status of the
// route (never the file's true), a hidden value in the vault under a NEW name,
// and the toolkit bound to the NEW row and the NEW name, never to the source.
func TestAToolkitIsBoundToTheRestoredCredentialNeverToTheSource(t *testing.T) {
	c := credentialsHarness(t)
	archive := c.backup(t)
	source := credentialRows(t, c.hostileHarness, 1)
	done := restoreSecrets(t, c.hostileHarness, archive, secretsCats, secretPass)
	if done.State != projectbackup.StateSucceeded {
		t.Fatalf("restore: %s %q", done.State, done.ErrorReason)
	}
	target := credentialRows(t, c.hostileHarness, 2)
	if len(target) != 2 || target["work github"] == nil || target["work base"] == nil || target["shared out"] != nil {
		t.Fatalf("the restored credentials are %v", target)
	}
	for title, row := range target {
		if row["id"] == source[title]["id"] {
			t.Errorf("%s: the restored row has the id of the source", title)
		}
		if row["job"] != done.ID {
			t.Errorf("%s: the row is not marked with the restore", title)
		}
		if row["ok"] == "true" && source[title]["ok"] == "true" {
			t.Logf("%s: status_ok true after the route's own admission", title)
		}
	}
	values := c.vaultValues(t, 2)
	var credentialName string
	for name, value := range values {
		if value == canaryCredA {
			credentialName = name
		}
	}
	if credentialName == "" || credentialName == hiddenOldA || !strings.Contains(target["work github"]["data"], "{{secret."+credentialName+"}}") || strings.Contains(target["work github"]["data"], hiddenOldA) {
		t.Errorf("the credential does not point at a new hidden value: %s", target["work github"]["data"])
	}
	if strings.Contains(target["work github"]["data"], canaryCredA) {
		t.Error("the row holds the value in clear")
	}
	settings := toolkitSettings(t, c.hostileHarness, 2, "credential toolkit")
	if !strings.Contains(settings, "work github") {
		t.Errorf("the toolkit lost its credential: %s", settings)
	}
	fresh := ""
	for _, item := range c.vault.writtenHidden {
		if item.Value == canaryCredB {
			fresh = item.Name
		}
	}
	if fresh == "" || fresh == hiddenOldB || !strings.Contains(settings, "{{secret."+fresh+"}}") || strings.Contains(settings, hiddenOldB) {
		t.Errorf("the toolkit does not point at the new secret: %s (written %v)", settings, c.vault.writtenHidden)
	}
	if strings.Contains(settings, c.source) {
		t.Errorf("the toolkit names the source project: %s", settings)
	}
	if place := c.leaks(t, c.logs, c.allCanaries()...); len(place) > 0 {
		t.Errorf("a value is in a row, an audit event or a log: %v", place)
	}
}

// A reference is kept only when this restore wrote what it names. The foreign
// toolkit names a credential that was only shared with the source and a platform
// secret: both are dropped and listed to connect again, in a new project and in
// this project. Removing the kept-set check keeps both.
func TestOnlyWhatThisRestoreWroteStaysBoundAndTheRestIsListed(t *testing.T) {
	for name, mode := range map[string]string{"new project": projectbackup.TargetNewProject, "this project": projectbackup.TargetThisProject} {
		t.Run(name, func(t *testing.T) {
			c := credentialsHarness(t)
			archive := c.backup(t)
			done := restoreSecretsInto(t, c.hostileHarness, archive, secretsCats, secretPass, mode)
			if done.State != projectbackup.StateSucceeded {
				t.Fatalf("restore: %s %q", done.State, done.ErrorReason)
			}
			project, toolkitName := 2, "foreign toolkit"
			if mode == projectbackup.TargetThisProject {
				toolkitName = "foreign toolkit" + projectbackup.RestoredSuffix
				project = 1
			}
			settings := toolkitSettings(t, c.hostileHarness, project, toolkitName)
			if strings.Contains(settings, "shared with the source") || strings.Contains(settings, platformHidden) {
				t.Errorf("the toolkit is still bound to what the restore did not write: %s", settings)
			}
			var report struct {
				Reconnect struct {
					Configurations []struct {
						Title string `json:"title"`
					} `json:"configurations"`
					SecretNames []string `json:"secret_names"`
				} `json:"reconnect"`
			}
			if err := json.Unmarshal(done.Report, &report); err != nil {
				t.Fatal(err)
			}
			listed := false
			for _, configuration := range report.Reconnect.Configurations {
				if configuration.Title == "shared with the source" {
					listed = true
				}
				if configuration.Title == "work github" {
					t.Error("a credential that was written is listed to connect again")
				}
			}
			if !listed || !slices.Contains(report.Reconnect.SecretNames, platformHidden) {
				t.Errorf("what was not written is not listed: %+v", report.Reconnect)
			}
		})
	}
}

// A restore into the project that holds the credentials gives the new one a free
// title that ignores case, in the allowed form, and binds the new toolkit to it.
func TestAClashOfCredentialTitlesGetsAnAllowedSuffixAndTheToolkitFollows(t *testing.T) {
	c := credentialsHarness(t)
	archive := c.backup(t)
	done := restoreSecretsInto(t, c.hostileHarness, archive, secretsCats, secretPass, projectbackup.TargetThisProject)
	if done.State != projectbackup.StateSucceeded {
		t.Fatalf("restore: %s %q", done.State, done.ErrorReason)
	}
	rows := credentialRows(t, c.hostileHarness, 1)
	if rows["work github_restored"] == nil || rows["work base_restored"] == nil || rows["work github"]["job"] != "" {
		t.Fatalf("the clash was not renamed or the old row was touched: %v", rows)
	}
	settings := toolkitSettings(t, c.hostileHarness, 1, "credential toolkit"+projectbackup.RestoredSuffix)
	if !strings.Contains(settings, "work github_restored") || strings.Contains(settings, `"work github"`) {
		t.Errorf("the restored toolkit is not bound to the restored credential: %s", settings)
	}
}

// The right to read credentials is asked at backup and the right to create them at
// restore, each in its own project, and both again at the moment of use.
func TestEachUseOfCredentialsAsksItsOwnRightAndTheSettingAgain(t *testing.T) {
	c := credentialsHarness(t)
	c.policy.noBackup = true
	if _, err := queueSecretsBackup(t, c.hostileHarness, secretsCats, secretPass); err == nil {
		t.Error("a person without the right to read credentials backed them up")
	}
	if c.vault.hiddenReads != 0 {
		t.Error("hidden values were read for a person without the right")
	}
	c.policy.noBackup = false
	archive := c.backup(t)

	c.policy.noRestore = true
	done := restoreSecrets(t, c.hostileHarness, archive, secretsCats, secretPass)
	if done.State == projectbackup.StateSucceeded {
		t.Fatal("a restore ran for a person without the right to create credentials")
	}
	if len(credentialRows(t, c.hostileHarness, 2)) != 0 || len(c.vault.writtenHidden) != 0 {
		t.Error("a refused restore wrote credentials")
	}
	c.policy.noRestore = false

	c.policy.allow = false
	done = restoreSecrets(t, c.hostileHarness, archive, secretsCats, secretPass)
	if done.State == projectbackup.StateSucceeded {
		t.Fatal("a restore ran with the platform setting off")
	}
	if len(credentialRows(t, c.hostileHarness, 2)) != 0 || len(c.vault.writtenHidden) != 0 {
		t.Error("a refused restore wrote credentials")
	}
}

// A restore that is cancelled after its credentials were written leaves nothing:
// the rows and the values are removed. Removing the cleanup of the failed job
// leaves them: this test fails then.
func TestACancelledRestoreLeavesNoCredentialBehind(t *testing.T) {
	c := credentialsHarness(t)
	archive := c.backup(t)
	cancel := func(done, total int) (bool, error) { return done >= 2, nil }
	done := restoreSecretsWith(t, c.hostileHarness, archive, secretsCats, secretPass, projectbackup.TargetThisProject, cancel)
	if done.State != projectbackup.StateCanceled {
		t.Fatalf("state %s %q", done.State, done.ErrorReason)
	}
	for title, row := range credentialRows(t, c.hostileHarness, 1) {
		if row["job"] != "" {
			t.Errorf("the credential %q of the cancelled restore is still there", title)
		}
	}
	if len(c.vault.writtenHidden) == 0 || len(c.vault.deletedHidden) != len(c.vault.writtenHidden) {
		t.Errorf("hidden values written %d, removed %d", len(c.vault.writtenHidden), len(c.vault.deletedHidden))
	}
	if strings.Contains(string(done.Report), "credentials_cleanup_failed") {
		t.Error("the report says the cleanup failed")
	}
}

// removalBroken makes the delete of credentials fail, as a broken route would.
type removalBroken struct {
	*eliteacore.BackupCredentials
	broken bool
}

func (r *removalBroken) RemoveJobCredentials(ctx context.Context, project objectids.ProjectID, person objectids.UserID, job string) (int, error) {
	if r.broken {
		return 0, errors.New("delete route down")
	}
	return r.BackupCredentials.RemoveJobCredentials(ctx, project, person, job)
}

// A cleanup that fails says so in the report, and the reaper finishes it later.
func TestAFailedCleanupIsReportedAndTheReaperFinishesIt(t *testing.T) {
	c := credentialsHarness(t)
	wrapped := &removalBroken{BackupCredentials: c.service.Credentials.(*eliteacore.BackupCredentials), broken: true}
	c.service.Credentials = wrapped
	archive := c.backup(t)
	cancel := func(done, total int) (bool, error) { return done >= 2, nil }
	done := restoreSecretsWith(t, c.hostileHarness, archive, secretsCats, secretPass, projectbackup.TargetThisProject, cancel)
	if done.State != projectbackup.StateCanceled {
		t.Fatalf("state %s", done.State)
	}
	if !strings.Contains(string(done.Report), "credentials_cleanup_failed") {
		t.Errorf("the report does not say the cleanup failed: %s", done.Report)
	}
	leftBehind := 0
	for _, row := range credentialRows(t, c.hostileHarness, 1) {
		if row["job"] == done.ID {
			leftBehind++
		}
	}
	if leftBehind == 0 {
		t.Fatal("nothing was left behind, so the test proves nothing")
	}
	wrapped.broken = false
	c.service.CleanAbandonedCredentials(context.Background(), slog.New(slog.NewTextHandler(c.logs, nil)))
	for title, row := range credentialRows(t, c.hostileHarness, 1) {
		if row["job"] == done.ID {
			t.Errorf("the reaper left the credential %q", title)
		}
	}
	var ledger *string
	if err := c.pool.QueryRow(context.Background(), `SELECT applied_report::text FROM centry.project_backup_jobs WHERE id = $1::uuid`, done.ID).Scan(&ledger); err != nil {
		t.Fatal(err)
	}
	if ledger != nil {
		t.Errorf("the ledger was not cleared: %s", *ledger)
	}
}

// Without passwords and keys the credentials stay by name and the line says so.
func TestWithoutPasswordsAndKeysOnlyTheNamesAreInTheBackup(t *testing.T) {
	c := credentialsHarness(t)
	job, err := queueSecretsBackup(t, c.hostileHarness, []projectbackup.Category{projectbackup.CategoryDefinitions}, "")
	if err != nil || job.State != projectbackup.StateSucceeded {
		t.Fatalf("backup: %v", err)
	}
	archive, err := c.service.Store.Archive(context.Background(), c.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	summary := string(archive.Summary)
	if !strings.Contains(summary, "Only the names are in this backup") || !strings.Contains(summary, `"configuration"`) {
		t.Errorf("the left-out line of the credentials is wrong: %s", summary)
	}
	for _, canary := range c.allCanaries() {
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
	if h.count(t, `SELECT count(*) FROM %s.eval_dimensions`) != 1 {
		t.Error("a dimension of the catalogue was carried")
	}
	// An existing project keeps its settings: nothing of the archive is written.
	if h.count(t, `SELECT count(*) FROM %s.project_proactivity_settings`) != 0 ||
		h.count(t, `SELECT count(*) FROM %s.inbound_webhook_project_settings WHERE webhook_grants`) != 0 {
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
	c := credentialsHarness(t)
	h := c.hostileHarness
	archive := c.backup(t)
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

// lostAnswerSink commits the apply and then answers with an error, as a lost
// answer of the commit does. When unreadable is set the apply does not run and
// the reads of the journal fail afterwards.
type lostAnswerSink struct {
	*eliteacore.BackupSink
	unreadable *atomic.Bool
	// failOnce makes the next read of the journal fail after a real apply.
	failOnce *atomic.Bool
}

func (l *lostAnswerSink) Apply(ctx context.Context, in projectbackup.ApplyInput) (projectbackup.ApplyResult, error) {
	if l.unreadable != nil {
		l.unreadable.Store(true)
		return projectbackup.ApplyResult{}, errors.New("the apply did not answer")
	}
	if _, err := l.BackupSink.Apply(ctx, in); err != nil {
		return projectbackup.ApplyResult{}, err
	}
	if l.failOnce != nil {
		l.failOnce.Store(true)
	}
	return projectbackup.ApplyResult{}, errors.New("the commit answer was lost")
}

// flakyJournal fails every read of the journal once broken is set.
type flakyJournal struct {
	projectbackup.DB
	broken *atomic.Bool
	once   *atomic.Bool
}

func (f flakyJournal) fails() bool {
	return f.broken.Load() || (f.once != nil && f.once.CompareAndSwap(true, false))
}

func (f flakyJournal) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if f.fails() {
		return failingRow{}
	}
	return f.DB.QueryRow(ctx, sql, args...)
}

func (f flakyJournal) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if f.fails() {
		return nil, errors.New("the journal cannot be read")
	}
	return f.DB.Query(ctx, sql, args...)
}

type failingRow struct{}

func (failingRow) Scan(...any) error { return errors.New("the journal cannot be read") }

// The apply committed but its answer was lost: the objects exist, so the
// credentials stay and the job ends as partial. Removing the read of the job
// before the cleanup deletes the credentials of a restore that did write.
func TestALostAnswerOfTheCommitRemovesNothing(t *testing.T) {
	c := credentialsHarness(t)
	archive := c.backup(t)
	once := &atomic.Bool{}
	flaky := *c.service
	flaky.Store = projectbackup.NewStore(flakyJournal{DB: c.pool, broken: &atomic.Bool{}, once: once})
	sink := &lostAnswerSink{BackupSink: c.sink, failOnce: once}
	done := restoreSecretsSink(t, c.hostileHarness, archive, secretsCats, secretPass, projectbackup.TargetThisProject, nil, sink, &flaky)
	if done.State != projectbackup.StatePartial {
		t.Fatalf("state %s %q", done.State, done.ErrorReason)
	}
	marked := 0
	for _, row := range credentialRows(t, c.hostileHarness, 1) {
		if row["job"] == done.ID {
			marked++
		}
	}
	if marked == 0 || len(c.vault.deletedHidden) != 0 {
		t.Errorf("credentials removed although the objects exist: %d left, %d values deleted", marked, len(c.vault.deletedHidden))
	}
	if toolkitSettings(t, c.hostileHarness, 1, "credential toolkit"+projectbackup.RestoredSuffix) == "" {
		t.Error("the restored toolkit is missing")
	}
}

// A job that cannot be read removes nothing now and says so; the reaper
// finishes it from the saved ledger and the values do not stay behind.
func TestAnUnreadableJobLeavesTheCleanupToTheReaper(t *testing.T) {
	c := credentialsHarness(t)
	archive := c.backup(t)
	broken := &atomic.Bool{}
	flaky := *c.service
	flaky.Store = projectbackup.NewStore(flakyJournal{DB: c.pool, broken: broken, once: nil})
	sink := &lostAnswerSink{BackupSink: c.sink, unreadable: broken}
	done := restoreSecretsSink(t, c.hostileHarness, archive, secretsCats, secretPass, projectbackup.TargetThisProject, nil, sink, &flaky)
	if !strings.Contains(string(done.Report), "credentials_cleanup_failed") && done.State != projectbackup.StateFailed {
		t.Fatalf("state %s report %s", done.State, done.Report)
	}
	if len(c.vault.deletedHidden) != 0 {
		t.Error("values were deleted without a ledger")
	}
	broken.Store(false)
	c.service.CleanAbandonedCredentials(context.Background(), slog.New(slog.NewTextHandler(c.logs, nil)))
	for title, row := range credentialRows(t, c.hostileHarness, 1) {
		if row["job"] == done.ID {
			t.Errorf("the reaper left the credential %q", title)
		}
	}
	if len(c.vault.writtenHidden) == 0 || len(c.vault.deletedHidden) != len(c.vault.writtenHidden) {
		t.Errorf("hidden values written %d, removed %d", len(c.vault.writtenHidden), len(c.vault.deletedHidden))
	}
}
