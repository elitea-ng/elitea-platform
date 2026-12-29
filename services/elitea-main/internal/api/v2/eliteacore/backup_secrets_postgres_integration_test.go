package eliteacore_test

// Passwords and keys in a project backup (issue 3920, step C). The rules are
// tested with a fake vault and a fake policy over the real journal and the real
// archive code. A canary value stands for each secret and for the passphrase;
// none of them may be found in a row, an audit event, a log line, a fault or an
// unencrypted byte, on the way through or when something fails.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

const (
	canarySecretA = "CanarySecretValueAlphaZ9x8y7"
	canarySecretB = "CanarySecretValueBravoQ1w2e3"
	canaryNoHost  = "CanarySecretValueNoHostK4r5t6"
	canaryHidden  = "CanarySecretValueHiddenM7n8b9"
	canaryExists  = "CanarySecretValueExistsP0o9i8"
	canaryTarget  = "CanaryTargetOwnValueDoNotTouch1"
	secretPass    = "a passphrase that is long enough 77"
)

type fakeVault struct {
	items  []projectbackup.SecretItem
	hidden []string
	// hostsOf are the lists of allowed hosts of secrets whose value is not carried.
	hostsOf   map[string][]string
	existing  map[string]bool
	written   []projectbackup.SecretItem
	readError error
	failWrite bool
	// hiddenValues are the values behind the references of saved credentials and
	// toolkits; writtenHidden is what a restore wrote.
	hiddenValues  []projectbackup.SecretItem
	writtenHidden []projectbackup.SecretItem
	deletedHidden []string
	hiddenReads   int
}

func (f *fakeVault) DeleteHidden(_ context.Context, _ objectids.ProjectID, names []string) error {
	f.deletedHidden = append(f.deletedHidden, names...)
	return nil
}

func (f *fakeVault) ReadHidden(_ context.Context, _ objectids.ProjectID, names map[string]bool, yield func(projectbackup.SecretItem) error) error {
	f.hiddenReads++
	for _, item := range f.hiddenValues {
		if names[item.Name] {
			if err := yield(item); err != nil {
				return err
			}
		}
	}
	return nil
}

func (f *fakeVault) WriteHidden(_ context.Context, _ objectids.ProjectID, items []projectbackup.SecretItem) (int, error) {
	f.writtenHidden = append(f.writtenHidden, items...)
	return len(items), nil
}

func (f *fakeVault) ReadSecrets(_ context.Context, _ objectids.ProjectID, yield func(projectbackup.SecretItem) error) ([]string, error) {
	if f.readError != nil {
		return nil, f.readError
	}
	for _, item := range f.items {
		if err := yield(item); err != nil {
			return nil, err
		}
	}
	return f.hidden, nil
}

func (f *fakeVault) HostsOf(_ context.Context, _ objectids.ProjectID, names []string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, name := range names {
		if list, ok := f.hostsOf[name]; ok {
			out[name] = list
		}
	}
	return out, nil
}

func (f *fakeVault) ExistingNames(context.Context, objectids.ProjectID) (map[string]bool, error) {
	out := map[string]bool{}
	for name := range f.existing {
		out[name] = true
	}
	return out, nil
}

func (f *fakeVault) WriteSecrets(_ context.Context, _ objectids.ProjectID, items []projectbackup.SecretItem) (int, error) {
	if f.failWrite {
		return 0, errors.New("vault write failed with " + canarySecretA)
	}
	f.written = append(f.written, items...)
	return len(items), nil
}

type fakePolicy struct {
	allow bool
	err   error
	may   bool
	// noRestore and noBackup take away the right of one use: the right to create
	// credentials in the target (restore) or to read them in the source (backup).
	noRestore bool
	noBackup  bool
}

func (p *fakePolicy) AllowSecrets(context.Context) (bool, error) { return p.allow, p.err }
func (p *fakePolicy) MayManageSecrets(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, use projectbackup.SecretsUse) (bool, error) {
	if (use == projectbackup.SecretsRestore && p.noRestore) || (use == projectbackup.SecretsBackup && p.noBackup) {
		return false, nil
	}
	return p.may, nil
}

func hosts(list ...string) *[]string { return &list }

