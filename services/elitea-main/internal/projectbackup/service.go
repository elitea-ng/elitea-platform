package projectbackup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Blobs stores the bytes of an archive under a project, in the hidden bucket.
type Blobs interface {
	Put(ctx context.Context, project, key string, r io.Reader, size int64) error
	Get(ctx context.Context, project, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, project, key string) error
}

// KeySealer seals the key of an encrypted archive for the journal. It is the
// platform sealer. The label of the use goes in aad.
type KeySealer interface {
	Seal(plaintext, aad []byte) []byte
	Open(envelope, aad []byte) ([]byte, error)
}

// Auditor records what happened. Names and counts only: it is never given a
// value, a passphrase or a key.
type Auditor interface {
	Event(ctx context.Context, project, person, event string, detail map[string]any) error
}

// Service runs backups. It holds no state of a job: the journal does.
type Service struct {
	Store   *Store
	Source  Source
	Blobs   Blobs
	Sealer  KeySealer
	Audit   Auditor
	Logger  *slog.Logger
	Version string
	Now     func() time.Time
	Owner   string
	// Authority is asked when a worker takes a job: the person must still hold
	// the right the request needed, and neither the project nor the account may
	// be suspended. A nil Authority asks nothing (tests).
	Authority JobAuthority
	TempDir   string
	// Secrets and SecretsPolicy are set when this installation can carry
	// passwords and keys (step C). Without them the category is not built.
	Secrets       SecretsVault
	SecretsPolicy SecretsPolicy
	// Credentials is set when this installation can carry the saved credentials
	// of a project with their values (needs Secrets that is also a HiddenVault).
	Credentials CredentialStore
	// PlatformOwned says whether a hidden name belongs to the platform itself
	// (webhook signing, mail, sign-in providers, ...). Such a name is never
	// carried, whatever refers to it. nil means no name is known to be so.
	PlatformOwned func(name string) bool
	// Chats and ChatPolicy are set when this installation can carry chats and
	// personal memory (step D). Without them the category is not built.
	Chats      ChatSource
	ChatPolicy ChatPolicy
	// Installation answers the mark of this installation, or "" when it cannot.
	Installation func(context.Context) string
	// Members is set when this installation can carry the members (step E).
	Members MembersAccess
	// History is set when this installation can carry the run history (step F).
	History HistorySource
}

// SealAAD binds a sealed key to the job.
func SealAAD(jobID string) []byte { return []byte("elitea.project-backup/job-key/" + jobID) }

// unavailable answers the categories that this build cannot make.
func buildable(c Category) bool { return c == CategoryDefinitions || c == CategoryAgentMemory }

// Builds says whether this service can make the category. Passwords and keys
// need the vault and the policy to be wired.
func (s *Service) Builds(c Category) bool {
	return buildable(c) || (c == CategorySecrets && s.Secrets != nil && s.SecretsPolicy != nil) ||
		(c == CategoryChats && s.Chats != nil && s.ChatPolicy != nil) ||
		(c == CategoryMembers && s.Members != nil) || (c == CategoryRunHistory && s.History != nil)
}

// Summary is what the archive row keeps for the list.
type Summary struct {
	Categories []CategoryRecord `json:"categories"`
	Counts     []CountRecord    `json:"counts"`
	Excluded   []CountRecord    `json:"excluded,omitempty"`
	// Notes are things that ARE in the archive with a caveat, for example files
	// that no secret check could read. Never part of Excluded.
	Notes     []CountRecord   `json:"notes,omitempty"`
	Withheld  []WithheldField `json:"withheld,omitempty"`
	Reconnect Reconnect       `json:"reconnect"`
	Platform  string          `json:"platform_version,omitempty"`
}

