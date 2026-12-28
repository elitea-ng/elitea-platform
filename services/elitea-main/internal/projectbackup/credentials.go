package projectbackup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"
)

// Saved credentials (issue 3920, passwords and keys). With the category chosen,
// the credentials of the project itself (provider keys, models, toolkit
// credentials) travel with their secret values, in the sealed entry only:
//
//   - a credential row is carried with the references ({{secret.NAME}}) that it
//     holds, and the values behind those references come in HiddenSecrets;
//   - a restore makes new names for the hidden values (from the job id, so a
//     repeat of the job makes the same ones) and a free title for each row;
//   - a toolkit that named a credential by its title is bound to the restored
//     row, never to the source's;
//   - nothing is called: a restore writes rows and values and starts no check,
//     no index run, no model call.
//
// What is never carried: credentials that the project only uses (shared from
// another project or the platform: they are not rows of this project), credentials
// that this project shares out, and the sign-in tokens of a person.

// MaxCredentials bounds the credentials of one backup.
const MaxCredentials = 2000

// restoredByJobKey is the meta key that marks a credential row as written by a
// restore job, so that a repeat of the job recognises its own rows.
const restoredByJobKey = "restored_by_job"

// CredentialItem is one saved credential of the project. Data holds the
// settings of the row as they are stored: values of password fields are
// references to hidden secrets.
type CredentialItem struct {
	Section  string         `json:"section"`
	Type     string         `json:"type"`
	Title    string         `json:"title"`
	Label    string         `json:"label,omitempty"`
	Data     map[string]any `json:"data"`
	Meta     map[string]any `json:"meta,omitempty"`
	StatusOK bool           `json:"status_ok"`
}

// CredentialRead is what a project holds: the rows that a backup carries, and
// the counts of what it leaves out of the table, with the reason.
type CredentialRead struct {
	Rows []CredentialItem
	// Shared are rows that the project shares out. Not carried.
	Shared int
	// TokensDropped are sign-in tokens cut out of the rows. Not carried.
	TokensDropped int
}

// CredentialStore is the part of the credentials store that a backup uses.
type CredentialStore interface {
	// ReadCredentials reads the rows of the project that a backup may carry.
	ReadCredentials(ctx context.Context, project objectids.ProjectID) (CredentialRead, error)
	// TakenTitles lists the titles in use in the target, lower case, each with
	// the id of the restore job that wrote it or "" when it is not from a restore.
	TakenTitles(ctx context.Context, project objectids.ProjectID) (map[string]string, error)
	// CountCredentials counts the rows of the project (for the left-out line of
	// a backup that does not carry passwords and keys).
	CountCredentials(ctx context.Context, project objectids.ProjectID) (int, error)
	// CreateCredential writes one credential for the person through the create
	// route of the credentials, with the values in clear in row.Data as a person
	// would send them. The row is marked with the job. A row that the route does
	// not accept returns a *CredentialRefused; any other error is a failure.
	CreateCredential(ctx context.Context, project objectids.ProjectID, person objectids.UserID, jobID string, row CredentialItem) (CreatedCredential, error)
	// RemoveJobCredentials removes the credentials that a job wrote (found by the
	// mark) through the delete route, for the person. It answers how many.
	RemoveJobCredentials(ctx context.Context, project objectids.ProjectID, person objectids.UserID, jobID string) (int, error)
}

// CreatedCredential is a credential that the create route wrote.
type CreatedCredential struct {
	Title    string
	StatusOK bool
}

// CredentialRefused says that the create route did not accept a credential.
// NotAllowed is true when the cause is the person's rights or a type that is not
// allowed here; false when the row is not valid.
type CredentialRefused struct{ NotAllowed bool }

func (e *CredentialRefused) Error() string { return "projectbackup: a credential was refused" }