func secretsHarness(t *testing.T) (*hostileHarness, *fakeVault, *fakePolicy, *bytes.Buffer) {
	t.Helper()
	h := newHostileHarness(t)
	vault := &fakeVault{
		items: []projectbackup.SecretItem{
			{Name: "api_a", Value: canarySecretA, AllowedHosts: hosts("api.example.invalid")},
			{Name: "api_b", Value: canarySecretB, AllowedHosts: hosts("b.example.invalid", "c.example.invalid")},
			{Name: "no_hosts", Value: canaryNoHost},
			{Name: "already_there", Value: canaryExists, AllowedHosts: hosts()},
		},
		hidden:   []string{"hidden_one"},
		hostsOf:  map[string][]string{"hidden_one": {"hidden.example.invalid"}},
		existing: map[string]bool{"already_there": true},
	}
	policy := &fakePolicy{allow: true, may: true}
	var logs bytes.Buffer
	h.service.Secrets, h.service.SecretsPolicy = vault, policy
	h.service.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	return h, vault, policy, &logs
}

// queueSecretsBackup queues and runs one backup job and returns its row.
func queueSecretsBackup(t *testing.T, h *hostileHarness, categories []projectbackup.Category, passphrase string) (projectbackup.Job, error) {
	t.Helper()
	ctx := context.Background()
	in := projectbackup.NewJob{
		ID: uuid.NewString(), Project: h.source, Kind: projectbackup.KindBackup, CreatedBy: importLinkPrincipal.String(), Categories: categories,
	}
	if passphrase != "" {
		key, err := projectbackup.NewKey(passphrase, projectbackup.KDFParams{Time: 1, MemoryKiB: 1024, Threads: 1})
		if err != nil {
			t.Fatal(err)
		}
		in.Encrypted = true
		in.SealedKey = plainSealer{}.Seal(key.Marshal(), projectbackup.SealAAD(in.ID))
	}
	if _, err := h.service.Store.CreateJob(ctx, in); err != nil {
		t.Fatalf("queue: %v", err)
	}
	job, ok, err := h.service.Store.Claim(ctx, "test-worker", projectbackup.LeaseFor)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	runErr := h.service.RunBackup(ctx, job, nil)
	done, err := h.service.Store.Job(ctx, h.source, in.ID)
	if err != nil {
		t.Fatal(err)
	}
	return done, runErr
}

// leaks lists every place that holds a secret value, a passphrase or a key.
func (h *hostileHarness) leaks(t *testing.T, logs *bytes.Buffer, canaries ...string) []string {
	t.Helper()
	var places []string
	var rows []string
	for _, query := range []string{
		`SELECT coalesce(string_agg(j::text, E'\n'), '') FROM centry.project_backup_jobs j`,
		`SELECT coalesce(string_agg(a::text, E'\n'), '') FROM centry.project_backup_archives a`,
	} {
		var text string
		if err := h.pool.QueryRow(context.Background(), query).Scan(&text); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, text)
	}
	if audit, ok := h.service.Audit.(*recordingAudit); ok {
		rows = append(rows, strings.Join(audit.events, "\n"))
	}
	rows = append(rows, logs.String())
	for _, text := range rows {
		for _, canary := range canaries {
			if strings.Contains(text, canary) {
				places = append(places, canary)
			}
		}
	}
	return places
}

func allCanaries() []string {
	return []string{canarySecretA, canarySecretB, canaryNoHost, canaryHidden, canaryExists, secretPass}
}