// RunBackup makes one archive for a claimed job and ends the job. It checks the
// cancel flag between its steps through check. Every failure becomes a fixed
// reason on the job; the archive of a failed job is removed.
func (s *Service) RunBackup(ctx context.Context, job Job, check func(done, total int) (cancel bool, err error)) (err error) {
	var archiveID string
	reason := ""
	defer func() {
		if reason == "" {
			return
		}
		if archiveID != "" {
			_ = s.Store.FailArchive(context.WithoutCancel(ctx), archiveID)
		}
		state := StateFailed
		if reason == "canceled" {
			state = StateCanceled
		}
		_ = s.Store.Finish(context.WithoutCancel(ctx), job.ID, s.Owner, state, reason, "", map[string]any{})
		s.event(ctx, job, "project.backup.failed", map[string]any{"reason": reason})
	}()
	fail := func(r string, cause error) error {
		reason = r
		return cause
	}

	if s.Authority != nil {
		if err := s.Authority.StillMay(ctx, job); err != nil {
			return fail(jobReason(faults.BackupNoLongerAllowed), err)
		}
	}
	categories, parseErr := ParseCategories(job.Categories)
	if parseErr != nil {
		return fail("category_unavailable", parseErr)
	}
	wantSecrets := false
	for _, category := range categories {
		if !s.Builds(category) {
			return fail("category_unavailable", fmt.Errorf("projectbackup: category %s is not built", category))
		}
		wantSecrets = wantSecrets || category == CategorySecrets
	}
	if wantSecrets {
		// Passwords and keys go only into an encrypted archive, and only while the
		// platform allows it: the setting is read again here, at the start.
		if !job.Encrypted {
			return fail(jobReason(faults.BackupPassphraseRequired), ErrPassphraseRequired)
		}
		owner, ownerOK := objectids.Param[objectids.UserID](job.CreatedBy)
		scope, scopeOK := objectids.Param[objectids.ProjectID](job.Project)
		if !ownerOK || !scopeOK {
			return fail(jobReason(faults.BackupFailed), errors.New("projectbackup: the ids of the job are not valid"))
		}
		if err := s.allowSecrets(ctx, scope, owner, SecretsBackup); err != nil {
			return fail(jobReason(faults.BackupSecretsNotAllowed), err)
		}
	}
	var key Key
	if job.Encrypted {
		if s.Sealer == nil || len(job.SealedKey) == 0 {
			return fail(jobReason(faults.BackupPassphraseRequired), ErrPassphraseRequired)
		}
		plain, openErr := s.Sealer.Open(job.SealedKey, SealAAD(job.ID))
		if openErr != nil {
			return fail(jobReason(faults.BackupFailed), errors.New("projectbackup: the sealed key cannot be opened"))
		}
		key, openErr = ParseKey(plain)
		clear(plain)
		if openErr != nil {
			return fail(jobReason(faults.BackupFailed), openErr)
		}
		defer key.Destroy()
	}
	project, ok := objectids.Param[objectids.ProjectID](job.Project)
	if !ok {
		return fail(jobReason(faults.BackupFailed), errors.New("projectbackup: the project id is not valid"))
	}
	archive, err := s.Store.CreateArchive(ctx, job.Project, "backup", job.CreatedBy, job.Encrypted, categories)
	if err != nil {
		if errors.Is(err, ErrLimitReached) {
			return fail("limit_reached", err)
		}
		return fail(jobReason(faults.BackupFailed), err)
	}
	archiveID = archive.ID
	_ = s.Store.LinkArchive(ctx, archive.ID, job.ID)
	s.event(ctx, job, "project.backup.started", map[string]any{"categories": Names(categories), "encrypted": job.Encrypted})

	temp, err := os.CreateTemp(s.TempDir, "project-backup-*")
	if err != nil {
		return fail(jobReason(faults.BackupStorageUnavailable), err)
	}
	defer func() { _ = temp.Close(); _ = os.Remove(temp.Name()) }()

	var sink io.Writer = temp
	var sealed *SealedWriter
	if job.Encrypted {
		sealed, err = NewSealedWriter(temp, key)
		if err != nil {
			return fail(jobReason(faults.BackupFailed), err)
		}
		sink = sealed
	}
	hash := sha256.New()
	summary, err := s.writeArchive(ctx, project, categories, io.MultiWriter(sink), job, check)
	if err != nil {
		switch {
		case errors.Is(err, ErrCanceled):
			return fail("canceled", err)
		case errors.Is(err, ErrScan):
			return fail(jobReason(faults.BackupScanFailed), err)
		case errors.Is(err, ErrLimits):
			return fail(jobReason(faults.BackupArchiveLimitsExceeded), err)
		case errors.Is(err, ErrMembersNotAllowed):
			return fail(jobReason(faults.BackupMembersNotAllowed), err)
		case errors.Is(err, ErrSecretsNotAllowed):
			return fail(jobReason(faults.BackupSecretsNotAllowed), err)
		}
		return fail(jobReason(faults.BackupFailed), err)
	}
	if sealed != nil {
		if err := sealed.Close(); err != nil {
			return fail(jobReason(faults.BackupFailed), err)
		}
	}
	size, err := temp.Seek(0, io.SeekCurrent)
	if err != nil {
		return fail(jobReason(faults.BackupStorageUnavailable), err)
	}
	if size > MaxArchiveBytes {
		return fail(jobReason(faults.BackupArchiveLimitsExceeded), ErrLimits)
	}
	if _, err := temp.Seek(0, io.SeekStart); err != nil {
		return fail(jobReason(faults.BackupStorageUnavailable), err)
	}
	objectKey := ObjectKeyFor(archive.ID)
	if err := s.Blobs.Put(ctx, job.Project, objectKey, io.TeeReader(temp, hash), size); err != nil {
		return fail(jobReason(faults.BackupStorageUnavailable), err)
	}
	if err := s.Store.ReadyArchive(ctx, archive.ID, objectKey, size, hex.EncodeToString(hash.Sum(nil)), summary); err != nil {
		_ = s.Blobs.Delete(context.WithoutCancel(ctx), job.Project, objectKey)
		return fail(jobReason(faults.BackupFailed), err)
	}
	if err := s.Store.Finish(ctx, job.ID, s.Owner, StateSucceeded, "", archive.ID, summary); err != nil {
		return fail(jobReason(faults.BackupFailed), err)
	}
	s.event(ctx, job, "project.backup.completed", map[string]any{"archive": archive.ID, "size": size, "withheld": len(summary.Withheld), "encrypted": job.Encrypted,
		"holds_secrets": slices.Contains(Names(categories), string(CategorySecrets))})
	return nil
}

