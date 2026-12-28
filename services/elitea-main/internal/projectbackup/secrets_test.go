package projectbackup

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const (
	rulesCanary  = "RulesCanaryValueAlphaZ9x8y7"
	rulesCanaryB = "RulesCanaryValueBravoQ1w2e3"
)

type rulesVault struct {
	read    []SecretItem
	taken   map[string]bool
	written []SecretItem
	failure error
}

func (v *rulesVault) ReadSecrets(_ context.Context, _ objectids.ProjectID, yield func(SecretItem) error) ([]string, error) {
	for _, item := range v.read {
		if err := yield(item); err != nil {
			return nil, err
		}
	}
	return nil, v.failure
}
func (v *rulesVault) ExistingNames(context.Context, objectids.ProjectID) (map[string]bool, error) {
	return v.taken, nil
}
func (v *rulesVault) WriteSecrets(_ context.Context, _ objectids.ProjectID, items []SecretItem) (int, error) {
	if v.failure != nil {
		return 0, v.failure
	}
	v.written = append(v.written, items...)
	return len(items), nil
}

func list(hosts ...string) *[]string { return &hosts }

// Without the filter in buildSecrets the two names the platform reads itself
// travel in the archive; this test fails then.
func TestTheNamesThePlatformReadsItselfAreNeverCarriedIntoAnArchive(t *testing.T) {
	vault := &rulesVault{read: []SecretItem{
		{Name: "secrets_header_value", Value: rulesCanary},
		{Name: "context_manager", Value: rulesCanaryB},
		{Name: "api", Value: "v", AllowedHosts: list("api.example.com")},
	}}
	s := &Service{Secrets: vault}
	built, err := s.buildSecrets(context.Background(), objectids.ProjectIDFromTestNumber(1), nil)
	if err != nil || built.Count != 1 {
		t.Fatalf("count %d err %v", built.Count, err)
	}
	if strings.Contains(string(built.Data), rulesCanary) || strings.Contains(string(built.Data), rulesCanaryB) {
		t.Fatal("a reserved secret was carried")
	}
}

