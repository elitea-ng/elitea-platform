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
	"os"
	"slices"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Opened is an archive that is ready to read. Its bytes are in a temp file: the
// ciphertext of an encrypted archive, never its plaintext.
type Opened struct {
	Reader   *Reader
	Manifest Manifest
	temp     *os.File
	sealed   *SealedReader
	// Kept is true when the archive is a backup that this server made and keeps
	// itself, never an uploaded file. The mark of the installation is written into
	// every archive, so in an uploaded file it proves nothing.
	Kept bool
}

// Close removes the temp file.
func (o *Opened) Close() {
	if o.temp != nil {
		_ = o.temp.Close()
		_ = os.Remove(o.temp.Name())
	}
}

// OpenArchive copies the stored bytes to a temp file, checks the hash that the
// row holds, opens the container with key when it is encrypted, and reads the
// manifest. Every refusal is one of the package errors.
func (s *Service) OpenArchive(ctx context.Context, project string, archive Archive, key *Key) (*Opened, error) {
	body, err := s.Blobs.Get(ctx, project, archive.ObjectKey)
	if err != nil {
		return nil, fmt.Errorf("projectbackup: read the stored archive: %w", err)
	}
	defer func() { _ = body.Close() }()
	temp, err := os.CreateTemp(s.TempDir, "project-restore-*")
	if err != nil {
		return nil, err
	}
	opened := &Opened{temp: temp, Kept: archive.Origin == "backup"}
	ok := false
	defer func() {
		if !ok {
			opened.Close()
		}
	}()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(temp, hash), io.LimitReader(body, MaxArchiveBytes+1))
	if err != nil {
		return nil, err
	}
	if size > MaxArchiveBytes {
		return nil, ErrLimits
	}
	if archive.SHA256 != "" && hex.EncodeToString(hash.Sum(nil)) != archive.SHA256 {
		return nil, ErrUnreadable
	}
	var plain io.ReaderAt = temp
	plainSize := size
	head := make([]byte, 8)
	n, _ := temp.ReadAt(head, 0)
	if IsSealed(head[:n]) {
		if key == nil {
			return nil, ErrPassphraseRequired
		}
		sealed, err := OpenSealed(temp, size, *key)
		if err != nil {
			return nil, err
		}
		if err := sealed.Verify(); err != nil {
			return nil, err
		}
		opened.sealed = sealed
		plain, plainSize = sealed, sealed.Size()
	}
	reader, err := Open(plain, plainSize)
	if err != nil {
		return nil, err
	}
	opened.Reader, opened.Manifest = reader, reader.Manifest()
	ok = true
	return opened, nil
}

// readDefinitions reads and cleans the definitions of an opened archive.
func readDefinitions(o *Opened) (Definitions, error) {
	data, err := o.Reader.ReadAll(DefinitionsName, MaxDefinitionsBytes)
	if err != nil {
		return Definitions{}, err
	}
	var defs Definitions
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&defs); err != nil {
		return Definitions{}, ErrUnreadable
	}
	if err := Sanitize(&defs); err != nil {
		return Definitions{}, err
	}
	// A credential that a person put into the file by hand is cut out here,
	// the same way a backup cuts one out: the file cannot plant one.
	if err := scrubDefinitions(NewPlatformScrubber(), &defs); err != nil {
		return Definitions{}, err
	}
	return defs, nil
}