func (s *Service) event(ctx context.Context, job Job, name string, detail map[string]any) {
	if s.Audit != nil {
		_ = s.Audit.Event(context.WithoutCancel(ctx), job.Project, job.CreatedBy, name, detail)
	}
}

// writeArchive reads the project and writes the zip to w. Everything it writes
// went through the scrubber.
func (s *Service) writeArchive(ctx context.Context, project objectids.ProjectID, categories []Category, w io.Writer, job Job, check func(int, int) (bool, error)) (Summary, error) {
	step := 0
	const steps = 4
	tick := func() error {
		step++
		if check == nil {
			return nil
		}
		cancel, err := check(step, steps)
		if err != nil {
			return err
		}
		if cancel {
			return ErrCanceled
		}
		return nil
	}
	// alive is a look at the cancel flag between two units of a long step.
	alive := func() error {
		if check == nil {
			return nil
		}
		cancel, err := check(step, steps)
		if err != nil {
			return err
		}
		if cancel {
			return ErrCanceled
		}
		return nil
	}
	if err := tick(); err != nil {
		return Summary{}, err
	}
	scrub := NewPlatformScrubber()
	defs, err := s.Source.Definitions(ctx, project)
	if err != nil {
		return Summary{}, err
	}
	if defs.ObjectCount() > MaxObjects {
		return Summary{}, ErrLimits
	}
	if err := RemoveSourceNames(&defs); err != nil {
		return Summary{}, err
	}
	if err := scrubDefinitions(scrub, &defs); err != nil {
		return Summary{}, err
	}
	archive := NewWriter(w).WithTempDir(s.TempDir)
	encoded, err := json.Marshal(defs)
	if err != nil {
		return Summary{}, err
	}
	if len(encoded) > MaxDefinitionsBytes {
		return Summary{}, ErrLimits
	}
	if err := archive.AddBytes(DefinitionsName, encoded); err != nil {
		return Summary{}, err
	}
	if err := tick(); err != nil {
		return Summary{}, err
	}

	index, err := s.writeSkillFiles(ctx, project, archive, scrub)
	if err != nil {
		return Summary{}, err
	}
	if len(index.Files) > 0 {
		if err := archive.AddJSON(FilesIndexName, index); err != nil {
			return Summary{}, err
		}
	}
	if err := tick(); err != nil {
		return Summary{}, err
	}

	records := []CategoryRecord{{Category: CategoryDefinitions, Included: true, Count: defs.ObjectCount()}}
	memoryCount := 0
	wantMemory, wantSecrets, wantMembers, wantHistory, wantChats := false, false, false, false, false
	for _, category := range categories {
		wantHistory = wantHistory || category == CategoryRunHistory
		wantMemory = wantMemory || category == CategoryAgentMemory
		wantSecrets = wantSecrets || category == CategorySecrets
		wantChats = wantChats || category == CategoryChats
		wantMembers = wantMembers || category == CategoryMembers
	}
	if wantMemory {
		var buffer bytes.Buffer
		line := json.NewEncoder(&buffer)
		err := s.Source.AgentMemory(ctx, project, func(entry MemoryEntry) error {
			text, scanErr := scrub.Text("agent_memory", entry.Agent, "content", entry.Content)
			if scanErr != nil {
				return scanErr
			}
			entry.Content = text
			memoryCount++
			if buffer.Len() > MaxDefinitionsBytes {
				return ErrLimits
			}
			return line.Encode(entry)
		})
		if err != nil {
			return Summary{}, err
		}
		if err := archive.AddBytes(MemoryName, buffer.Bytes()); err != nil {
			return Summary{}, err
		}
		records = append(records, CategoryRecord{Category: CategoryAgentMemory, Included: true, Count: memoryCount})
	}
	var chatCounts, chatExcluded, chatNotes []CountRecord
	if wantChats {
		person, ok := objectids.Param[objectids.UserID](job.CreatedBy)
		if !ok {
			return Summary{}, errors.New("projectbackup: the person id is not valid")
		}
		written, err := s.writeChats(ctx, project, person, defs, archive, scrub, alive)
		if err != nil {
			return Summary{}, err
		}
		records = append(records, written.record)
		chatCounts, chatExcluded, chatNotes = written.counts, written.excluded, written.notes
	}
	for _, category := range AllCategories {
		if category == CategoryDefinitions || (category == CategoryAgentMemory && wantMemory) || (category == CategoryChats && wantChats) {
			continue
		}
		if (category == CategorySecrets && wantSecrets) || (category == CategoryMembers && wantMembers) ||
			(category == CategoryRunHistory && wantHistory) {
			continue // written below
		}
		reason := ReasonNotInArchive
		if !s.Builds(category) {
			reason = ReasonNotYetAvailable
		}
		records = append(records, CategoryRecord{Category: category, LeftOutReason: reason})
	}
	var enterAgain []string
	var credentialsCarried, credentialsShared, tokensDropped int
	var carriedSecrets builtSecrets
	if wantSecrets {
		owner, ownerOK := objectids.Param[objectids.UserID](job.CreatedBy)
		if !ownerOK {
			return Summary{}, ErrSecretsNotAllowed
		}
		// The setting and the person's rights are read again directly before
		// the values are read: the start of the job may be long ago.
		if err := s.allowSecrets(ctx, project, owner, SecretsBackup); err != nil {
			return Summary{}, err
		}
		built, err := s.buildSecrets(ctx, project, &defs)
		if err != nil {
			return Summary{}, err
		}
		err = archive.AddBytes(SecretsName, built.Data)
		clear(built.Data)
		if err != nil {
			return Summary{}, err
		}
		enterAgain = built.EnterAgain
		credentialsCarried, credentialsShared, tokensDropped = built.Credentials, built.SharedLeftOut, built.TokensDropped
		carriedSecrets = built
		records = append(records, CategoryRecord{Category: CategorySecrets, Included: true, Count: built.Count + built.Credentials})
	}
	if wantMembers {
		person, ok := objectids.Param[objectids.UserID](job.CreatedBy)
		if !ok {
			return Summary{}, ErrMembersNotAllowed
		}
		data, count, err := s.buildMembers(ctx, project, person)
		if err != nil {
			return Summary{}, err
		}
		if err := archive.AddBytes(MembersName, data); err != nil {
			return Summary{}, err
		}
		records = append(records, CategoryRecord{Category: CategoryMembers, Included: true, Count: count})
	}
	if wantHistory {
		data, count, err := s.buildHistory(ctx, project, scrub)
		if err != nil {
			return Summary{}, err
		}
		if err := archive.AddBytes(HistoryName, data); err != nil {
			return Summary{}, err
		}
		records = append(records, CategoryRecord{Category: CategoryRunHistory, Included: true, Count: count})
	}
	excluded, notIncluded, err := s.Source.LeftOut(ctx, project)
	if err != nil {
		return Summary{}, err
	}
	if err := tick(); err != nil {
		return Summary{}, err
	}
	counts := []CountRecord{
		{Type: "applications", Count: len(defs.Applications)}, {Type: "toolkits", Count: len(defs.Toolkits)},
		{Type: "skills", Count: len(defs.Skills)}, {Type: "folders", Count: len(defs.Folders)},
		{Type: "schedules", Count: len(defs.Schedules)}, {Type: "webhooks", Count: len(defs.Webhooks)},
		{Type: "heartbeats", Count: len(defs.Heartbeats)}, {Type: "skill_files", Count: len(index.Files)},
		{Type: "dimensions", Count: len(defs.Dimensions)}, {Type: "suites", Count: len(defs.Suites)},
	}
	if credentialsCarried > 0 {
		counts = append(counts, CountRecord{Type: "credentials", Count: credentialsCarried})
	}
	if carriedSecrets.CredentialsOn {
		// The credentials travel: the line "only the names" no longer holds, and
		// what is still left out is the part that is not the project's own.
		excluded = slices.DeleteFunc(excluded, func(r CountRecord) bool { return r.Type == "configuration" })
		if credentialsShared > 0 {
			excluded = append(excluded, CountRecord{Type: "shared_credentials", Count: credentialsShared, Reason: ReasonSharedCredentials, Code: "left_out_shared_credentials"})
		}
		if tokensDropped > 0 {
			excluded = append(excluded, CountRecord{Type: "sign_in_tokens", Count: tokensDropped, Reason: ReasonSignInTokens, Code: "left_out_sign_in_tokens"})
		}
	}
	counts = append(counts, chatCounts...)
	excluded = append(excluded, chatExcluded...)
	reconnect := ComputeReconnect(defs)
	if carriedSecrets.CredentialsOn {
		reconnect.Configurations = slices.DeleteFunc(reconnect.Configurations, func(c ConfigurationName) bool { return carriedSecrets.CarriedTitles[c.Title] })
		reconnect.SecretNames = slices.DeleteFunc(reconnect.SecretNames, func(name string) bool { return carriedSecrets.CarriedNames[name] })
	}
	reconnect.EnterAgain = append(reconnect.EnterAgain, enterAgain...)
	if owner, ok := objectids.Param[objectids.UserID](job.CreatedBy); ok {
		// The lists of allowed hosts of the secrets that are named for
		// reconnecting: the values are not in the file, the list must not be lost.
		named := slices.Clone(reconnect.SecretNames)
		named = append(named, enterAgain...)
		sort.Strings(named)
		reconnect.SecretHosts = s.secretHostsFor(ctx, project, owner, slices.Compact(named))
	}
	manifest := Manifest{
		CreatedAt: s.now(), PlatformVersion: s.Version, SourceProject: project.String(), Installation: s.installationMark(ctx),
		Categories: records, Counts: counts, Excluded: excluded, Notes: chatNotes, NotIncluded: notIncluded,
		Withheld: scrub.Withheld(), Reconnect: reconnect,
	}
	if err := archive.Close(manifest); err != nil {
		return Summary{}, err
	}
	return Summary{Categories: records, Counts: counts, Excluded: excluded, Notes: chatNotes, Withheld: manifest.Withheld, Reconnect: reconnect, Platform: s.Version}, nil
}