// HiddenVault is the part of the vault that holds the values behind the
// references of the credentials. It is an optional part of SecretsVault.
type HiddenVault interface {
	// ReadHidden calls yield for each hidden secret whose name is in names.
	ReadHidden(ctx context.Context, project objectids.ProjectID, names map[string]bool, yield func(SecretItem) error) error
	// WriteHidden writes hidden secrets; a name that is taken is left alone.
	WriteHidden(ctx context.Context, project objectids.ProjectID, items []SecretItem) (int, error)
	// DeleteHidden removes hidden secrets by name.
	DeleteHidden(ctx context.Context, project objectids.ProjectID, names []string) error
}

// referencedNames lists the names in {{secret.NAME}} references of any JSON value.
func referencedNames(value any) map[string]bool {
	out := map[string]bool{}
	data, err := json.Marshal(value)
	if err != nil {
		return out
	}
	for _, name := range secretReferences(string(data)) {
		out[name] = true
	}
	return out
}

// carryCredentials adds the credentials and the hidden values behind them to
// the secrets file. size counts the bytes of the entry so far.
func (s *Service) carryCredentials(ctx context.Context, project objectids.ProjectID, defs *Definitions, file *SecretsFile, size *int) (carried int, left CredentialRead, hiddenCarried map[string]bool, err error) {
	hiddenCarried = map[string]bool{}
	hidden, ok := s.Secrets.(HiddenVault)
	if s.Credentials == nil || !ok {
		return 0, left, hiddenCarried, nil
	}
	read, err := s.Credentials.ReadCredentials(ctx, project)
	if err != nil {
		return 0, left, hiddenCarried, errSecretsRead
	}
	if len(read.Rows) > MaxCredentials {
		return 0, left, hiddenCarried, ErrLimits
	}
	names := map[string]bool{}
	for _, row := range read.Rows {
		*size += len(row.Title) + len(row.Type)
		if encoded, marshalErr := json.Marshal(row); marshalErr == nil {
			*size += len(encoded)
		}
		for name := range referencedNames(row.Data) {
			names[name] = true
		}
	}
	// A toolkit names a hidden value in a secret field of its settings (an
	// inline key): that value is carried the same way. A reference anywhere
	// else (a prompt, a description, another field) is text, and carries
	// nothing.
	for _, toolkit := range defs.Toolkits {
		for name := range secretFieldReferences(toolkit["settings"], 0) {
			names[name] = true
		}
	}
	for name := range names {
		if !carriableHiddenName(name) || reservedSecretNames[name] || (s.PlatformOwned != nil && s.PlatformOwned(name)) {
			delete(names, name)
		}
	}
	if *size > MaxSecretsBytes {
		return 0, left, hiddenCarried, ErrLimits
	}
	file.Credentials = read.Rows
	err = hidden.ReadHidden(ctx, project, names, func(item SecretItem) error {
		if !carriableHiddenName(item.Name) || reservedSecretNames[item.Name] || !names[item.Name] || (s.PlatformOwned != nil && s.PlatformOwned(item.Name)) {
			return nil
		}
		if len(file.HiddenSecrets) >= MaxSecretsCount {
			return ErrLimits
		}
		*size += len(item.Name) + len(item.Value)
		if *size > MaxSecretsBytes {
			return ErrLimits
		}
		file.HiddenSecrets = append(file.HiddenSecrets, item)
		hiddenCarried[item.Name] = true
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrLimits) {
			return 0, left, hiddenCarried, ErrLimits
		}
		return 0, left, hiddenCarried, errSecretsRead
	}
	sort.Slice(file.HiddenSecrets, func(i, j int) bool { return file.HiddenSecrets[i].Name < file.HiddenSecrets[j].Name })
	return len(read.Rows), read, hiddenCarried, nil
}