// Removing the encryption of the archive, or the scrub-free secrets entry, makes
// the values readable in the stored bytes: this test fails then.
func TestSecretsGoOnlyIntoTheEncryptedArchiveAndComeBackWithTheirHosts(t *testing.T) {
	h, vault, _, logs := secretsHarness(t)
	ctx := context.Background()
	cats := []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}
	job, err := queueSecretsBackup(t, h, cats, secretPass)
	if err != nil || job.State != projectbackup.StateSucceeded || job.ArchiveID == nil {
		t.Fatalf("backup: %v %+v", err, job)
	}
	archive, err := h.service.Store.Archive(ctx, h.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	raw := h.blobs.data[h.source+"/"+archive.ObjectKey]
	for _, canary := range allCanaries() {
		if bytes.Contains(raw, []byte(canary)) {
			t.Errorf("the stored archive holds %q in clear", canary)
		}
	}
	if !projectbackup.IsSealed(raw) {
		t.Fatal("an archive with secrets is not encrypted")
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
	if !opened.Manifest.Included(projectbackup.CategorySecrets) || opened.Manifest.Count(projectbackup.CategorySecrets) != 4 {
		t.Errorf("the manifest does not list the secrets: %+v", opened.Manifest.Categories)
	}
	data, err := opened.Reader.ReadAll(projectbackup.SecretsName, projectbackup.MaxSecretsBytes)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(canarySecretA)) || !bytes.Contains(data, []byte("api.example.invalid")) {
		t.Error("the decrypted secrets entry lacks a value or its list of hosts")
	}
	if bytes.Contains(data, []byte(canaryHidden)) {
		t.Error("a hidden value was carried")
	}
	// The definitions entry never holds a secret value.
	defs, err := opened.Reader.ReadAll(projectbackup.DefinitionsName, projectbackup.MaxDefinitionsBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, canary := range allCanaries() {
		if bytes.Contains(defs, []byte(canary)) {
			t.Errorf("definitions.json holds %q", canary)
		}
	}
	if place := h.leaks(t, logs, allCanaries()...); len(place) > 0 {
		t.Errorf("a secret or the passphrase is in a row, an audit event or a log: %v", place)
	}
	reconnect := string(archive.Summary)
	if !strings.Contains(reconnect, "hidden_one") {
		t.Errorf("the hidden name is not listed as enter again: %s", reconnect)
	}

	// A secret that is listed for reconnecting shows its list of allowed hosts:
	// the value is not in the file, the list must not be lost.
	if !strings.Contains(reconnect, "hidden.example.invalid") {
		t.Errorf("the list of allowed hosts of the hidden secret is not in the reconnect list: %s", reconnect)
	}

	// Restore into project 2 (a project that the restore made): an existing name
	// is kept, a missing list is named, the lists travel with the values.
	vault.existing = map[string]bool{"already_there": true}
	done := restoreSecrets(t, h, archive, cats, secretPass)
	if done.State != projectbackup.StateSucceeded {
		t.Fatalf("restore: state %s reason %q", done.State, done.ErrorReason)
	}
	written := map[string]projectbackup.SecretItem{}
	for _, item := range vault.written {
		written[item.Name] = item
	}
	if len(written) != 3 {
		t.Fatalf("written %d secrets, want 3 (api_a, api_b, no_hosts): %v", len(written), vault.written)
	}
	if _, kept := written["already_there"]; kept {
		t.Error("a secret that the target holds was written over")
	}
	if got := written["api_b"].AllowedHosts; got == nil || len(*got) != 2 || (*got)[0] != "b.example.invalid" {
		t.Errorf("the list of allowed hosts did not travel with the value: %v", got)
	}
	if written["no_hosts"].AllowedHosts != nil {
		t.Error("a missing list was turned into a list")
	}
	report := string(done.Report)
	if !strings.Contains(report, "hidden.example.invalid") || !strings.Contains(report, "secret_hosts") {
		t.Errorf("the restore report does not show the list of allowed hosts of the hidden secret: %s", report)
	}
	if !strings.Contains(report, "no_hosts") || !strings.Contains(report, "hosts_missing") || !strings.Contains(report, "secrets_kept") {
		t.Errorf("the restore does not name the missing list and the kept secret: %s", report)
	}
	if place := h.leaks(t, logs, allCanaries()...); len(place) > 0 {
		t.Errorf("after the restore a secret or the passphrase is in a row, an audit event or a log: %v", place)
	}
}

// restoreSecrets queues and runs a restore of a backup of project 1 into project 2.
func restoreSecrets(t *testing.T, h *hostileHarness, archive projectbackup.Archive, cats []projectbackup.Category, passphrase string) projectbackup.Job {
	t.Helper()
	return restoreSecretsInto(t, h, archive, cats, passphrase, projectbackup.TargetNewProject)
}

// restoreSecretsInto restores into a new project (project 2) or into the project
// of the backup itself.
func restoreSecretsInto(t *testing.T, h *hostileHarness, archive projectbackup.Archive, cats []projectbackup.Category, passphrase string, mode string) projectbackup.Job {
	t.Helper()
	return restoreSecretsWith(t, h, archive, cats, passphrase, mode, nil)
}

// restoreSecretsWith is restoreSecretsInto with the check of the runner, which
// can cancel the job at a step.
func restoreSecretsWith(t *testing.T, h *hostileHarness, archive projectbackup.Archive, cats []projectbackup.Category, passphrase string, mode string, check func(int, int) (bool, error)) projectbackup.Job {
	t.Helper()
	return restoreSecretsSink(t, h, archive, cats, passphrase, mode, check, h.sink, h.service)
}

// restoreSecretsSink runs the restore with a given sink and a given service (a
// copy with another store, for example).
func restoreSecretsSink(t *testing.T, h *hostileHarness, archive projectbackup.Archive, cats []projectbackup.Category, passphrase string, mode string, check func(int, int) (bool, error), sink projectbackup.Sink, service *projectbackup.Service) projectbackup.Job {
	t.Helper()
	ctx := context.Background()
	id := uuid.NewString()
	in := projectbackup.NewJob{
		ID: id, Project: h.source, Kind: projectbackup.KindRestore, CreatedBy: importLinkPrincipal.String(), Categories: cats,
		ArchiveID: archive.ID, TargetMode: mode, TargetName: "copy", TargetProject: projectOf(2).String(),
	}
	if mode == projectbackup.TargetThisProject {
		in.TargetName, in.TargetProject = "", ""
	}
	if archive.Encrypted {
		key, err := h.service.KeyFor(ctx, h.source, archive, passphrase)
		if err != nil {
			t.Fatal(err)
		}
		in.Encrypted = true
		in.SealedKey = plainSealer{}.Seal(key.Marshal(), projectbackup.SealAAD(id))
	}
	if _, err := h.service.Store.CreateJob(ctx, in); err != nil {
		t.Fatalf("queue restore: %v", err)
	}
	job, ok, err := h.service.Store.Claim(ctx, "test-worker", projectbackup.LeaseFor)
	if err != nil || !ok {
		t.Fatalf("claim restore: %v %v", ok, err)
	}
	_ = service.RunRestore(ctx, sink, job, archive, check)
	done, err := h.service.Store.Job(ctx, h.source, id)
	if err != nil {
		t.Fatal(err)
	}
	return done
}

// Removing the read of the setting at the start of the job lets a backup with
// secrets run while the platform says no: this test fails then.
func TestBackupWithSecretsIsRefusedWhenThePlatformSaysNoOrCannotBeRead(t *testing.T) {
	for name, policy := range map[string]*fakePolicy{
		"off":        {allow: false, may: true},
		"unreadable": {allow: true, may: true, err: errors.New("database down")},
		"no right":   {allow: true, may: false},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, p, logs := secretsHarness(t)
			*p = *policy
			job, err := queueSecretsBackup(t, h, []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}, secretPass)
			if err == nil || job.State != projectbackup.StateFailed || job.ErrorReason != "secrets_not_allowed" {
				t.Fatalf("got state %s reason %q err %v", job.State, job.ErrorReason, err)
			}
			if job.ArchiveID != nil {
				t.Error("a refused backup left an archive")
			}
			if place := h.leaks(t, logs, allCanaries()...); len(place) > 0 {
				t.Errorf("a failed backup leaks %v", place)
			}
		})
	}
}

