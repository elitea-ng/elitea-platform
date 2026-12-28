package projectbackup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"
)

// Passwords and keys (issue 3920, step C). They travel only in an encrypted
// archive, in their own entry, and only when the platform allows it. This file
// holds the narrow interfaces and the rules; the vault itself stays behind
// them, so the rules are tested without one.

// MaxSecretsBytes bounds the entry of passwords and keys.
const MaxSecretsBytes = 8 << 20

// MaxSecretsCount bounds the number of secrets of one backup.
const MaxSecretsCount = 5000

// ErrSecretsNotAllowed: the platform does not allow backups to hold passwords
// and keys, or the setting could not be read. An unreadable setting is a refusal.
var ErrSecretsNotAllowed = errors.New("projectbackup: passwords and keys are not allowed by the platform")

var (
	errSecretsRead  = errors.New("projectbackup: the secrets could not be read")
	errSecretsWrite = errors.New("projectbackup: the secrets could not be written")
)

// reservedSecretNames are read by the platform itself (the key the indexer
// compares with, the context manager's key). They are made again for each
// project, belong to this installation, and are never carried, either way.
var reservedSecretNames = map[string]bool{"secrets_header_value": true, "context_manager": true}

// SecretItem is one user-named secret of the project. AllowedHosts is the list
// of hosts that the secret may be sent to (issue 4105). A nil list means the
// list is MISSING: the secret had none when it was read, or the archive says
// nothing; a restore does not invent one, and says so in the reconnect list.
type SecretItem struct {
	Name         string    `json:"name"`
	Value        string    `json:"value"`
	AllowedHosts *[]string `json:"allowed_hosts"`
}

// SecretsFile is secrets.json.
type SecretsFile struct {
	Secrets []SecretItem `json:"secrets"`
	// EnterAgain are the names of secrets that the vault marks hidden: they are
	// listed and never carried.
	EnterAgain []string `json:"enter_again,omitempty"`
	// Credentials are the saved credentials of the project itself, and
	// HiddenSecrets the values behind their references (credentials.go).
	Credentials   []CredentialItem `json:"credentials,omitempty"`
	HiddenSecrets []SecretItem     `json:"hidden_secrets,omitempty"`
}

// SecretsVault is the part of the vault that a backup uses. It reads the
// user-named secrets of a project and writes them with the normal write path.
type SecretsVault interface {
	// ReadSecrets calls yield for each user-named secret that is not hidden, in
	// name order, and returns the names of the hidden ones. A value is passed to
	// yield and nowhere else.
	ReadSecrets(ctx context.Context, project objectids.ProjectID, yield func(SecretItem) error) (hidden []string, err error)
	// ExistingNames lists the names that the target already holds (any
	// collection), so that a restore never overwrites one.
	ExistingNames(ctx context.Context, project objectids.ProjectID) (map[string]bool, error)
	// WriteSecrets seals the items into the project's vault. It writes only
	// the items it is given and overwrites none: a name that appeared after
	// ExistingNames is left alone and not counted.
	WriteSecrets(ctx context.Context, project objectids.ProjectID, items []SecretItem) (written int, err error)
}

// SecretHostsReader is an optional part of the vault: the lists of allowed
// hosts of the named secrets, for the reconnect list. A list is not a value; the
// values are not read.
type SecretHostsReader interface {
	HostsOf(ctx context.Context, project objectids.ProjectID, names []string) (map[string][]string, error)
}

// secretHostsFor reads the lists of allowed hosts of the secrets that are named
// for reconnecting. It asks for the same right as the secrets page and returns
// nothing without it. A failure returns nothing: the reconnect list is help,
// and it must not fail a backup.
func (s *Service) secretHostsFor(ctx context.Context, project objectids.ProjectID, person objectids.UserID, names []string) []SecretHostsLine {
	reader, ok := s.Secrets.(SecretHostsReader)
	if !ok || s.SecretsPolicy == nil || len(names) == 0 {
		return nil
	}
	if may, err := s.SecretsPolicy.MayManageSecrets(ctx, project, person, SecretsBackup); err != nil || !may {
		return nil
	}
	hosts, err := reader.HostsOf(ctx, project, names)
	if err != nil {
		return nil
	}
	var out []SecretHostsLine
	for _, name := range names {
		if list := hosts[name]; len(list) > 0 && !reservedSecretNames[name] {
			out = append(out, SecretHostsLine{Name: name, Hosts: append([]string(nil), list...)})
		}
	}
	return out
}