// installationMark is the mark of this installation, "" when it is not known.
func (s *Service) installationMark(ctx context.Context) string {
	if s.Installation == nil {
		return ""
	}
	return s.Installation(ctx)
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// scrubDefinitions runs the scrubber over every object of the definitions.
func scrubDefinitions(scrub *Scrubber, defs *Definitions) error {
	lists := []struct {
		kind    string
		entries []map[string]any
	}{
		{"agent", defs.Applications}, {"toolkit", defs.Toolkits}, {"skill", defs.Skills},
		{"folder", defs.Folders}, {"schedule", defs.Schedules},
		{"webhook", defs.Webhooks}, {"heartbeat", defs.Heartbeats},
		{"dimension", defs.Dimensions}, {"suite", defs.Suites},
	}
	for _, list := range lists {
		for index, entry := range list.entries {
			name, _ := entry["name"].(string)
			cleaned, err := scrub.Value(list.kind, name, "", entry)
			if err != nil {
				return err
			}
			asMap, ok := cleaned.(map[string]any)
			if !ok {
				return ErrScan
			}
			list.entries[index] = asMap
		}
	}
	if defs.Settings != nil {
		cleaned, err := scrub.Value("settings", "project", "", defs.Settings)
		if err != nil {
			return err
		}
		asMap, ok := cleaned.(map[string]any)
		if !ok {
			return ErrScan
		}
		defs.Settings = asMap
	}
	return nil
}

// writeSkillFiles adds the package files of the skills, once for each hash. A
// text file that looks like it holds a credential is left out whole and is
// listed in the withheld fields; a file that does not match its hash fails the
// backup.
func (s *Service) writeSkillFiles(ctx context.Context, project objectids.ProjectID, archive *Writer, scrub *Scrubber) (FilesIndex, error) {
	var index FilesIndex
	files, err := s.Source.SkillFiles(ctx, project)
	if err != nil {
		return index, err
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].Skill != files[j].Skill {
			return files[i].Skill < files[j].Skill
		}
		if files[i].Version != files[j].Version {
			return files[i].Version < files[j].Version
		}
		return files[i].Path < files[j].Path
	})
	written := map[string]bool{}
	skipped := map[string]bool{}
	for _, file := range files {
		if !validHexSHA256(file.SHA256) || file.Size < 0 || file.Size > MaxFileBytes {
			return index, ErrLimits
		}
		if skipped[file.SHA256] {
			continue
		}
		if !written[file.SHA256] {
			held, err := s.addSkillFile(ctx, project, archive, scrub, file)
			if err != nil {
				return index, err
			}
			if held {
				skipped[file.SHA256] = true
				continue
			}
			written[file.SHA256] = true
		}
		index.Files = append(index.Files, file)
	}
	return index, nil
}

