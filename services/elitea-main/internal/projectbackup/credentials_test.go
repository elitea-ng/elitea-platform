package projectbackup

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ledgerDB takes the journal's writes of the ledger and nothing else.
type ledgerDB struct{ ledgers []string }

func (d *ledgerDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "applied_report") && len(args) > 1 {
		if text, ok := args[1].(string); ok {
			d.ledgers = append(d.ledgers, text)
		}
	}
	return pgconn.CommandTag{}, nil
}
func (d *ledgerDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("not used")
}
func (d *ledgerDB) QueryRow(context.Context, string, ...any) pgx.Row { return nil }

// fakeCredentialStore is the create route as the restore sees it: a title that
// is taken (any case) is refused, a type in refuse is refused as the route would.
type fakeCredentialStore struct {
	taken   map[string]string
	written []CredentialItem
	refuse  map[string]*CredentialRefused
	removed []string
	failRem bool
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
func (f *fakeCredentialStore) CreateCredential(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, jobID string, row CredentialItem) (CreatedCredential, error) {
	if refused, ok := f.refuse[row.Type]; ok {
		return CreatedCredential{}, refused
	}
	key := strings.ToLower(row.Title)
	if _, used := f.taken[key]; used {
		return CreatedCredential{}, &CredentialRefused{}
	}
	f.taken[key] = jobID
	f.written = append(f.written, row)
	return CreatedCredential{Title: row.Title}, nil
}
func (f *fakeCredentialStore) RemoveJobCredentials(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, jobID string) (int, error) {
	if f.failRem {
		return 0, errors.New("delete route down")
	}
	n := 0
	for key, owner := range f.taken {
		if owner == jobID {
			delete(f.taken, key)
			n++
		}
	}
	f.written = nil
	f.removed = append(f.removed, jobID)
	return n, nil
}

type fakeHiddenVault struct {
	rulesVault
	hidden  map[string]SecretItem
	hiddenR map[string]SecretItem
	deleted []string
}

func (f *fakeHiddenVault) ReadHidden(_ context.Context, _ objectids.ProjectID, names map[string]bool, yield func(SecretItem) error) error {
	for name, item := range f.hiddenR {
		if names[name] {
			if err := yield(item); err != nil {
				return err
			}
		}
	}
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
func (f *fakeHiddenVault) DeleteHidden(_ context.Context, _ objectids.ProjectID, names []string) error {
	for _, name := range names {
		delete(f.hidden, name)
		f.deleted = append(f.deleted, name)
	}
	return nil
}

const oldHidden = "0123456789abcdef0123456789abcdef"

func restoreOf(t *testing.T, s *Service, taken map[string]string, job string, rows []CredentialItem) (Definitions, CredentialOutcome) {
	t.Helper()
	file := SecretsFile{
		Credentials:   rows,
		HiddenSecrets: []SecretItem{{Name: oldHidden, Value: rulesCanary}},
	}
	defs := Definitions{Toolkits: []map[string]any{{"name": "t", "settings": map[string]any{
		"cfg": map[string]any{"elitea_title": "gh"}, "token": "{{secret." + oldHidden + "}}"}}}}
	out, err := s.restoreCredentials(context.Background(), objectids.ProjectIDFromTestNumber(2), objectids.UserIDFromTestNumber(1), job, &file, &defs)
	if err != nil {
		t.Fatal(err)
	}
	return defs, out
}

func ghRow() CredentialItem {
	return CredentialItem{Section: "credentials", Type: "github", Title: "gh", Data: map[string]any{"password": "{{secret." + oldHidden + "}}"}}
}

// Removing the case-insensitive comparison, or the suffix in the allowed form,
// makes a credential clash with "GH" or get a title that the credential rules
// refuse: this test fails then. The toolkit is bound to the title it now has.
func TestAClashOfTitlesIgnoresCaseUsesAnAllowedSuffixAndTheToolkitFollows(t *testing.T) {
	store := &fakeCredentialStore{taken: map[string]string{"gh": "", "gh_restored": ""}}
	vault := &fakeHiddenVault{hidden: map[string]SecretItem{}}
	s := &Service{Secrets: vault, Credentials: store, Store: NewStore(&ledgerDB{})}
	row := ghRow()
	row.Title = "GH"
	_, out := restoreOf(t, s, store.taken, "job-1", []CredentialItem{row})
	if out.Written != 1 || out.Titles["GH"] != "GH_restored_2" {
		t.Fatalf("outcome %+v", out)
	}
	// The toolkit that named the credential follows it to the title it has now.
	store2 := &fakeCredentialStore{taken: map[string]string{"gh": ""}}
	s2 := &Service{Secrets: &fakeHiddenVault{hidden: map[string]SecretItem{}}, Credentials: store2, Store: NewStore(&ledgerDB{})}
	defs, out2 := restoreOf(t, s2, store2.taken, "job-1", []CredentialItem{ghRow()})
	settings, _ := defs.Toolkits[0]["settings"].(map[string]any)
	if cfg, _ := settings["cfg"].(map[string]any); out2.Titles["gh"] != "gh_restored" || cfg["elitea_title"] != "gh_restored" {
		t.Errorf("toolkit %v outcome %+v", cfg, out2)
	}
}

// Removing the plain values (plainData) stores the reference of the source in the
// new row; removing the new names leaves the source's name in the toolkit.
func TestTheRowGetsItsValueInClearForTheRouteAndTheToolkitANewName(t *testing.T) {
	store := &fakeCredentialStore{taken: map[string]string{}}
	vault := &fakeHiddenVault{hidden: map[string]SecretItem{}}
	s := &Service{Secrets: vault, Credentials: store, Store: NewStore(&ledgerDB{})}
	defs, out := restoreOf(t, s, store.taken, "job-1", []CredentialItem{ghRow()})
	if out.Written != 1 || out.Titles["gh"] != "gh" {
		t.Fatalf("outcome %+v", out)
	}
	if got := store.written[0].Data["password"]; got != rulesCanary {
		t.Errorf("the route gets %v instead of the value", got)
	}
	if store.written[0].Meta[restoredByJobKey] != "job-1" {
		t.Errorf("the row is not marked with the job: %v", store.written[0].Meta)
	}
	settings, _ := defs.Toolkits[0]["settings"].(map[string]any)
	fresh := hiddenName("job-1", oldHidden)
	if settings["token"] != "{{secret."+fresh+"}}" || fresh == oldHidden {
		t.Errorf("the toolkit does not name the new secret: %v", settings["token"])
	}
	if item, ok := vault.hidden[fresh]; !ok || item.Value != rulesCanary || len(vault.hidden) != 1 {
		t.Errorf("hidden values: %v", vault.hidden)
	}
	if !out.Kept[fresh] || !out.Names[oldHidden] {
		t.Errorf("kept %v names %v", out.Kept, out.Names)
	}
}

// Removing the refusal counts makes a refused credential read as written, or
// fails the whole restore. A refusal for the person's rights is not a refusal for
// an invalid row, and the other rows still come.
func TestARowTheRouteRefusesIsLeftOutAndCountedByReason(t *testing.T) {
	store := &fakeCredentialStore{taken: map[string]string{}, refuse: map[string]*CredentialRefused{
		"guarded": {NotAllowed: true}, "broken": {},
	}}
	vault := &fakeHiddenVault{hidden: map[string]SecretItem{}}
	s := &Service{Secrets: vault, Credentials: store, Store: NewStore(&ledgerDB{})}
	rows := []CredentialItem{
		ghRow(),
		{Section: "credentials", Type: "guarded", Title: "g", Data: map[string]any{}},
		{Section: "credentials", Type: "broken", Title: "b", Data: map[string]any{}},
		{Section: "project_settings", Type: "github", Title: "other", Data: map[string]any{}},
		{Section: "credentials", Type: "service_prompt", Title: "text", Data: map[string]any{}},
		{Section: "credentials", Type: "github", Title: " ", Data: map[string]any{}},
	}
	_, out := restoreOf(t, s, store.taken, "job-1", rows)
	if out.Written != 1 || out.NotAllowed != 3 || out.NotValid != 2 {
		t.Errorf("outcome %+v", out)
	}
	if _, wrote := out.Titles["g"]; wrote {
		t.Error("a refused credential counts as written")
	}
}

// The ledger is saved before the first write, so a job that dies has told the
// cleanup what to remove. Removing the SaveLedger call fails this test.
func TestTheLedgerIsSavedBeforeAnythingIsWritten(t *testing.T) {
	db := &ledgerDB{}
	store := &fakeCredentialStore{taken: map[string]string{}}
	vault := &fakeHiddenVault{hidden: map[string]SecretItem{}}
	s := &Service{Secrets: vault, Credentials: store, Store: NewStore(db)}
	restoreOf(t, s, store.taken, "job-1", []CredentialItem{ghRow()})
	if len(db.ledgers) != 1 || !strings.Contains(db.ledgers[0], hiddenName("job-1", oldHidden)) || strings.Contains(db.ledgers[0], rulesCanary) {
		t.Errorf("ledger: %v", db.ledgers)
	}
}

// A try that did not finish is removed whole, and the retry writes the same
// titles again: no "_restored" copy of its own earlier rows. Removing the cleanup
// (removeJobCredentials) before the second try fails this test.
func TestARetryAfterAFailedTryMakesNoCopyOfItsOwnRows(t *testing.T) {
	store := &fakeCredentialStore{taken: map[string]string{}}
	vault := &fakeHiddenVault{hidden: map[string]SecretItem{}}
	s := &Service{Secrets: vault, Credentials: store, Store: NewStore(&ledgerDB{})}
	_, first := restoreOf(t, s, store.taken, "job-1", []CredentialItem{ghRow()})
	if first.Written != 1 {
		t.Fatalf("first: %+v", first)
	}
	// The job did not finish. A later try cleans up before it writes.
	led := ledger{Hidden: []string{hiddenName("job-1", oldHidden)}}
	if !s.removeJobCredentials(context.Background(), objectids.ProjectIDFromTestNumber(2), objectids.UserIDFromTestNumber(1), "job-1", led) {
		t.Fatal("cleanup failed")
	}
	if len(vault.hidden) != 0 || len(store.taken) != 0 {
		t.Fatalf("something stayed: %v %v", vault.hidden, store.taken)
	}
	_, second := restoreOf(t, s, store.taken, "job-1", []CredentialItem{ghRow()})
	if second.Written != 1 || second.Titles["gh"] != "gh" {
		t.Errorf("second: %+v", second)
	}
}

// A cleanup that cannot finish says so and keeps the ledger.
func TestAFailedCleanupSaysSo(t *testing.T) {
	store := &fakeCredentialStore{taken: map[string]string{}, failRem: true}
	s := &Service{Secrets: &fakeHiddenVault{hidden: map[string]SecretItem{}}, Credentials: store, Store: NewStore(&ledgerDB{})}
	if s.removeJobCredentials(context.Background(), objectids.ProjectIDFromTestNumber(2), objectids.UserIDFromTestNumber(1), "job-1", ledger{}) {
		t.Error("a failed cleanup reports success")
	}
}

// Removing restorableCredential lets a hand-made file write a platform text or a
// section that a backup never reads: this test fails then.
func TestAHandMadeFileCannotWriteAPlatformTextOrAnUnknownSection(t *testing.T) {
	store := &fakeCredentialStore{taken: map[string]string{}}
	s := &Service{Secrets: &fakeHiddenVault{hidden: map[string]SecretItem{}}, Credentials: store, Store: NewStore(&ledgerDB{})}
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
	if out.Written != 1 || out.NotAllowed != 4 || len(store.written) != 1 || store.written[0].Title != "fine" {
		t.Errorf("outcome %+v written %+v", out, store.written)
	}
}

// Only what a carried row or a secret field of a toolkit refers to is read from
// the vault; a reference in a prompt or another field carries nothing, and the
// platform's own names never travel. Removing the filter reads them all.
func TestOnlyReferencedHiddenValuesAreCarriedAndPlatformNamesNever(t *testing.T) {
	const (
		rowRef    = "1111111111111111111111111111111a"
		toolRef   = "2222222222222222222222222222222b"
		promptRef = "3333333333333333333333333333333c"
		otherRef  = "4444444444444444444444444444444d"
		unrelated = "5555555555555555555555555555555e"
		webhook   = "webhook__abc_0a1b2c3d__secret"
		workspace = "workspace_env_66666666666666666666666666666666"
		upper     = "7777777777777777777777777777777F"
	)
	vault := &fakeHiddenVault{hidden: map[string]SecretItem{}, hiddenR: map[string]SecretItem{}}
	for name, value := range map[string]string{rowRef: "v1", toolRef: "v2", promptRef: "v3", otherRef: "v4", unrelated: "v6", webhook: "v5", workspace: "v7", upper: "v8", "secrets_header_value": "v9"} {
		vault.hiddenR[name] = SecretItem{Name: name, Value: value}
	}
	creds := &readingStore{rows: []CredentialItem{{Section: "credentials", Type: "github", Title: "gh", Data: map[string]any{
		"password": "{{secret." + rowRef + "}}", "token": "{{secret." + webhook + "}}", "key": "{{secret." + workspace + "}}"}}}}
	// PlatformOwned knows nothing here: the allow rule alone keeps the names out.
	s := &Service{Secrets: vault, Credentials: creds, Store: NewStore(&ledgerDB{})}
	defs := Definitions{
		Toolkits: []map[string]any{{"name": "t", "settings": map[string]any{
			"api_key": "{{secret." + toolRef + "}}", "description": "see {{secret." + otherRef + "}}", "token": "{{secret." + upper + "}}", "secret": "{{secret." + workspace + "}}"}}},
		Applications: []map[string]any{{"name": "a", "instructions": "use {{secret." + promptRef + "}}"}},
	}
	var file SecretsFile
	size := 0
	if _, _, _, err := s.carryCredentials(context.Background(), objectids.ProjectIDFromTestNumber(1), &defs, &file, &size); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, item := range file.HiddenSecrets {
		got = append(got, item.Name)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{rowRef, toolRef}) {
		t.Errorf("carried %v", got)
	}
}

// A secret in a list is handled like one in a field: carried and exact gives
// the value, anything else is left out. Removing the list case keeps the text.
func TestAReferenceInAListIsReplacedOrLeftOut(t *testing.T) {
	values := map[string]SecretItem{oldHidden: {Name: oldHidden, Value: rulesCanary}}
	out := plainData(map[string]any{"scopes": []any{"read", "{{secret." + oldHidden + "}}", "{{secret.other}}", "a {{secret." + oldHidden + "}} b"}}, values)
	list, _ := out["scopes"].([]any)
	if len(list) != 2 || list[0] != "read" || list[1] != rulesCanary {
		t.Errorf("list %v", list)
	}
}

func TestACutTitleNeverSplitsACharacter(t *testing.T) {
	title := strings.Repeat("\u00e9", 130)
	got, renamed := freeTitle(title, map[string]string{strings.ToLower(title): ""}, nil)
	if !renamed || !utf8.ValidString(got) || len(got) > MaxCredentialTitle || !strings.HasSuffix(got, CredentialRestoredSuffix) {
		t.Errorf("%q %v", got, renamed)
	}
}

type readingStore struct{ rows []CredentialItem }

func (r *readingStore) ReadCredentials(context.Context, objectids.ProjectID) (CredentialRead, error) {
	return CredentialRead{Rows: r.rows}, nil
}
func (r *readingStore) TakenTitles(context.Context, objectids.ProjectID) (map[string]string, error) {
	return nil, nil
}
func (r *readingStore) CountCredentials(context.Context, objectids.ProjectID) (int, error) {
	return len(r.rows), nil
}
func (r *readingStore) CreateCredential(context.Context, objectids.ProjectID, objectids.UserID, string, CredentialItem) (CreatedCredential, error) {
	return CreatedCredential{}, errors.New("not used")
}
func (r *readingStore) RemoveJobCredentials(context.Context, objectids.ProjectID, objectids.UserID, string) (int, error) {
	return 0, nil
}

// ADR-0073: "Tools in requests" is a field of the data of a model credential, so a
// backup that carries the credential carries the setting, and the restore hands it to
// the create route, which checks it. A backup without Passwords and keys carries the
// names only, as for every other setting of a credential.
func TestAModelCredentialCarriesItsToolsInRequestsSetting(t *testing.T) {
	store := &fakeCredentialStore{taken: map[string]string{}}
	vault := &fakeHiddenVault{hidden: map[string]SecretItem{}}
	s := &Service{Secrets: vault, Credentials: store, Store: NewStore(&ledgerDB{})}
	row := CredentialItem{Section: "llm", Type: "llm_model", Title: "model", Data: map[string]any{"model_name": "m", "tools_in_requests": "send_all"}}
	_, out := restoreOf(t, s, store.taken, "job-1", []CredentialItem{row})
	if out.Written != 1 {
		t.Fatalf("outcome %+v", out)
	}
	if got := store.written[0].Data["tools_in_requests"]; got != "send_all" {
		t.Errorf("the route gets %v for tools_in_requests, want send_all", got)
	}
}