// Removing the encrypted check lets secrets into a plain archive.
func TestBackupWithSecretsNeedsAPassphrase(t *testing.T) {
	h, _, _, _ := secretsHarness(t)
	job, err := queueSecretsBackup(t, h, []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}, "")
	if err == nil || job.State != projectbackup.StateFailed || job.ErrorReason != "passphrase_required" {
		t.Fatalf("got state %s reason %q err %v", job.State, job.ErrorReason, err)
	}
}

// Removing the read of the setting at the start of a restore lets values be
// written while the platform says no.
func TestRestoreOfSecretsIsRefusedWhenThePlatformNowSaysNo(t *testing.T) {
	h, vault, policy, logs := secretsHarness(t)
	ctx := context.Background()
	cats := []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}
	job, err := queueSecretsBackup(t, h, cats, secretPass)
	if err != nil || job.ArchiveID == nil {
		t.Fatalf("backup: %v", err)
	}
	archive, err := h.service.Store.Archive(ctx, h.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	policy.allow = false
	done := restoreSecrets(t, h, archive, cats, secretPass)
	if done.State != projectbackup.StateFailed || done.ErrorReason != "secrets_not_allowed" {
		t.Fatalf("got state %s reason %q", done.State, done.ErrorReason)
	}
	if len(vault.written) != 0 {
		t.Error("a value was written although the platform said no")
	}
	if place := h.leaks(t, logs, allCanaries()...); len(place) > 0 {
		t.Errorf("a refused restore leaks %v", place)
	}
}