// Preview says what a restore would do. It writes nothing. target is the
// project that would receive the objects, or the zero id for a new project.
func (s *Service) Preview(ctx context.Context, sink Sink, o *Opened, target objectids.ProjectID, person objectids.UserID) (Plan, error) {
	defs, err := readDefinitions(o)
	if err != nil {
		return Plan{}, err
	}
	taken := map[string]map[string]bool{}
	if target.Valid() {
		if taken, err = sink.TakenNames(ctx, target); err != nil {
			return Plan{}, err
		}
	}
	clashes, objects := PlanRenames(&defs, taken)
	plan := Plan{Objects: objects, Clashes: clashes, Reconnect: ComputeReconnect(defs)}
	plan.Reconnect.PendingMemory = o.Manifest.Count(CategoryAgentMemory)
	if err := sink.Validate(ctx, target, person, defs); err != nil {
		return Plan{}, err
	}
	if o.Manifest.Included(CategoryChats) && s.Builds(CategoryChats) {
		if planner, ok := sink.(ChatSink); ok {
			input, err := s.chatRestore(ctx, o, true, true)
			if err != nil {
				return Plan{}, err
			}
			result, err := planner.PlanChats(ctx, target, person, *input)
			if err != nil {
				return Plan{}, err
			}
			plan.Chats = &result
			plan.Objects = append(plan.Objects,
				ObjectPlan{Type: "chat", Create: result.Chats},
				ObjectPlan{Type: "attachment", Create: result.Attachments},
				ObjectPlan{Type: "personal_memory", Create: result.PersonalMemory})
			plan.Reconnect.DisabledMemory = result.PersonalMemory
		} else if !slices.Contains(plan.Warnings, "category_not_restorable") {
			plan.Warnings = append(plan.Warnings, "category_not_restorable")
		}
	}
	if o.Manifest.Included(CategoryMembers) && s.Builds(CategoryMembers) {
		outcome, err := s.planMembers(ctx, o, target, person)
		if err != nil {
			return Plan{}, err
		}
		plan.Objects = append(plan.Objects, ObjectPlan{Type: "member", Create: outcome.Added})
		plan.Skipped = append(plan.Skipped, outcome.Skipped...)
		plan.Reconnect.MembersNotFound = outcome.NotFound
		plan.People = outcome.People
	}
	for _, category := range AllCategories {
		if category != CategoryDefinitions && o.Manifest.Included(category) && !s.Builds(category) {
			if !slices.Contains(plan.Warnings, "category_not_restorable") {
				plan.Warnings = append(plan.Warnings, "category_not_restorable")
			}
		}
	}
	return plan, nil
}