// Without the filter in restoreSecrets a crafted file writes the platform's own
// keys into the target; without the checks it writes a name or a list that the
// secrets page would refuse.
func TestARestoreWritesNoReservedNameNoBadNameAndNoBadList(t *testing.T) {
	vault := &rulesVault{taken: map[string]bool{"kept": true}}
	s := &Service{Secrets: vault}
	out, err := s.restoreSecrets(context.Background(), objectids.ProjectIDFromTestNumber(2), SecretsFile{Secrets: []SecretItem{
		{Name: "secrets_header_value", Value: rulesCanary},
		{Name: "context_manager", Value: rulesCanary},
		{Name: "bad name", Value: rulesCanary},
		{Name: "bad_list", Value: rulesCanary, AllowedHosts: list("https://x.example.com/path")},
		{Name: "kept", Value: rulesCanary},
		{Name: "no_list", Value: rulesCanaryB},
		{Name: "listed", Value: rulesCanaryB, AllowedHosts: list("API.Example.com.")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, item := range vault.written {
		names = append(names, item.Name)
	}
	if strings.Join(names, ",") != "no_list,listed" {
		t.Fatalf("written: %v", names)
	}
	if got := vault.written[1].AllowedHosts; got == nil || (*got)[0] != "api.example.com" {
		t.Fatalf("the list was not normalised: %v", got)
	}
	if out.Invalid != 2 || len(out.Existing) != 1 || len(out.HostsMissing) != 1 || out.HostsMissing[0] != "no_list" {
		t.Fatalf("outcome: %+v", out)
	}
}

// A failure of the vault answers with a fixed text: neither a name nor a value
// nor the text of the vault's own error is in it.
func TestAFailedSecretsWriteAndReadNameNothing(t *testing.T) {
	vault := &rulesVault{
		read:    []SecretItem{{Name: "api", Value: rulesCanary}},
		failure: errors.New("vault says: " + rulesCanary + " api"),
	}
	s := &Service{Secrets: vault}
	if _, err := s.buildSecrets(context.Background(), objectids.ProjectIDFromTestNumber(1), nil); err == nil || strings.Contains(err.Error(), rulesCanary) || strings.Contains(err.Error(), "api") {
		t.Fatalf("read error: %v", err)
	}
	_, err := s.restoreSecrets(context.Background(), objectids.ProjectIDFromTestNumber(2), SecretsFile{Secrets: []SecretItem{{Name: "api", Value: rulesCanary}}})
	if err == nil || strings.Contains(err.Error(), rulesCanary) || strings.Contains(err.Error(), "api") {
		t.Fatalf("write error: %v", err)
	}
}

// A manifest that was edited by hand cannot put a bad name or a bad list into the
// reconnect list: only valid names and normalised lists come through.
func TestTheReconnectListOfAFileKeepsOnlyValidNamesAndLists(t *testing.T) {
	var m Manifest
	m.Reconnect.EnterAgain = []string{"good_name", "../bad name"}
	m.Reconnect.SecretHosts = []SecretHostsLine{
		{Name: "good_name", Hosts: []string{"API.Example.com."}},
		{Name: "other", Hosts: []string{"https://x.example.com/path"}},
		{Name: "../bad name", Hosts: []string{"a.example.com"}},
	}
	again, hosts := reconnectFromManifest(m)
	if len(again) != 1 || again[0] != "good_name" {
		t.Errorf("enter again = %v", again)
	}
	if len(hosts) != 1 || hosts[0].Name != "good_name" || hosts[0].Hosts[0] != "api.example.com" {
		t.Errorf("secret hosts = %+v", hosts)
	}
}

type fakeCredentialStore struct {
	taken   map[string]string
	written []CredentialItem
}

func (f *fakeCredentialStore) ReadCredentials(context.Context, objectids.ProjectID) (CredentialRead, error) {
	return CredentialRead{}, nil
}
func (f *fakeCredentialStore) TakenTitles(context.Context, objectids.ProjectID) (map[string]string, error) {
	return f.taken, nil
}
func (f *fakeCredentialStore) CountCredentials(context.Context, objectids.ProjectID) (int, error) {
	return 0, nil
}
func (f *fakeCredentialStore) WriteCredentials(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, jobID string, rows []CredentialItem) (int, error) {
	written := 0
	for _, row := range rows {
		if _, used := f.taken[row.Title]; used {
			continue
		}
		f.taken[row.Title] = jobID
		f.written = append(f.written, row)
		written++
	}
	return written, nil
}

type fakeHiddenVault struct {
	rulesVault
	hidden map[string]SecretItem
}

func (f *fakeHiddenVault) ReadHidden(context.Context, objectids.ProjectID, map[string]bool, func(SecretItem) error) error {
	return nil
}
func (f *fakeHiddenVault) WriteHidden(_ context.Context, _ objectids.ProjectID, items []SecretItem) (int, error) {
	for _, item := range items {
		if _, used := f.hidden[item.Name]; !used {
			f.hidden[item.Name] = item
		}
	}
	return len(items), nil
}

// A repeat of the same job makes the same names and the same titles, so a row
// that the job wrote is its own and nothing is written twice; a title that
// another row holds gets a free one, and the toolkit that named it follows.
func TestARepeatOfARestoreMakesTheSameNamesAndWritesNothingTwice(t *testing.T) {
	const oldName = "0123456789abcdef0123456789abcdef"
	store := &fakeCredentialStore{taken: map[string]string{"gh": ""}}
	vault := &fakeHiddenVault{hidden: map[string]SecretItem{}}
	s := &Service{Secrets: vault, Credentials: store}
	person := objectids.UserIDFromTestNumber(1)
	run := func() (Definitions, CredentialOutcome) {
		file := SecretsFile{
			Credentials:   []CredentialItem{{Section: "credentials", Type: "github", Title: "gh", Data: map[string]any{"password": "{{secret." + oldName + "}}"}}},
			HiddenSecrets: []SecretItem{{Name: oldName, Value: rulesCanary}},
		}
		defs := Definitions{Toolkits: []map[string]any{{"name": "t", "settings": map[string]any{
			"cfg": map[string]any{"elitea_title": "gh"}, "key": "{{secret." + oldName + "}}"}}}}
		out, err := s.restoreCredentials(context.Background(), objectids.ProjectIDFromTestNumber(2), person, "job-1", &file, &defs)
		if err != nil {
			t.Fatal(err)
		}
		return defs, out
	}
	defs, first := run()
	if first.Written != 1 || len(store.written) != 1 || store.written[0].Title != "gh"+RestoredSuffix {
		t.Fatalf("first run: %+v %+v", first, store.written)
	}
	settings, _ := defs.Toolkits[0]["settings"].(map[string]any)
	cfg, _ := settings["cfg"].(map[string]any)
	if cfg["elitea_title"] != "gh"+RestoredSuffix {
		t.Errorf("the toolkit still names the old credential: %v", cfg)
	}
	fresh := hiddenName("job-1", oldName)
	if settings["key"] != "{{secret."+fresh+"}}" || fresh == oldName {
		t.Errorf("the toolkit does not name the new secret: %v", settings["key"])
	}
	if _, ok := vault.hidden[fresh]; !ok || len(vault.hidden) != 1 {
		t.Errorf("hidden values: %v", vault.hidden)
	}
	_, second := run()
	if second.Written != 0 || len(store.written) != 1 {
		t.Errorf("the repeat wrote again: %+v rows %d", second, len(store.written))
	}
}

// Removing restorableCredential lets a hand-made file write a row of a platform
// text type or of a section that a backup never reads: this test fails then.
func TestAHandMadeFileCannotWriteAPlatformTextOrAnUnknownSection(t *testing.T) {
	store := &fakeCredentialStore{taken: map[string]string{}}
	s := &Service{Secrets: &fakeHiddenVault{hidden: map[string]SecretItem{}}, Credentials: store}
	file := SecretsFile{Credentials: []CredentialItem{
		{Section: "credentials", Type: "github", Title: "fine", Data: map[string]any{}},
		{Section: "credentials", Type: " Service_Prompt ", Title: "text one", Data: map[string]any{}},
		{Section: "llm", Type: "ENVIRONMENT_SETTINGS", Title: "text two", Data: map[string]any{}},
		{Section: "project_settings", Type: "github", Title: "other section", Data: map[string]any{}},
		{Section: "", Type: "github", Title: "no section", Data: map[string]any{}},
	}}
	out, err := s.restoreCredentials(context.Background(), objectids.ProjectIDFromTestNumber(2), objectids.UserIDFromTestNumber(1), "job-2", &file, &Definitions{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Written != 1 || out.Invalid != 4 || len(store.written) != 1 || store.written[0].Title != "fine" {
		t.Errorf("outcome %+v written %+v", out, store.written)
	}
}