// A failed write of the secrets takes the made project away and leaks nothing.
func TestAFailedWriteOfSecretsLeavesNothingAndLeaksNothing(t *testing.T) {
	h, vault, _, logs := secretsHarness(t)
	ctx := context.Background()
	cats := []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}
	job, err := queueSecretsBackup(t, h, cats, secretPass)
	if err != nil || job.ArchiveID == nil {
		t.Fatalf("backup: %v", err)
	}
	archive, err := h.service.Store.Archive(ctx, h.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	vault.failWrite = true
	done := restoreSecrets(t, h, archive, cats, secretPass)
	// The objects were written in their own transaction, so the job ends as
	// "restored, but these parts failed": never as a plain failure, and the
	// report names the part.
	if done.State != projectbackup.StatePartial || done.ErrorReason != "restore_incomplete" {
		t.Fatalf("got state %s reason %q", done.State, done.ErrorReason)
	}
	if done.AppliedAt == nil || !strings.Contains(string(done.Report), "failed_parts") {
		t.Errorf("the report does not name the failed part: %v", done.Report)
	}
	if place := h.leaks(t, logs, allCanaries()...); len(place) > 0 {
		t.Errorf("a failed write leaks %v", place)
	}
}

// A vault that fails while reading ends the backup without a value anywhere.
func TestAFailedReadOfSecretsLeaksNothing(t *testing.T) {
	h, vault, _, logs := secretsHarness(t)
	vault.readError = errors.New("read failed near " + canarySecretB)
	job, err := queueSecretsBackup(t, h, []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}, secretPass)
	if err == nil || job.State != projectbackup.StateFailed {
		t.Fatalf("got state %s err %v", job.State, err)
	}
	if place := h.leaks(t, logs, allCanaries()...); len(place) > 0 {
		t.Errorf("a failed read leaks %v", place)
	}
}