// RunRestore applies one restore job. A failure leaves no half result: the
// definitions are one transaction in the sink, and a project that this restore
// made is removed when the apply fails.
func (s *Service) RunRestore(ctx context.Context, sink Sink, job Job, archive Archive, check func(int, int) (bool, error)) error {
	reason := ""
	var made objectids.ProjectID
	defer func() {
		if reason == "" {
			return
		}
		if made.Valid() {
			_ = sink.RemoveProject(context.WithoutCancel(ctx), made)
		}
		state := StateFailed
		if reason == "canceled" {
			state = StateCanceled
		}
		_ = s.Store.Finish(context.WithoutCancel(ctx), job.ID, s.Owner, state, reason, "", map[string]any{})
		s.event(ctx, job, "project.restore.failed", map[string]any{"reason": reason})
	}()
	fail := func(r string, cause error) error { reason = r; return cause }

	person, ok := objectids.Param[objectids.UserID](job.CreatedBy)
	if !ok {
		return fail("failed", errors.New("projectbackup: the person id is not valid"))
	}
	var key *Key
	if job.Encrypted {
		if s.Sealer == nil || len(job.SealedKey) == 0 {
			return fail("passphrase_required", ErrPassphraseRequired)
		}
		plain, err := s.Sealer.Open(job.SealedKey, SealAAD(job.ID))
		if err != nil {
			return fail("failed", errors.New("projectbackup: the sealed key cannot be opened"))
		}
		parsed, err := ParseKey(plain)
		clear(plain)
		if err != nil {
			return fail("failed", err)
		}
		defer parsed.Destroy()
		key = &parsed
	}
	opened, err := s.OpenArchive(ctx, archive.Project, archive, key)
	if err != nil {
		return fail(restoreReason(err), err)
	}
	defer opened.Close()
	if cancel, cerr := tickCheck(check, 1, 4); cerr != nil || cancel {
		return fail("canceled", ErrCanceled)
	}
	defs, err := readDefinitions(opened)
	if err != nil {
		return fail(restoreReason(err), err)
	}
	var target objectids.ProjectID
	switch job.TargetMode {
	case TargetNewProject:
		// The handler made the project (it holds the person's request and
		// e-mail) and named it on the job. A failed restore removes it.
		if job.TargetProject == nil {
			return fail("failed", errors.New("projectbackup: no target project"))
		}
		parsed, ok := objectids.Param[objectids.ProjectID](*job.TargetProject)
		if !ok {
			return fail("failed", errors.New("projectbackup: the target project id is not valid"))
		}
		target, made = parsed, parsed
	case TargetThisProject:
		parsed, ok := objectids.Param[objectids.ProjectID](job.Project)
		if !ok {
			return fail("failed", errors.New("projectbackup: the project id is not valid"))
		}
		target = parsed
	default:
		return fail("failed", errors.New("projectbackup: no restore target"))
	}
	taken, err := sink.TakenNames(ctx, target)
	if err != nil {
		return fail("restore_failed", err)
	}
	_, _ = PlanRenames(&defs, taken)
	if cancel, cerr := tickCheck(check, 2, 4); cerr != nil || cancel {
		return fail("canceled", ErrCanceled)
	}
	index, err := readFilesIndex(opened)
	if err != nil {
		return fail(restoreReason(err), err)
	}
	withMemory := opened.Manifest.Included(CategoryAgentMemory) && wants(job.Categories, CategoryAgentMemory)
	// Passwords and keys: the platform setting and the person's rights are read
	// again here, before anything is written; an unencrypted archive that holds
	// them is refused whole.
	var secrets SecretsFile
	withSecrets := opened.Manifest.Included(CategorySecrets) && wants(job.Categories, CategorySecrets)
	if withSecrets {
		if err := s.allowSecrets(ctx, target, person); err != nil {
			return fail(restoreReason(err), err)
		}
		if secrets, err = readSecrets(opened, job.Encrypted); err != nil {
			return fail(restoreReason(err), err)
		}
	} else if _, present := opened.Manifest.Entry(SecretsName); present && !job.Encrypted {
		return fail("archive_unreadable", ErrUnreadable)
	}
	input := ApplyInput{
		Target: target, Person: person, Definitions: defs, Files: index.Files, WithMemory: withMemory,
		OpenFile: func(sha string) (io.ReadCloser, error) { return opened.Reader.Open(FilesPrefix + sha) },
	}
	if withMemory {
		input.Memory = func(yield func(MemoryEntry) error) error { return readMemory(opened, yield) }
	}
	if opened.Manifest.Included(CategoryChats) && wants(job.Categories, CategoryChats) {
		if _, ok := sink.(ChatSink); !ok || !s.Builds(CategoryChats) {
			return fail("restore_failed", errors.New("projectbackup: this installation cannot restore chats"))
		}
		chats, err := s.chatRestore(ctx, opened, true, true)
		if err != nil {
			return fail(restoreReason(err), err)
		}
		input.Chats = chats
	}
	if opened.Manifest.Included(CategoryRunHistory) && wants(job.Categories, CategoryRunHistory) && s.Builds(CategoryRunHistory) {
		input.WithHistory = true
		input.History = func(yield func(HistoryRecord) error) error { return readHistory(opened, yield) }
	}
	result, err := sink.Apply(ctx, input)
	if err != nil {
		if errors.Is(err, ErrTargetSuspended) {
			return fail(restoreReason(err), err)
		}
		return fail("restore_failed", err)
	}
	reconnect := ComputeReconnect(defs)
	for _, object := range result.Objects {
		switch object.Type {
		case "memory":
			reconnect.PendingMemory = object.Create
		case "personal_memory":
			reconnect.DisabledMemory = object.Create
		}
	}
	if withSecrets {
		outcome, err := s.restoreSecrets(ctx, target, secrets)
		clear(secrets.Secrets)
		if err != nil {
			// A new project that this restore made is removed with its objects.
			return fail("secrets_failed", errors.New("projectbackup: the secrets could not be written"))
		}
		reconnect.SecretsKept, reconnect.HostsMissing = outcome.Existing, outcome.HostsMissing
		result.Objects = append(result.Objects, ObjectPlan{Type: "secret", Create: outcome.Written})
		if outcome.Invalid > 0 {
			result.Skipped = append(result.Skipped, Skipped{Category: CategorySecrets, Reason: "secret_not_valid", Count: outcome.Invalid})
		}
	}
	withMembers := opened.Manifest.Included(CategoryMembers) && wants(job.Categories, CategoryMembers)
	if withMembers {
		outcome, err := s.restoreMembers(ctx, opened, target, person)
		if err != nil {
			// A new project that this restore made is removed with its objects.
			if errors.Is(err, ErrMembersNotAllowed) {
				return fail("members_not_allowed", err)
			}
			return fail("members_failed", errors.New("projectbackup: the members could not be added"))
		}
		result.Objects = append(result.Objects, ObjectPlan{Type: "member", Create: outcome.Added})
		result.Skipped = append(result.Skipped, outcome.Skipped...)
		reconnect.MembersNotFound = outcome.NotFound
	}
	made = objectids.ProjectID{} // the project is kept from here on
	report := map[string]any{"objects": result.Objects, "skipped": result.Skipped, "reconnect": reconnect,
		"source_project": opened.Manifest.SourceProject, "source_created_at": opened.Manifest.CreatedAt}
	if err := s.Store.Finish(ctx, job.ID, s.Owner, StateSucceeded, "", "", report); err != nil {
		return fail("failed", err)
	}
	s.event(ctx, job, "project.restore.completed", map[string]any{"target": target.String(), "mode": job.TargetMode})
	return nil
}

