package projectbackup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
	// TakenTitles lists the titles in use in the target, each with the id of
	// the restore job that wrote it, or "" when it is not from a restore.
	TakenTitles(ctx context.Context, project objectids.ProjectID) (map[string]string, error)
	// CountCredentials counts the rows of the project (for the left-out line of
	// a backup that does not carry passwords and keys).
	CountCredentials(ctx context.Context, project objectids.ProjectID) (int, error)
	// WriteCredentials writes the rows that are not there yet, as unchecked
	// rows, owned by the person. A title that is taken is left alone.
	WriteCredentials(ctx context.Context, project objectids.ProjectID, person objectids.UserID, jobID string, rows []CredentialItem) (int, error)
}

// HiddenVault is the part of the vault that holds the values behind the
// references of the credentials. It is an optional part of SecretsVault.
type HiddenVault interface {
	// ReadHidden calls yield for each hidden secret whose name is in names.
	ReadHidden(ctx context.Context, project objectids.ProjectID, names map[string]bool, yield func(SecretItem) error) error
	// WriteHidden writes hidden secrets; a name that is taken is left alone.
	WriteHidden(ctx context.Context, project objectids.ProjectID, items []SecretItem) (int, error)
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
	// The toolkits and agents name hidden values too (an inline key of a
	// toolkit): they are carried the same way.
	for name := range referencedNames(defs) {
		names[name] = true
	}
	if *size > MaxSecretsBytes {
		return 0, left, hiddenCarried, ErrLimits
	}
	file.Credentials = read.Rows
	err = hidden.ReadHidden(ctx, project, names, func(item SecretItem) error {
		if reservedSecretNames[item.Name] {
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

// hiddenName is the name that a restore gives to a hidden value. It depends on
// the job and the old name only, so a repeat of the job makes the same name.
func hiddenName(jobID, old string) string {
	sum := sha256.Sum256([]byte("elitea.project-restore/hidden/" + jobID + "/" + old))
	return hex.EncodeToString(sum[:16])
}

func freeTitle(title string, taken map[string]string, jobID string, reserved map[string]bool) (string, bool) {
	free := func(candidate string) bool {
		owner, used := taken[candidate]
		return (!used || owner == jobID) && !reserved[candidate]
	}
	if _, used := taken[title]; !used || taken[title] == jobID {
		return title, false
	}
	for number := 1; number < 10000; number++ {
		candidate := title + RestoredSuffix
		if number > 1 {
			candidate = fmt.Sprintf("%s (restored %d)", title, number)
		}
		if free(candidate) {
			return candidate, true
		}
	}
	return title, false
}

// credentialTitles gives each credential whose title is taken a free one. The
// result holds only the titles that change, old to new.
func credentialTitles(rows []CredentialItem, taken map[string]string, jobID string) map[string]string {
	out := map[string]string{}
	reserved := map[string]bool{}
	for _, row := range rows {
		reserved[row.Title] = true
	}
	for _, row := range rows {
		final, changed := freeTitle(row.Title, taken, jobID, reserved)
		if changed {
			out[row.Title] = final
			reserved[final] = true
		}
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

// CredentialOutcome is what a restore did with the credentials, as counts.
type CredentialOutcome struct {
	Written int
	Invalid int
}

// restoreCredentials writes the credentials and the hidden values behind them
// into the target, and binds the toolkits of defs to them. It runs BEFORE the
// objects are written, so that the agents find their models. It is repeatable:
// the names it makes come from the job, and a row or value that is there is
// left alone. It calls nothing outside the platform.
func (s *Service) restoreCredentials(ctx context.Context, target objectids.ProjectID, person objectids.UserID, jobID string, file *SecretsFile, defs *Definitions) (CredentialOutcome, error) {
	var out CredentialOutcome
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
	taken, err := s.Credentials.TakenTitles(ctx, target)
	if err != nil {
		return out, errSecretsWrite
	}
	// The names of the hidden values: new ones, made from the job.
	names := map[string]string{}
	var values []SecretItem
	for _, item := range file.HiddenSecrets {
		if !centrysecrets.ValidSecretName(item.Name) || len(item.Value) > MaxSecretValueBytes {
			out.Invalid++
			continue
		}
		if item.AllowedHosts != nil {
			list, listErr := secrethosts.NormalizeList(*item.AllowedHosts)
			if listErr != nil {
				out.Invalid++
				continue
			}
			item.AllowedHosts = &list
		}
		fresh := hiddenName(jobID, item.Name)
		names[item.Name] = fresh
		item.Name = fresh
		values = append(values, item)
	}
	// Rows: valid ones, with new references and free titles.
	rows := make([]CredentialItem, 0, len(file.Credentials))
	seen := map[string]bool{}
	for _, row := range file.Credentials {
		row.Title = strings.TrimSpace(row.Title)
		if row.Title == "" || len(row.Title) > 256 || row.Type == "" || len(row.Type) > 128 || len(row.Section) > 128 || seen[row.Title] || row.Data == nil || !restorableCredential(row) {
			out.Invalid++
			continue
		}
		seen[row.Title] = true
		rows = append(rows, row)
	}
	titles := credentialTitles(rows, taken, jobID)
	for index := range rows {
		data, renameErr := renameReferences(rows[index].Data, names)
		if renameErr != nil {
			return out, renameErr
		}
		rows[index].Data, _ = data.(map[string]any)
		if final, renamed := titles[rows[index].Title]; renamed {
			rows[index].Title = final
		}
	}
	// Toolkits and agents of the definitions: the new references and titles.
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
	for _, toolkit := range defs.Toolkits {
		retitle(toolkit["settings"], titles, 0)
	}
	if len(values) > 0 {
		if _, err := hidden.WriteHidden(ctx, target, values); err != nil {
			return out, errSecretsWrite
		}
	}
	if len(rows) > 0 {
		if out.Written, err = s.Credentials.WriteCredentials(ctx, target, person, jobID, rows); err != nil {
			return out, errSecretsWrite
		}
	}
	return out, nil
}

// RestoredByJobKey is the meta key of a restored credential row.
func RestoredByJobKey() string { return restoredByJobKey }

// subtractCarried takes out of the reconnect list what this restore carried:
// the credentials by title and the secrets by name. A name counts as carried
// under the old and the new form.
func subtractCarried(rec *Reconnect, file SecretsFile, jobID string) {
	titles := map[string]bool{}
	for _, row := range file.Credentials {
		titles[row.Title] = true
	}
	names := map[string]bool{}
	for _, item := range file.Secrets {
		names[item.Name] = true
	}
	for _, item := range file.HiddenSecrets {
		names[item.Name] = true
		names[hiddenName(jobID, item.Name)] = true
	}
	rec.Configurations = slices.DeleteFunc(rec.Configurations, func(c ConfigurationName) bool { return titles[c.Title] })
	rec.SecretNames = slices.DeleteFunc(rec.SecretNames, func(name string) bool { return names[name] })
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