// carriableHiddenName is the ALLOW rule for hidden values: only a name of the
// form that the writers of credentials and toolkit fields make (32 lower-case
// hex characters, random) is ever carried. Every other name belongs to the
// platform (webhook signing, workspace environment, default models, tokens) or
// to a person's own secret, and is never read by a backup.
func carriableHiddenName(name string) bool {
	if len(name) != 32 {
		return false
	}
	for _, c := range name {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// hiddenName is the name that a restore gives to a hidden value. It depends on
// the job and the old name only, so a repeat of the job makes the same name.
func hiddenName(jobID, old string) string {
	sum := sha256.Sum256([]byte("elitea.project-restore/hidden/" + jobID + "/" + old))
	return hex.EncodeToString(sum[:16])
}

// CredentialRestoredSuffix is added to the title of a credential whose title is
// taken. It uses only characters that every title rule of the credentials accepts.
const CredentialRestoredSuffix = "_restored"

// MaxCredentialTitle bounds the title of a restored credential.
const MaxCredentialTitle = 256

// freeTitle gives a credential a title that no other credential holds. The
// comparison ignores case, like the create route's own unique title. A taken
// title gets "_restored", then "_restored_2", and so on: a form that the title
// rules of the credentials accept.
func freeTitle(title string, taken map[string]string, reserved map[string]bool) (string, bool) {
	free := func(candidate string) bool {
		key := strings.ToLower(candidate)
		_, used := taken[key]
		return !used && !reserved[key]
	}
	if free(title) {
		return title, false
	}
	for number := 1; number < 10000; number++ {
		suffix := CredentialRestoredSuffix
		if number > 1 {
			suffix = fmt.Sprintf("%s_%d", CredentialRestoredSuffix, number)
		}
		base := title
		if len(base)+len(suffix) > MaxCredentialTitle {
			cut := MaxCredentialTitle - len(suffix)
			for cut > 0 && !utf8.RuneStart(base[cut]) {
				cut--
			}
			base = base[:cut]
		}
		if candidate := base + suffix; free(candidate) {
			return candidate, true
		}
	}
	return title, false
}

// credentialTitles gives each credential whose title is taken a free one. The
// result holds the final title of every row, old to new, in the order of rows.
func credentialTitles(rows []CredentialItem, taken map[string]string) map[string]string {
	out := map[string]string{}
	reserved := map[string]bool{}
	for _, row := range rows {
		reserved[strings.ToLower(row.Title)] = true
	}
	for _, row := range rows {
		delete(reserved, strings.ToLower(row.Title))
		final, _ := freeTitle(row.Title, taken, reserved)
		reserved[strings.ToLower(final)] = true
		out[row.Title] = final
	}
	return out
}

// retitle writes the new titles into the references of the toolkits, so that a
// toolkit that named a credential names the restored one.
func retitle(value any, titles map[string]string, depth int) {
	if depth > maxScanDepth {
		return
	}
	switch typed := value.(type) {
	case map[string]any:
		if title, ok := typed["elitea_title"].(string); ok {
			if final, renamed := titles[title]; renamed {
				typed["elitea_title"] = final
			}
		}
		for _, child := range typed {
			retitle(child, titles, depth+1)
		}
	case []any:
		for _, child := range typed {
			retitle(child, titles, depth+1)
		}
	}
}

// renameReferences replaces {{secret.OLD}} by {{secret.NEW}} in any JSON value.
func renameReferences(value any, names map[string]string) (any, error) {
	if len(names) == 0 {
		return value, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, ErrUnreadable
	}
	text := string(data)
	for old, fresh := range names {
		text = strings.ReplaceAll(text, "{{secret."+old+"}}", "{{secret."+fresh+"}}")
	}
	var out any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return nil, ErrUnreadable
	}
	return out, nil
}

// CredentialOutcome is what a restore did with the credentials.
type CredentialOutcome struct {
	// Written counts the rows written; NotValid and NotAllowed the rows left out.
	Written    int
	NotValid   int
	NotAllowed int
	// Titles are the credentials that were written: old title to the title they
	// have now. Names are the old names of the secrets whose value was written,
	// and Kept the names now in the vault that toolkits may refer to.
	Titles map[string]string
	Names  map[string]bool
	Kept   map[string]bool
}

// ledger is what a restore job records before it writes the first credential, so
// that whatever it wrote can be removed again when the job does not finish.
type ledger struct {
	// Hidden are the vault names that the job writes for the values of toolkits.
	Hidden []string `json:"hidden,omitempty"`
}

const ledgerKey = "credential_ledger"

// restoreCredentials writes the credentials and the values behind them into the
// target, and prepares the definitions for them. It runs BEFORE the objects are
// written, so that the agents find their models. Every row goes through the
// create route of the credentials (see CredentialStore), so the rules of that
// route apply, and status_ok is whatever the route's own admission says; the file
// never decides it. A credential that the route refuses is left out and
// counted. Nothing is called outside the platform.
//
// The job writes a ledger first and marks every row, so that a job that does not
// finish can be cleaned up (removeJobCredentials) and a retry starts clean.
func (s *Service) restoreCredentials(ctx context.Context, target objectids.ProjectID, person objectids.UserID, jobID string, file *SecretsFile, defs *Definitions) (CredentialOutcome, error) {
	out := CredentialOutcome{Titles: map[string]string{}, Names: map[string]bool{}, Kept: map[string]bool{}}
	if len(file.Credentials) == 0 && len(file.HiddenSecrets) == 0 {
		return out, nil
	}
	hidden, ok := s.Secrets.(HiddenVault)
	if s.Credentials == nil || !ok {
		return out, errSecretsWrite
	}
	if len(file.Credentials) > MaxCredentials {
		return out, ErrUnreadable
	}
	// The values of the file, by their old name. A value that is not valid is
	// not used anywhere.
	values := map[string]SecretItem{}
	for _, item := range file.HiddenSecrets {
		if !centrysecrets.ValidSecretName(item.Name) || len(item.Value) > MaxSecretValueBytes {
			out.NotValid++
			continue
		}
		if item.AllowedHosts != nil {
			list, listErr := secrethosts.NormalizeList(*item.AllowedHosts)
			if listErr != nil {
				out.NotValid++
				continue
			}
			item.AllowedHosts = &list
		}
		values[item.Name] = item
	}
	// A value goes into the vault under a new name only when a toolkit refers
	// to it in a secret field. The credentials get their values in clear and the
	// route stores them itself.
	wanted := map[string]bool{}
	for _, toolkit := range defs.Toolkits {
		for name := range secretFieldReferences(toolkit["settings"], 0) {
			wanted[name] = true
		}
	}
	names := map[string]string{}
	var written []SecretItem
	for old, item := range values {
		if !wanted[old] {
			continue
		}
		fresh := hiddenName(jobID, old)
		names[old] = fresh
		item.Name = fresh
		written = append(written, item)
	}
	sort.Slice(written, func(i, j int) bool { return written[i].Name < written[j].Name })
	// Rows: only the ones that the file may carry, with a free title each.
	rows := make([]CredentialItem, 0, len(file.Credentials))
	seen := map[string]bool{}
	for _, row := range file.Credentials {
		row.Title = strings.TrimSpace(row.Title)
		key := strings.ToLower(row.Title)
		if row.Title == "" || len(row.Title) > MaxCredentialTitle || row.Type == "" || len(row.Type) > 128 || len(row.Section) > 128 || seen[key] || row.Data == nil {
			out.NotValid++
			continue
		}
		if !restorableCredential(row) {
			out.NotAllowed++
			continue
		}
		seen[key] = true
		rows = append(rows, row)
	}
	taken, err := s.Credentials.TakenTitles(ctx, target)
	if err != nil {
		return out, errSecretsWrite
	}
	titles := credentialTitles(rows, taken)
	// The ledger first: what the job is about to write is known to the cleanup.
	hiddenNames := make([]string, 0, len(written))
	for _, item := range written {
		hiddenNames = append(hiddenNames, item.Name)
	}
	if err := s.Store.SaveLedger(ctx, jobID, ledger{Hidden: hiddenNames}); err != nil {
		return out, errSecretsWrite
	}
	if len(written) > 0 {
		if _, err := hidden.WriteHidden(ctx, target, written); err != nil {
			return out, errSecretsWrite
		}
		for old, fresh := range names {
			out.Names[old] = true
			out.Kept[fresh] = true
		}
	}
	for _, row := range rows {
		final := titles[row.Title]
		item := row
		item.Title = final
		item.Data = plainData(row.Data, values)
		item.Meta = map[string]any{restoredByJobKey: jobID}
		created, err := s.Credentials.CreateCredential(ctx, target, person, jobID, item)
		var refused *CredentialRefused
		switch {
		case errors.As(err, &refused):
			if refused.NotAllowed {
				out.NotAllowed++
			} else {
				out.NotValid++
			}
			continue
		case err != nil:
			return out, errSecretsWrite
		}
		out.Written++
		if created.Title == "" {
			created.Title = final
		}
		out.Titles[row.Title] = created.Title
		for name := range referencedNames(row.Data) {
			if _, carried := values[name]; carried {
				out.Names[name] = true
			}
		}
	}
	// The definitions: the toolkits refer to the new names and the new titles of
	// what was written. What was not written stays as it is; the import drops it.
	if len(names) > 0 {
		renamed, renameErr := renameReferences(defs, names)
		if renameErr != nil {
			return out, renameErr
		}
		encoded, _ := json.Marshal(renamed)
		var back Definitions
		if json.Unmarshal(encoded, &back) != nil {
			return out, ErrUnreadable
		}
		*defs = back
	}
	changed := map[string]string{}
	for old, final := range out.Titles {
		if old != final {
			changed[old] = final
		}
	}
	for _, toolkit := range defs.Toolkits {
		retitle(toolkit["settings"], changed, 0)
	}
	return out, nil
}

// plainData gives the data of a row its values in clear: a field whose value is
// exactly one reference to a value of the file gets that value. A reference whose
// value the file does not hold is taken out, so that a text that looks like a
// reference is never stored as a value. The result is a copy.
func plainData(value map[string]any, values map[string]SecretItem) map[string]any {
	out, _ := plainValue(value, values, 0).(map[string]any)
	return out
}

func plainValue(value any, values map[string]SecretItem, depth int) any {
	if depth > maxScanDepth {
		return value
	}
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, child := range typed {
			if text, ok := child.(string); ok {
				if names := secretReferences(text); len(names) > 0 {
					if item, carried := values[names[0]]; carried && strings.TrimSpace(text) == "{{secret."+names[0]+"}}" {
						out[key] = item.Value
					}
					continue
				}
			}
			out[key] = plainValue(child, values, depth+1)
		}
		return out
	case []any:
		out := make([]any, 0, len(typed))
		for _, child := range typed {
			if text, ok := child.(string); ok {
				if names := secretReferences(text); len(names) > 0 {
					// A reference in a list is treated like one in a field: the
					// value when it is carried and exact, otherwise left out.
					if item, carried := values[names[0]]; carried && strings.TrimSpace(text) == "{{secret."+names[0]+"}}" {
						out = append(out, item.Value)
					}
					continue
				}
			}
			out = append(out, plainValue(child, values, depth+1))
		}
		return out
	}
	return value
}