// reconnectFromManifest takes the lists that the backup wrote into the manifest
// of the file. The file may be edited by hand: a name that is not a secret name
// and a list that is not valid are dropped, and the numbers are bounded.
func reconnectFromManifest(m Manifest) (enterAgain []string, hosts []SecretHostsLine) {
	for _, name := range m.Reconnect.EnterAgain {
		if len(enterAgain) < MaxSecretsCount && centrysecrets.ValidSecretName(name) {
			enterAgain = append(enterAgain, name)
		}
	}
	for _, line := range m.Reconnect.SecretHosts {
		if len(hosts) >= MaxSecretsCount || !centrysecrets.ValidSecretName(line.Name) {
			continue
		}
		list, err := secrethosts.NormalizeList(line.Hosts)
		if err != nil || len(list) == 0 {
			continue
		}
		hosts = append(hosts, SecretHostsLine{Name: line.Name, Hosts: list})
	}
	return enterAgain, hosts
}

// SecretsPolicy answers the two questions that stand before every use of
// passwords and keys.
type SecretsPolicy interface {
	// AllowSecrets reads the platform setting. It is read again at the start of
	// each job. An error is returned as an error and the caller refuses.
	AllowSecrets(ctx context.Context) (bool, error)
	// MayManageSecrets says whether the person holds the existing rights to
	// manage the secrets of the project (the same rights as the secrets page).
	// A backup (SecretsBackup) needs the right to read the saved credentials of
	// the source project; a restore (SecretsRestore) needs the right to create
	// them in the target. Each is asked again at the moment of use.
	MayManageSecrets(ctx context.Context, project objectids.ProjectID, person objectids.UserID, use SecretsUse) (bool, error)
}

// SecretsUse says what the passwords and keys are used for.
type SecretsUse int

const (
	// SecretsBackup reads the secrets and the saved credentials of a project.
	SecretsBackup SecretsUse = iota
	// SecretsRestore writes them into a project.
	SecretsRestore
)

// allowSecrets checks the platform setting and the person at the start of a
// job. Off or unreadable is a refusal; a missing right is a refusal.
func (s *Service) allowSecrets(ctx context.Context, project objectids.ProjectID, person objectids.UserID, use SecretsUse) error {
	if s.SecretsPolicy == nil || s.Secrets == nil {
		return ErrSecretsNotAllowed
	}
	allowed, err := s.SecretsPolicy.AllowSecrets(ctx)
	if err != nil || !allowed {
		return ErrSecretsNotAllowed
	}
	may, err := s.SecretsPolicy.MayManageSecrets(ctx, project, person, use)
	if err != nil || !may {
		return ErrSecretsNotAllowed
	}
	return nil
}

// buildSecrets reads the secrets and returns the bytes of secrets.json. The
// values live in the returned buffer only until the archive writer has taken
// them into the encrypted stream; they are in no log, no row and no file in
// clear.
func (s *Service) buildSecrets(ctx context.Context, project objectids.ProjectID, defs *Definitions) (built builtSecrets, err error) {
	file := SecretsFile{Secrets: []SecretItem{}}
	var hidden []string
	size := 0
	hidden, err = s.Secrets.ReadSecrets(ctx, project, func(item SecretItem) error {
		if reservedSecretNames[item.Name] {
			return nil
		}
		if len(file.Secrets) >= MaxSecretsCount {
			return ErrLimits
		}
		size += len(item.Name) + len(item.Value)
		if size > MaxSecretsBytes {
			return ErrLimits
		}
		file.Secrets = append(file.Secrets, item)
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrLimits) {
			return built, ErrLimits
		}
		// The text of a vault error is never passed on: it may name a secret.
		return built, errSecretsRead
	}
	if defs == nil {
		defs = &Definitions{}
	}
	credentials, read, carriedHidden, err := s.carryCredentials(ctx, project, defs, &file, &size)
	if err != nil {
		return built, err
	}
	// A hidden value that travels is not "enter again".
	var enterAgain []string
	for _, name := range hidden {
		if !carriedHidden[name] {
			enterAgain = append(enterAgain, name)
		}
	}
	sort.Strings(enterAgain)
	file.EnterAgain = enterAgain
	data, err := json.Marshal(file)
	if err != nil {
		return built, errors.New("projectbackup: encode the secrets")
	}
	_, hasHidden := s.Secrets.(HiddenVault)
	carried := map[string]bool{}
	for _, item := range file.Secrets {
		carried[item.Name] = true
	}
	for name := range carriedHidden {
		carried[name] = true
	}
	titles := map[string]bool{}
	for _, row := range file.Credentials {
		titles[row.Title] = true
	}
	return builtSecrets{
		Data: data, Count: len(file.Secrets), EnterAgain: enterAgain,
		Credentials: credentials, SharedLeftOut: read.Shared, TokensDropped: read.TokensDropped,
		CredentialsOn: s.Credentials != nil && hasHidden, CarriedNames: carried, CarriedTitles: titles,
	}, nil
}