func tickCheck(check func(int, int) (bool, error), done, total int) (bool, error) {
	if check == nil {
		return false, nil
	}
	return check(done, total)
}

func wants(names []string, category Category) bool {
	for _, name := range names {
		if Category(name) == category {
			return true
		}
	}
	return false
}

func restoreReason(err error) string {
	switch {
	case errors.Is(err, ErrPassphraseRequired):
		return "passphrase_required"
	case errors.Is(err, ErrPassphraseWrong):
		return "passphrase_wrong"
	case errors.Is(err, ErrUnsupportedVersion):
		return "archive_unsupported_version"
	case errors.Is(err, ErrLimits):
		return "archive_limits_exceeded"
	case errors.Is(err, ErrUnreadable):
		return "archive_unreadable"
	case errors.Is(err, ErrSecretsNotAllowed):
		return "secrets_not_allowed"
	case errors.Is(err, ErrMembersNotAllowed):
		return "members_not_allowed"
	case errors.Is(err, ErrScan):
		return "scan_failed"
	case errors.Is(err, ErrTargetSuspended):
		return "project_suspended"
	}
	return "restore_failed"
}

func readFilesIndex(o *Opened) (FilesIndex, error) {
	var index FilesIndex
	if _, present := o.Manifest.Entry(FilesIndexName); !present {
		return index, nil
	}
	data, err := o.Reader.ReadAll(FilesIndexName, MaxDefinitionsBytes)
	if err != nil {
		return index, err
	}
	if err := json.Unmarshal(data, &index); err != nil {
		return index, ErrUnreadable
	}
	for _, file := range index.Files {
		if !validHexSHA256(file.SHA256) || file.Size < 0 || file.Size > MaxFileBytes {
			return FilesIndex{}, ErrUnreadable
		}
		if _, present := o.Manifest.Entry(FilesPrefix + file.SHA256); !present {
			return FilesIndex{}, ErrUnreadable
		}
	}
	return index, nil
}

func readMemory(o *Opened, yield func(MemoryEntry) error) error {
	reader, err := o.Reader.Open(MemoryName)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	decoder := json.NewDecoder(reader)
	count := 0
	for decoder.More() {
		var entry MemoryEntry
		if err := decoder.Decode(&entry); err != nil {
			return ErrUnreadable
		}
		count++
		if count > MaxObjects*100 {
			return ErrLimits
		}
		if err := yield(entry); err != nil {
			return err
		}
	}
	return nil
}