// A restore that was applied and whose worker then died is taken again: it
// writes the objects no second time, and it does the part that failed. Without
// the marker in the transaction of the objects, the second run applies again
// and the project holds every object twice (" (restored)" copies).
func TestARestoreTakenAgainAfterTheApplyDoesNotApplyTwice(t *testing.T) {
	h, vault, _, _ := secretsHarness(t)
	ctx := context.Background()
	cats := []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}
	job, err := queueSecretsBackup(t, h, cats, secretPass)
	if err != nil || job.ArchiveID == nil {
		t.Fatalf("backup: %v", err)
	}
	archive, err := h.service.Store.Archive(ctx, h.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	vault.failWrite = true
	first := restoreSecrets(t, h, archive, cats, secretPass)
	if first.State != projectbackup.StatePartial || first.AppliedAt == nil {
		t.Fatalf("first run: state %s, applied %v", first.State, first.AppliedAt)
	}
	before := h.count(t, `SELECT count(*) FROM %s.applications`)
	if before == 0 {
		t.Fatal("the restore wrote no application")
	}
	// The worker died after the apply: the job is queued again with its marker
	// and the sealed key that a job that never finished still holds.
	key, err := h.service.KeyFor(ctx, h.source, archive, secretPass)
	if err != nil {
		t.Fatal(err)
	}
	sealed := plainSealer{}.Seal(key.Marshal(), projectbackup.SealAAD(first.ID))
	if _, err := h.pool.Exec(ctx, `UPDATE centry.project_backup_jobs SET state = 'queued', lease_owner = NULL, lease_until = NULL,
		finished_at = NULL, error_reason = NULL, sealed_key = $2 WHERE id = $1`, first.ID, sealed); err != nil {
		t.Fatal(err)
	}
	vault.failWrite = false
	again, ok, err := h.service.Store.Claim(ctx, "test-worker", projectbackup.LeaseFor)
	if err != nil || !ok || again.AppliedAt == nil {
		t.Fatalf("claim again: %v %v %+v", ok, err, again)
	}
	_ = h.service.RunRestore(ctx, h.sink, again, archive, nil)
	done, err := h.service.Store.Job(ctx, h.source, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != projectbackup.StateSucceeded {
		t.Fatalf("second run ended %s (%s)", done.State, done.ErrorReason)
	}
	if after := h.count(t, `SELECT count(*) FROM %s.applications`); after != before {
		t.Errorf("applications: %d before the retry, %d after: the retry applied again", before, after)
	}
	if len(vault.written) == 0 {
		t.Error("the retry did not write the secrets")
	}
}

type refusingAuthority struct{ asked int }

func (r *refusingAuthority) StillMay(context.Context, projectbackup.Job) error {
	r.asked++
	return projectbackup.ErrNoLongerAllowed
}

// The right is lost between the request and the start: nothing is written.
// Without the check on the claim the objects are written for a person who may
// no longer restore.
func TestARestoreOfAPersonWhoLostTheRightWritesNothing(t *testing.T) {
	h, vault, _, _ := secretsHarness(t)
	ctx := context.Background()
	cats := []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}
	job, err := queueSecretsBackup(t, h, cats, secretPass)
	if err != nil || job.ArchiveID == nil {
		t.Fatalf("backup: %v", err)
	}
	archive, err := h.service.Store.Archive(ctx, h.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	authority := &refusingAuthority{}
	h.service.Authority = authority
	done := restoreSecrets(t, h, archive, cats, secretPass)
	if authority.asked == 0 {
		t.Fatal("the authority was not asked")
	}
	if done.State != projectbackup.StateFailed || done.ErrorReason != "no_longer_allowed" || done.AppliedAt != nil {
		t.Fatalf("state %s reason %q applied %v", done.State, done.ErrorReason, done.AppliedAt)
	}
	if n := h.count(t, `SELECT count(*) FROM %s.applications`); n != 0 {
		t.Errorf("%d applications were written", n)
	}
	if len(vault.written) != 0 {
		t.Error("secrets were written")
	}
}

// The right is lost AFTER the objects were written (a crash, then a retry): the
// objects stay, the job ends as partial, and no secret and no member is
// written. Without the check on every claim the retry writes the secrets.
func TestARetryOfAPersonWhoLostTheRightWritesNoSecret(t *testing.T) {
	h, vault, _, _ := secretsHarness(t)
	ctx := context.Background()
	cats := []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}
	job, err := queueSecretsBackup(t, h, cats, secretPass)
	if err != nil || job.ArchiveID == nil {
		t.Fatalf("backup: %v", err)
	}
	archive, err := h.service.Store.Archive(ctx, h.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	vault.failWrite = true
	first := restoreSecrets(t, h, archive, cats, secretPass)
	if first.State != projectbackup.StatePartial {
		t.Fatalf("first run: %s", first.State)
	}
	key, err := h.service.KeyFor(ctx, h.source, archive, secretPass)
	if err != nil {
		t.Fatal(err)
	}
	sealed := plainSealer{}.Seal(key.Marshal(), projectbackup.SealAAD(first.ID))
	if _, err := h.pool.Exec(ctx, `UPDATE centry.project_backup_jobs SET state = 'queued', lease_owner = NULL, lease_until = NULL,
		finished_at = NULL, error_reason = NULL, sealed_key = $2 WHERE id = $1`, first.ID, sealed); err != nil {
		t.Fatal(err)
	}
	vault.failWrite = false
	h.service.Authority = &refusingAuthority{}
	again, ok, err := h.service.Store.Claim(ctx, "test-worker", projectbackup.LeaseFor)
	if err != nil || !ok {
		t.Fatalf("claim again: %v %v", ok, err)
	}
	_ = h.service.RunRestore(ctx, h.sink, again, archive, nil)
	done, err := h.service.Store.Job(ctx, h.source, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != projectbackup.StatePartial || !strings.Contains(string(done.Report), "backup.no_longer_allowed") {
		t.Fatalf("state %s, report %s", done.State, done.Report)
	}
	if len(vault.written) != 0 {
		t.Error("a secret was written for a person who lost the right")
	}
	if n := h.count(t, `SELECT count(*) FROM %s.applications`); n == 0 {
		t.Error("the objects of the first step were removed")
	}
}

// The preview counts the secrets of the archive (a number, never a name or a
// value), so the table says "Secrets" next to the agents. Without the row the
// person is not told that secrets are in the file.
func TestThePreviewCountsTheSecretsOfTheArchive(t *testing.T) {
	h, _, _, _ := secretsHarness(t)
	ctx := context.Background()
	cats := []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategorySecrets}
	job, err := queueSecretsBackup(t, h, cats, secretPass)
	if err != nil || job.ArchiveID == nil {
		t.Fatalf("backup: %v", err)
	}
	archive, err := h.service.Store.Archive(ctx, h.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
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
	plan, err := h.service.Preview(ctx, h.sink, opened, projectOf(2), importLinkPrincipal)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	var secrets int
	for _, object := range plan.Objects {
		if object.Type == "secret" {
			secrets = object.Create
		}
	}
	if secrets == 0 {
		t.Errorf("the preview has no secrets row: %+v", plan.Objects)
	}
}