func (s *Service) addSkillFile(ctx context.Context, project objectids.ProjectID, archive *Writer, scrub *Scrubber, file SkillFile) (withheld bool, err error) {
	reader, err := s.Source.OpenSkillFile(ctx, project, file)
	if err != nil {
		return false, err
	}
	defer func() { _ = reader.Close() }()
	name := FilesPrefix + file.SHA256
	if file.IsText {
		data, err := io.ReadAll(io.LimitReader(reader, MaxScanBytes+1))
		if err != nil {
			return false, err
		}
		if len(data) > MaxScanBytes {
			return false, ErrScan
		}
		cleaned, err := scrub.Text("skill_file", file.Skill, file.Path, string(data))
		if err != nil {
			return false, err
		}
		if cleaned != string(data) {
			// The text changed, so it no longer has its hash. The file is
			// left out whole; the report names it.
			return true, nil
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != file.SHA256 {
			return false, ErrUnreadable
		}
		return false, archive.AddBytes(name, data)
	}
	if err := archive.Add(name, reader); err != nil {
		return false, err
	}
	record := archive.Records()
	if last := record[len(record)-1]; last.SHA256 != file.SHA256 {
		return false, ErrUnreadable
	}
	return false, nil
}

// KeyFor derives the key that opens an archive, from its header and the
// passphrase. It answers nil for an archive that is not encrypted. The
// derivation is the costly step, so the caller limits the attempts.
func (s *Service) KeyFor(ctx context.Context, project string, archive Archive, passphrase string) (*Key, error) {
	body, err := s.Blobs.Get(ctx, project, archive.ObjectKey)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	head := make([]byte, sealHeaderSize)
	n, _ := io.ReadFull(body, head)
	if !IsSealed(head[:n]) {
		return nil, nil
	}
	if passphrase == "" {
		return nil, ErrPassphraseRequired
	}
	key, err := KeyFromPassphrase(bytes.NewReader(head[:n]), passphrase)
	if err != nil {
		return nil, err
	}
	return &key, nil
}