// builtSecrets is the result of buildSecrets: the bytes of secrets.json and the
// numbers for the manifest.
type builtSecrets struct {
	Data          []byte
	Count         int
	EnterAgain    []string
	Credentials   int
	SharedLeftOut int
	TokensDropped int
	// CredentialsOn says that this installation carries saved credentials.
	CredentialsOn bool
	// CarriedNames are the secrets (named and hidden) that travel with their
	// value, CarriedTitles the credentials that travel.
	CarriedNames  map[string]bool
	CarriedTitles map[string]bool
}

// readSecrets reads secrets.json of an opened archive. An archive that holds
// the entry without being encrypted is refused: a file that is not encrypted
// never carries a value.
func readSecrets(o *Opened, encrypted bool) (SecretsFile, error) {
	var file SecretsFile
	if _, present := o.Manifest.Entry(SecretsName); !present {
		return file, nil
	}
	if !encrypted {
		return file, ErrUnreadable
	}
	data, err := o.Reader.ReadAll(SecretsName, MaxSecretsBytes)
	if err != nil {
		return file, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return SecretsFile{}, ErrUnreadable
	}
	if len(file.Secrets) > MaxSecretsCount {
		return SecretsFile{}, ErrLimits
	}
	return file, nil
}

// SecretsOutcome is what a restore did with the secrets, as names and counts.
type SecretsOutcome struct {
	Written      int
	Existing     []string
	HostsMissing []string
	Invalid      int
}

// restoreSecrets writes the secrets that the target does not hold. It writes
// the list of allowed hosts with each value, and names the ones that came
// without a list. An existing name is kept as it is.
func (s *Service) restoreSecrets(ctx context.Context, target objectids.ProjectID, file SecretsFile) (SecretsOutcome, error) {
	var out SecretsOutcome
	taken, err := s.Secrets.ExistingNames(ctx, target)
	if err != nil {
		return out, errSecretsWrite
	}
	var items []SecretItem
	seen := map[string]bool{}
	for _, item := range file.Secrets {
		if reservedSecretNames[item.Name] {
			continue
		}
		if !centrysecrets.ValidSecretName(item.Name) || len(item.Value) > MaxSecretValueBytes || seen[item.Name] {
			out.Invalid++
			continue
		}
		// A list from a file is checked like one typed on the secrets page.
		if item.AllowedHosts != nil {
			list, listErr := secrethosts.NormalizeList(*item.AllowedHosts)
			if listErr != nil {
				out.Invalid++
				continue
			}
			item.AllowedHosts = &list
		}
		seen[item.Name] = true
		if taken[item.Name] {
			out.Existing = append(out.Existing, item.Name)
			continue
		}
		if item.AllowedHosts == nil || len(*item.AllowedHosts) == 0 {
			item.AllowedHosts = nil
			out.HostsMissing = append(out.HostsMissing, item.Name)
		}
		items = append(items, item)
	}
	if len(items) > 0 {
		if out.Written, err = s.Secrets.WriteSecrets(ctx, target, items); err != nil {
			return out, errSecretsWrite
		}
	}
	sort.Strings(out.Existing)
	sort.Strings(out.HostsMissing)
	return out, nil
}

// MaxSecretValueBytes bounds one value.
const MaxSecretValueBytes = 64 << 10

// writableSecrets lists the names of the named secrets of the file that a
// restore into the target writes: valid names that the target does not hold yet.
// A name that the target holds is left as it is, and a toolkit never refers to
// it from the restore.
func (s *Service) writableSecrets(ctx context.Context, target objectids.ProjectID, file SecretsFile) ([]string, error) {
	if len(file.Secrets) == 0 {
		return nil, nil
	}
	taken, err := s.Secrets.ExistingNames(ctx, target)
	if err != nil {
		return nil, errSecretsWrite
	}
	var out []string
	for _, item := range file.Secrets {
		if reservedSecretNames[item.Name] || taken[item.Name] || !centrysecrets.ValidSecretName(item.Name) || len(item.Value) > MaxSecretValueBytes {
			continue
		}
		out = append(out, item.Name)
	}
	return out, nil
}