// removeJobCredentials removes what a restore job wrote before the objects: its
// credentials (by the mark, through the delete route) and the values it put in
// the vault for toolkits (by the ledger). It answers whether everything is gone.
func (s *Service) removeJobCredentials(ctx context.Context, project objectids.ProjectID, person objectids.UserID, jobID string, led ledger) bool {
	clean := true
	if s.Credentials != nil {
		if _, err := s.Credentials.RemoveJobCredentials(ctx, project, person, jobID); err != nil {
			clean = false
		}
	}
	if hidden, ok := s.Secrets.(HiddenVault); ok && len(led.Hidden) > 0 {
		if err := hidden.DeleteHidden(ctx, project, led.Hidden); err != nil {
			clean = false
		}
	}
	if clean {
		_ = s.Store.ClearLedger(ctx, jobID)
	}
	return clean
}

// RestoredByJobKey is the meta key of a restored credential row.
func RestoredByJobKey() string { return restoredByJobKey }

// subtractWritten takes out of the reconnect list what this restore wrote: the
// credentials by their old title and the secrets by their old name. What it did
// not write stays on the list, for the person to enter or choose again.
func subtractWritten(rec *Reconnect, titles, names []string) {
	rec.Configurations = slices.DeleteFunc(rec.Configurations, func(c ConfigurationName) bool { return slices.Contains(titles, c.Title) })
	rec.SecretNames = slices.DeleteFunc(rec.SecretNames, func(name string) bool { return slices.Contains(names, name) })
}

