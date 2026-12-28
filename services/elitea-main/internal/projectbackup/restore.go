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
	"sort"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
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
	// A file that is not encrypted never carries a value: it is refused here,
	// with a reason the person can read, not at the start of the restore.
	if _, present := o.Manifest.Entry(SecretsName); present && o.sealed == nil {
		return Plan{}, ErrSecretsNotEncrypted
	}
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
	plan.Reconnect.EnterAgain, plan.Reconnect.SecretHosts = reconnectFromManifest(o.Manifest)
	if checker, ok := sink.(ModelChecker); ok && target.Valid() {
		if missing, err := checker.ModelsMissing(ctx, target, defs); err == nil {
			plan.Reconnect.ModelsMissing = missing
		}
	}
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
	// The numbers of the other categories, so the table says what each one holds
	// (names and counts only; a value of a secret is never read here).
	for _, held := range []struct {
		category Category
		kind     string
	}{{CategorySecrets, "secret"}, {CategoryAgentMemory, "memory"}, {CategoryRunHistory, "run"}} {
		if o.Manifest.Included(held.category) {
			count := o.Manifest.Count(held.category)
			if held.category == CategorySecrets {
				// The count of the category holds the credentials too; the table
				// shows them on their own row.
				credentials := 0
				for _, record := range o.Manifest.Counts {
					if record.Type == "credentials" && record.Count > 0 && record.Count <= count {
						credentials = record.Count
					}
				}
				count -= credentials
				if credentials > 0 {
					plan.Objects = append(plan.Objects, ObjectPlan{Type: "credential", Create: credentials})
				}
			}
			plan.Objects = append(plan.Objects, ObjectPlan{Type: held.kind, Create: count})
		}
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

// FailedPart is a part of a restore that failed after the objects were written.
type FailedPart struct {
	Part   string `json:"part"`
	Reason string `json:"reason"`
}

// restoreState is what the applied marker holds. The sink writes the objects
// and what was skipped in the transaction of the objects; each step after it
// adds what it did, so that a job that is taken again repeats none of them.
type restoreState struct {
	ModelsMissing []string        `json:"models_missing,omitempty"`
	Objects       []ObjectPlan    `json:"objects"`
	Skipped       []Skipped       `json:"skipped"`
	Secrets       *SecretsOutcome `json:"secrets,omitempty"`
	Members       *MembersOutcome `json:"members,omitempty"`
	Failed        []FailedPart    `json:"failed_parts,omitempty"`
	Done          []string        `json:"steps_done,omitempty"`
	// CarriedTitles and CarriedNames are what the restore wrote of saved
	// credentials and secrets (by the old title and the old name), so a job that
	// is taken again takes them off the list to connect again.
	CarriedTitles []string `json:"carried_titles,omitempty"`
	CarriedNames  []string `json:"carried_names,omitempty"`
}

// MarkAppliedArgs is the statement and the arguments with which a sink marks a
// restore as applied INSIDE the transaction of the objects: the marker and the
// objects commit together or not at all.
func MarkAppliedArgs(jobID string, result ApplyResult) (string, []any) {
	data, err := json.Marshal(restoreState{Objects: result.Objects, Skipped: result.Skipped, ModelsMissing: result.ModelsMissing})
	if err != nil {
		data = []byte("{}")
	}
	return MarkAppliedSQL, []any{jobID, string(data)}
}

// JobAuthority answers whether a person may still do what a queued job was
// queued for. It is asked when a worker takes the job, because the person's
// rights, the project or the account may have changed since the request.
type JobAuthority interface {
	StillMay(ctx context.Context, job Job) error
}

// ErrNoLongerAllowed means the person lost the right to run the job, or the
// project or the account is suspended, between the request and the claim.
var ErrNoLongerAllowed = errors.New("projectbackup: the person may no longer run this job")

// RunRestore applies one restore job.
//
// Before the objects are written a failure leaves nothing: the objects are one
// transaction in the sink, and a project that this restore made is removed.
// The transaction also writes the applied marker. After it the objects stay:
// a job that is taken again with the marker only finishes the parts that are
// left (passwords and keys, members), each of which repeats without doubles,
// and a part that fails ends the job as `partial` with the full report, never
// as a plain failure and never with the objects applied a second time.
func (s *Service) RunRestore(ctx context.Context, sink Sink, job Job, archive Archive, check func(int, int) (bool, error)) error {
	reason := ""
	var made objectids.ProjectID
	applied := job.AppliedAt != nil
	var state restoreState
	if applied && len(job.Applied) > 0 {
		_ = json.Unmarshal(job.Applied, &state)
	}
	var reconnect Reconnect
	// What a restore wrote before its objects, outside their transaction: the
	// project, the person and whether to clean up when the job does not finish.
	var credTarget objectids.ProjectID
	var credPerson objectids.UserID
	credWritten, cleanupFailed := false, false
	var notChosenList []NotChosen
	var manifestOfFile Manifest
	var sourceProject string
	var sourceCreated any
	report := func() map[string]any {
		objects := append([]ObjectPlan(nil), state.Objects...)
		skipped := append([]Skipped(nil), state.Skipped...)
		rec := reconnect
		rec.ModelsMissing = state.ModelsMissing
		for _, object := range state.Objects {
			switch object.Type {
			case "memory":
				rec.PendingMemory = object.Create
			case "personal_memory":
				rec.DisabledMemory = object.Create
			}
		}
		if state.Secrets != nil {
			objects = append(objects, ObjectPlan{Type: "secret", Create: state.Secrets.Written})
			rec.SecretsKept, rec.HostsMissing = state.Secrets.Existing, state.Secrets.HostsMissing
			if state.Secrets.Invalid > 0 {
				skipped = append(skipped, Skipped{Category: CategorySecrets, Reason: "secret_not_valid", Count: state.Secrets.Invalid})
			}
		}
		if state.Members != nil {
			objects = append(objects, ObjectPlan{Type: "member", Create: state.Members.Added})
			skipped = append(skipped, state.Members.Skipped...)
			rec.MembersNotFound = state.Members.NotFound
		}
		// What the person chose is in the table (a row with 0 when nothing was
		// written), and what the file holds and the person did not choose is
		// listed: the result is never silent about a difference to the preview.
		objects = completeRows(objects, manifestOfFile, job.Categories)
		out := map[string]any{"objects": objects, "skipped": skipped, "reconnect": rec,
			"source_project": sourceProject, "source_created_at": sourceCreated}
		if len(notChosenList) > 0 {
			out["not_chosen"] = notChosenList
		}
		if len(state.Failed) > 0 {
			out["failed_parts"] = state.Failed
		}
		if cleanupFailed {
			out["credentials_cleanup_failed"] = true
		}
		return out
	}
	defer func() {
		if reason == "" {
			return
		}
		background := context.WithoutCancel(ctx)
		if applied {
			// The objects are written: the project stays, and the job ends with
			// the report of what was done and what was not.
			_ = s.Store.Finish(background, job.ID, s.Owner, StatePartial, reason, "", report())
			s.event(ctx, job, "project.restore.partial", map[string]any{"reason": reason})
			return
		}
		// The answer of the apply may be lost after its commit: the job row is
		// the truth. A job that is marked applied has its objects, so nothing is
		// removed and the job ends as partial. A job that cannot be read removes
		// nothing now: the sweep finishes the cleanup from the saved ledger.
		current, readErr := s.Store.Job(background, job.Project, job.ID)
		if readErr == nil && current.AppliedAt != nil {
			_ = s.Store.Finish(background, job.ID, s.Owner, StatePartial, reason, "", report())
			s.event(ctx, job, "project.restore.partial", map[string]any{"reason": reason})
			return
		}
		switch {
		case readErr != nil:
			cleanupFailed = made.Valid() || credWritten
		case made.Valid():
			_ = sink.RemoveProject(background, made)
		case credWritten:
			// The credentials and values written before the objects go again. A
			// restore into a new project loses its project whole; here the
			// project stays, so they are removed one by one.
			led, _ := ledgerOf(current)
			cleanupFailed = !s.removeJobCredentials(background, credTarget, credPerson, job.ID, led)
		}
		failState := StateFailed
		if reason == "canceled" {
			failState = StateCanceled
		}
		failReport := map[string]any{}
		if cleanupFailed {
			failReport["credentials_cleanup_failed"] = true
		}
		_ = s.Store.Finish(background, job.ID, s.Owner, failState, reason, "", failReport)
		s.event(ctx, job, "project.restore.failed", map[string]any{"reason": reason})
	}()
	fail := func(r string, cause error) error { reason = r; return cause }

	person, ok := objectids.Param[objectids.UserID](job.CreatedBy)
	if !ok {
		return fail(jobReason(faults.BackupFailed), errors.New("projectbackup: the person id is not valid"))
	}
	// The right is asked on every claim. Before the apply a refusal stops the
	// job. After it the objects stay, and every part that is left is recorded
	// as not run: a person who may no longer restore writes no secret and no
	// member.
	denied := false
	if s.Authority != nil {
		if err := s.Authority.StillMay(ctx, job); err != nil {
			if !applied {
				return fail(jobReason(faults.BackupNoLongerAllowed), err)
			}
			denied = true
		}
	}
	var key *Key
	if job.Encrypted {
		if s.Sealer == nil || len(job.SealedKey) == 0 {
			return fail(jobReason(faults.BackupPassphraseRequired), ErrPassphraseRequired)
		}
		plain, err := s.Sealer.Open(job.SealedKey, SealAAD(job.ID))
		if err != nil {
			return fail(jobReason(faults.BackupFailed), errors.New("projectbackup: the sealed key cannot be opened"))
		}
		parsed, err := ParseKey(plain)
		clear(plain)
		if err != nil {
			return fail(jobReason(faults.BackupFailed), err)
		}
		defer parsed.Destroy()
		key = &parsed
	}
	opened, err := s.OpenArchive(ctx, archive.Project, archive, key)
	if err != nil {
		return fail(restoreReason(err), err)
	}
	defer opened.Close()
	manifestOfFile = opened.Manifest
	notChosenList = notChosenOf(opened.Manifest, job.Categories)
	if cancel, cerr := tickCheck(check, 1, 4); !applied && (cerr != nil || cancel) {
		return fail("canceled", ErrCanceled)
	}
	defs, err := readDefinitions(opened)
	if err != nil {
		return fail(restoreReason(err), err)
	}
	sourceProject, sourceCreated = opened.Manifest.SourceProject, opened.Manifest.CreatedAt
	var target objectids.ProjectID
	switch job.TargetMode {
	case TargetNewProject:
		// The handler made the project (it holds the person's request and
		// e-mail) and named it on the job. A restore that fails before the
		// objects are written removes it; one that applied keeps it.
		if job.TargetProject == nil {
			return fail(jobReason(faults.BackupFailed), errors.New("projectbackup: no target project"))
		}
		parsed, ok := objectids.Param[objectids.ProjectID](*job.TargetProject)
		if !ok {
			return fail(jobReason(faults.BackupFailed), errors.New("projectbackup: the target project id is not valid"))
		}
		target = parsed
		if !applied {
			made = parsed
		}
	case TargetThisProject:
		parsed, ok := objectids.Param[objectids.ProjectID](job.Project)
		if !ok {
			return fail(jobReason(faults.BackupFailed), errors.New("projectbackup: the project id is not valid"))
		}
		target = parsed
	default:
		return fail(jobReason(faults.BackupFailed), errors.New("projectbackup: no restore target"))
	}
	reconnect = ComputeReconnect(defs)
	reconnect.EnterAgain, reconnect.SecretHosts = reconnectFromManifest(opened.Manifest)
	if applied {
		subtractWritten(&reconnect, state.CarriedTitles, state.CarriedNames)
	}

	// Passwords and keys: the platform setting and the person's rights are read
	// again before anything is written, and again directly before the values are
	// written; an unencrypted archive that holds them is refused whole.
	var secrets SecretsFile
	secretsLoaded := false
	credentialsWritten, credentialsInvalid, credentialsNotAllowed, credentialsInFile := 0, 0, 0, 0
	withSecrets := opened.Manifest.Included(CategorySecrets) && wants(job.Categories, CategorySecrets)
	if !applied {
		if withSecrets {
			if err := s.allowSecrets(ctx, target, person, SecretsRestore); err != nil {
				return fail(restoreReason(err), err)
			}
			if secrets, err = readSecrets(opened, job.Encrypted); err != nil {
				return fail(restoreReason(err), err)
			}
			secretsLoaded = true
			// A job that is taken again after a try that did not finish starts
			// clean: what that try wrote is removed first, so no copy is made.
			credTarget, credPerson = target, person
			if led, had := ledgerOf(job); had {
				if !s.removeJobCredentials(ctx, target, person, job.ID, led) {
					return fail(jobReason(faults.BackupRestoreFailed), errors.New("projectbackup: what an earlier try wrote could not be removed"))
				}
			}
		} else if _, present := opened.Manifest.Entry(SecretsName); present && !job.Encrypted {
			return fail(jobReason(faults.BackupArchiveUnreadable), ErrUnreadable)
		}
		// Saved credentials and the values behind them are written first, so that
		// the toolkits and agents are bound to them and the agents find their
		// models. Nothing is called outside the platform.
		var keptTitles, keptSecrets, carriedTitles, carriedNames []string
		if withSecrets && (len(secrets.Credentials) > 0 || len(secrets.HiddenSecrets) > 0) {
			credWritten = true
			outcome, err := s.restoreCredentials(ctx, target, person, job.ID, &secrets, &defs)
			if err != nil {
				return fail(restoreReason(err), err)
			}
			credentialsWritten, credentialsInvalid, credentialsNotAllowed, credentialsInFile = outcome.Written, outcome.NotValid, outcome.NotAllowed, len(secrets.Credentials)
			for old, now := range outcome.Titles {
				carriedTitles = append(carriedTitles, old)
				keptTitles = append(keptTitles, now)
			}
			for old := range outcome.Names {
				carriedNames = append(carriedNames, old)
			}
			for fresh := range outcome.Kept {
				keptSecrets = append(keptSecrets, fresh)
			}
			sort.Strings(carriedTitles)
			sort.Strings(carriedNames)
		}
		if withSecrets {
			// The named secrets that this restore is about to write (the target
			// does not hold them): toolkits may refer to exactly these.
			written, err := s.writableSecrets(ctx, target, secrets)
			if err != nil {
				return fail(jobReason(faults.BackupRestoreFailed), err)
			}
			keptSecrets = append(keptSecrets, written...)
			carriedNames = append(carriedNames, written...)
			subtractWritten(&reconnect, carriedTitles, carriedNames)
		}
		taken, err := sink.TakenNames(ctx, target)
		if err != nil {
			return fail(jobReason(faults.BackupRestoreFailed), err)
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
		input := ApplyInput{
			JobID: job.ID, Target: target, Person: person, Definitions: defs, Files: index.Files, WithMemory: withMemory,
			OpenFile: func(sha string) (io.ReadCloser, error) { return opened.Reader.Open(FilesPrefix + sha) },
			// With passwords and keys the toolkits keep their references to
			// credentials and secrets, which a restore has written.
			KeptTitles:  keptTitles,
			KeptSecrets: keptSecrets,
			NewProject:  job.TargetMode == TargetNewProject,
		}
		if withMemory {
			input.Memory = func(yield func(MemoryEntry) error) error { return readMemory(opened, yield) }
		}
		if opened.Manifest.Included(CategoryChats) && wants(job.Categories, CategoryChats) {
			if _, ok := sink.(ChatSink); !ok || !s.Builds(CategoryChats) {
				return fail(jobReason(faults.BackupRestoreFailed), errors.New("projectbackup: this installation cannot restore chats"))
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
		result, applyErr := sink.Apply(ctx, input)
		if applyErr != nil {
			// A commit that failed on the way back may have gone through: the
			// marker says. Only a job without it is a failed one.
			current, readErr := s.Store.Job(context.WithoutCancel(ctx), job.Project, job.ID)
			if readErr != nil || current.AppliedAt == nil {
				if errors.Is(applyErr, ErrTargetSuspended) {
					return fail(restoreReason(applyErr), applyErr)
				}
				return fail(jobReason(faults.BackupRestoreFailed), applyErr)
			}
			_ = json.Unmarshal(current.Applied, &state)
		} else {
			state = restoreState{Objects: result.Objects, Skipped: result.Skipped, ModelsMissing: result.ModelsMissing}
			// A sink that wrote the marker itself makes this a no-op.
			_ = s.Store.MarkApplied(context.WithoutCancel(ctx), job.ID, state)
		}
		if credentialsInFile > 0 {
			state.Objects = append(state.Objects, ObjectPlan{Type: "credential", Create: credentialsWritten, Skip: credentialsInFile - credentialsWritten})
		}
		if credentialsInvalid > 0 {
			state.Skipped = append(state.Skipped, Skipped{Category: CategorySecrets, Reason: "credential_not_valid", Count: credentialsInvalid})
		}
		if credentialsNotAllowed > 0 {
			state.Skipped = append(state.Skipped, Skipped{Category: CategorySecrets, Reason: "credential_not_allowed", Count: credentialsNotAllowed})
		}
		state.CarriedTitles, state.CarriedNames = carriedTitles, carriedNames
		_ = s.Store.SaveApplied(context.WithoutCancel(ctx), job.ID, state)
		applied, made = true, objectids.ProjectID{}
	}

	// From here the objects are written. Each part is repeatable, is skipped
	// when its record says it is done, and a failure of one names the part and
	// goes on to the next.
	part := func(name string, run func() error) {
		if slices.Contains(state.Done, name) {
			return
		}
		step := run
		if denied {
			step = func() error { return ErrNoLongerAllowed }
		}
		if err := step(); err != nil {
			state.Failed = append(slices.DeleteFunc(state.Failed, func(f FailedPart) bool { return f.Part == name }),
				FailedPart{Part: name, Reason: partReason(name, err)})
			_ = s.Store.SaveApplied(context.WithoutCancel(ctx), job.ID, state)
			return
		}
		state.Failed = slices.DeleteFunc(state.Failed, func(f FailedPart) bool { return f.Part == name })
		state.Done = append(state.Done, name)
		_ = s.Store.SaveApplied(context.WithoutCancel(ctx), job.ID, state)
	}
	if withSecrets {
		part("secrets", func() error {
			if err := s.allowSecrets(ctx, target, person, SecretsRestore); err != nil {
				return err
			}
			if !secretsLoaded {
				var readErr error
				if secrets, readErr = readSecrets(opened, job.Encrypted); readErr != nil {
					return readErr
				}
			}
			outcome, err := s.restoreSecrets(ctx, target, secrets)
			clear(secrets.Secrets)
			if err != nil {
				return err
			}
			state.Secrets = &outcome
			return nil
		})
	}
	if opened.Manifest.Included(CategoryMembers) && wants(job.Categories, CategoryMembers) {
		part("members", func() error {
			outcome, err := s.restoreMembers(ctx, opened, target, person)
			if err != nil {
				return err
			}
			outcome.People = nil
			state.Members = &outcome
			return nil
		})
	}
	if len(state.Failed) > 0 {
		reason = jobReason(faults.BackupRestoreIncomplete)
		return errors.New("projectbackup: a part of the restore failed")
	}
	if err := s.Store.Finish(ctx, job.ID, s.Owner, StateSucceeded, "", "", report()); err != nil {
		reason = jobReason(faults.BackupFailed)
		return err
	}
	s.event(ctx, job, "project.restore.completed", map[string]any{"target": target.String(), "mode": job.TargetMode, "restored_secrets": (state.Secrets != nil && state.Secrets.Written > 0) || credentialsWritten > 0})
	return nil
}

// partReason is the fixed code of a part that failed after the apply. It never
// carries the text of the error: that may name a secret.
func partReason(part string, err error) string {
	switch {
	case errors.Is(err, ErrNoLongerAllowed):
		return string(faults.BackupNoLongerAllowed)
	case errors.Is(err, ErrSecretsNotAllowed):
		return string(faults.BackupSecretsNotAllowed)
	case errors.Is(err, ErrMembersNotAllowed):
		return string(faults.BackupMembersNotAllowed)
	case errors.Is(err, ErrUnreadable), errors.Is(err, ErrPassphraseWrong), errors.Is(err, ErrPassphraseRequired):
		return string(faults.BackupArchiveUnreadable)
	}
	return string(faults.BackupRestoreFailed)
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

// jobReason is a fault code as the reason of a job: the bare word, without the
// name of the area.
func jobReason(code faults.Code) string {
	return strings.TrimPrefix(string(code), "backup.")
}

func restoreReason(err error) string {
	switch {
	case errors.Is(err, ErrPassphraseRequired):
		return jobReason(faults.BackupPassphraseRequired)
	case errors.Is(err, ErrPassphraseWrong):
		return jobReason(faults.BackupPassphraseWrong)
	case errors.Is(err, ErrUnsupportedVersion):
		return jobReason(faults.BackupArchiveUnsupportedVersion)
	case errors.Is(err, ErrLimits):
		return jobReason(faults.BackupArchiveLimitsExceeded)
	case errors.Is(err, ErrUnreadable):
		return jobReason(faults.BackupArchiveUnreadable)
	case errors.Is(err, ErrSecretsNotAllowed):
		return jobReason(faults.BackupSecretsNotAllowed)
	case errors.Is(err, ErrMembersNotAllowed):
		return jobReason(faults.BackupMembersNotAllowed)
	case errors.Is(err, ErrScan):
		return jobReason(faults.BackupScanFailed)
	case errors.Is(err, ErrTargetSuspended):
		return jobReason(faults.BackupProjectSuspended)
	}
	return jobReason(faults.BackupRestoreFailed)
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

// NotChosen is a category that the file holds and the person did not choose.
type NotChosen struct {
	Category Category `json:"category"`
	Count    int      `json:"count"`
}

// notChosenOf lists the categories of the file that the person did not choose,
// with the number the file holds. The definitions are always restored.
func notChosenOf(m Manifest, chosen []string) []NotChosen {
	var out []NotChosen
	for _, category := range AllCategories {
		if category != CategoryDefinitions && m.Included(category) && !wants(chosen, category) {
			out = append(out, NotChosen{Category: category, Count: m.Count(category)})
		}
	}
	return out
}

// completeRows adds a row of 0 for each chosen category of the file that has no
// row, so that a chosen category is never missing from the table of the result.
func completeRows(objects []ObjectPlan, m Manifest, chosen []string) []ObjectPlan {
	for _, held := range []struct {
		category Category
		kind     string
	}{{CategorySecrets, "secret"}, {CategoryAgentMemory, "memory"}, {CategoryChats, "chat"}, {CategoryMembers, "member"}, {CategoryRunHistory, "run"}} {
		if !m.Included(held.category) || !wants(chosen, held.category) {
			continue
		}
		if !slices.ContainsFunc(objects, func(o ObjectPlan) bool { return o.Type == held.kind }) {
			objects = append(objects, ObjectPlan{Type: held.kind})
		}
	}
	return objects
}