// CredentialSections are the sections of the configuration table that hold
// credentials: provider keys, models, toolkit credentials, storage. The other
// sections hold settings of the project (egress list, execution settings,
// environment, prompts) and are not carried.
var CredentialSections = []string{
	"ai_credentials", "credentials", "llm", "embedding", "image_generation", "asr", "tts", "vectorstorage", "storage",
}

// platformTextTypes are the types of the configuration table that hold the
// texts of the platform. They need their own permission and a backup never
// carries them, so a file that names one is not honoured.
var platformTextTypes = []string{"service_prompt", "environment_settings"}

// restorableCredential says whether a row of a file may be written as a saved
// credential: its section is one that a backup reads and its type is not one of
// the platform texts. The file may have been edited by hand.
func restorableCredential(row CredentialItem) bool {
	if !slices.Contains(CredentialSections, strings.TrimSpace(row.Section)) {
		return false
	}
	kind := strings.ToLower(strings.TrimSpace(row.Type))
	return !slices.Contains(platformTextTypes, kind)
}

// secretFieldReferences lists the names in {{secret.NAME}} references that sit in
// a secret field (a key that names a password, a token or a key) of a settings
// value, at any depth. A reference in another field names nothing here.
func secretFieldReferences(value any, depth int) map[string]bool {
	out := map[string]bool{}
	if depth > maxScanDepth {
		return out
	}
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if text, ok := child.(string); ok {
				if credentialshape.IsSecretKey(key) {
					for _, name := range secretReferences(text) {
						out[name] = true
					}
				}
				continue
			}
			for name := range secretFieldReferences(child, depth+1) {
				out[name] = true
			}
		}
	case []any:
		for _, child := range typed {
			for name := range secretFieldReferences(child, depth+1) {
				out[name] = true
			}
		}
	}
	return out
}

// CleanAbandonedCredentials removes what restores that did not finish had
// written outside the transaction of their objects (the reaper of the ledger).
func (s *Service) CleanAbandonedCredentials(ctx context.Context, logger *slog.Logger) {
	jobs, err := s.Store.AbandonedLedgers(ctx, 20)
	if err != nil {
		logger.WarnContext(ctx, "project backup: list abandoned credentials failed", "error", err)
		return
	}
	for _, job := range jobs {
		project, projectOK := objectids.Param[objectids.ProjectID](job.Project)
		person, personOK := objectids.Param[objectids.UserID](job.CreatedBy)
		led, _ := ledgerOf(job)
		if !projectOK || !personOK {
			continue
		}
		if !s.removeJobCredentials(ctx, project, person, job.ID, led) {
			logger.WarnContext(ctx, "project backup: remove abandoned credentials failed", "job", job.ID)
		}
	}
}
