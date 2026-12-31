package eliteacore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The restore of chats and personal memory (issue 3920, step D).
//
// WHO WRITES A TEXT. A message is linked to an account only when the writer is
// the person who restores, or (with the platform setting on, and only for an
// archive that this installation made) a member of the target project. Every
// other writer gets a participant of their own in that chat, with no account:
// the display name of the archive as plain text (when the account still exists
// here, or the archive is from another installation), or "Former member N"
// (when the account is gone here). Such a participant is marked as restored,
// because a name in a file proves nothing about who wrote the text. The name of
// the person who restores is never put on the text of somebody else, and no
// e-mail address is written.
//
// WHAT A MESSAGE CAN DO. Nothing. A restored message has no run, no task, no
// stream, no pending approval and no pause key; its group meta holds four
// whitelisted keys and a flag. Participants are made again from the definitions
// that were restored in the same step, so a reference never names an id of the
// archive.

// chatRestoredFlag marks what a restore wrote.
const chatRestoredFlag = "restored_from_backup"

// WithAttachments sets the store for the attachment records of restored chats.
// Without it a restore cannot store attachments and refuses them.
func (k *BackupSink) WithAttachments(attachments conversations.AttachmentStore) *BackupSink {
	k.attachments = attachments
	return k
}

var _ projectbackup.ChatSink = (*BackupSink)(nil)

type userState uint8

const (
	userAbsent  userState = iota // no account row: an erased or an unknown person
	userOutside                  // an account that is not a member of the target
	userMember
)

// chatDecision is what a restore does with one chat.
type chatDecision struct {
	id       objectids.ConversationID
	reason   string // empty when the chat is restored
	users    map[string]objectids.UserID
	writers  map[string]writerName
	owner    objectids.UserID
	messages int
	// formerCount numbers the writers of this chat that have no name.
	formerCount int
}

// writerName is the shown name of a writer who is not linked to an account.
type writerName struct {
	text   string
	former int // the number of "Former member N", 0 when the writer has a name
}

// nextFormer takes the next "Former member N" of the chat.
func (d *chatDecision) nextFormer() writerName {
	d.formerCount++
	return writerName{text: fmt.Sprintf("%s %d", projectbackup.FormerMemberName, d.formerCount), former: d.formerCount}
}

// shownName cleans a name of the archive for display: plain text, one line,
// at most 80 characters.
func shownName(name string) string {
	name = strings.Join(strings.Fields(name), " ")
	if runes := []rune(name); len(runes) > 80 {
		name = string(runes[:80])
	}
	return name
}

type chatAttachmentPlan struct {
	meta   projectbackup.ChatAttachmentMeta
	reason string // empty when it is restored
	// bucket and key are where the restored bytes are, once stored.
	bucket, key string
}

// chatAnalysis is the result of the first pass over the archive. It writes
// nothing.
type chatAnalysis struct {
	decisions   map[string]*chatDecision
	attachments map[[2]string]*chatAttachmentPlan
	order       []*chatAttachmentPlan
	result      projectbackup.ChatRestoreResult
	cannot      map[string]int
	memory      []projectbackup.PersonalMemoryEntry
	memoryUsers []objectids.UserID
}

type chatRun struct {
	k      *BackupSink
	target objectids.ProjectID
	person objectids.UserID
	in     projectbackup.ChatRestore
	email  string
	now    time.Time
	days   *int
	states map[objectids.UserID]userState
}

// PlanChats says what a restore of the chats would do and writes nothing.
func (k *BackupSink) PlanChats(ctx context.Context, target objectids.ProjectID, person objectids.UserID, in projectbackup.ChatRestore) (projectbackup.ChatRestoreResult, error) {
	analysis, err := k.analyzeChats(ctx, target, person, in)
	if err != nil {
		return projectbackup.ChatRestoreResult{}, err
	}
	return analysis.finish(), nil
}

func (a *chatAnalysis) finish() projectbackup.ChatRestoreResult {
	out := a.result
	out.Cannot = nil
	for _, reason := range []string{
		projectbackup.ReasonPersonNotFound, projectbackup.ReasonPersonErased, projectbackup.ReasonRetentionWouldRemove,
		projectbackup.ReasonAttachmentNotValid, projectbackup.ReasonAttachmentTooLarge,
	} {
		if count := a.cannot[reason]; count > 0 {
			out.Cannot = append(out.Cannot, projectbackup.CannotRestore{Category: projectbackup.CategoryChats, Reason: reason, Count: count})
		}
	}
	return out
}

// chatRetentionDays reads the age after which the retention rule of the target
// removes a chat. nil keeps chats for ever.
func (k *BackupSink) chatRetentionDays(ctx context.Context, target objectids.ProjectID) (*int, error) {
	repo := repos.NewRetentionPolicyRepo(k.h.pool)
	platform, err := repo.PlatformPolicy(ctx, retention.ClassConversation)
	if err != nil {
		var api *apierr.APIError
		if errors.As(err, &api) && api.Status == 404 {
			return nil, nil // no rule is set: nothing removes a chat
		}
		return nil, err
	}
	var override *retention.Policy
	if platform.AllowProjectOverride && target.Valid() {
		overrides, err := repo.ProjectOverrides(ctx, retention.ClassConversation)
		if err != nil {
			return nil, err
		}
		if found, ok := overrides[target]; ok {
			override = &found
		}
	}
	return retention.Effective(platform, override), nil
}

func (k *BackupSink) analyzeChats(ctx context.Context, target objectids.ProjectID, person objectids.UserID, in projectbackup.ChatRestore) (*chatAnalysis, error) {
	run := &chatRun{k: k, target: target, person: person, in: in, now: time.Now().UTC(), states: map[objectids.UserID]userState{}}
	var email *string
	if err := k.h.pool.QueryRow(ctx, `SELECT u.email FROM public.auth_core__user u WHERE u.id = $1`, person).Scan(&email); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("restore: read the person: %w", err)
	}
	if email != nil {
		run.email = *email
	}
	days, err := k.chatRetentionDays(ctx, target)
	if err != nil {
		return nil, fmt.Errorf("restore: read the retention rule: %w", err)
	}
	run.days = days
	analysis := &chatAnalysis{
		decisions: map[string]*chatDecision{}, attachments: map[[2]string]*chatAttachmentPlan{}, cannot: map[string]int{},
	}
	if in.WithChats && in.Chats != nil {
		if err := run.analyzeChatLines(ctx, analysis); err != nil {
			return nil, err
		}
		run.analyzeAttachments(analysis)
	}
	if in.WithMemory && in.Memory != nil {
		if err := run.analyzeMemory(ctx, analysis); err != nil {
			return nil, err
		}
	}
	return analysis, nil
}

// state reads whether a person has an account and is a member of the target.
func (r *chatRun) state(ctx context.Context, id objectids.UserID) (userState, error) {
	if known, ok := r.states[id]; ok {
		return known, nil
	}
	var exists, member bool
	if err := r.k.h.pool.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM public.auth_core__user u WHERE u.id = $1),
		EXISTS (SELECT 1 FROM public.auth_core__project_user_role a WHERE a.user_id = $1 AND a.project_id = $2)`,
		id, r.target).Scan(&exists, &member); err != nil {
		return userAbsent, fmt.Errorf("restore: read a person: %w", err)
	}
	state := userAbsent
	switch {
	case member:
		state = userMember
	case exists:
		state = userOutside
	}
	r.states[id] = state
	return state, nil
}

// match finds the person of the target that an archive reference stands for. It
// is the person who restores, or (with the setting on) a member of the target.
// Nothing else matches: a name or an address of the archive is never used.
func (r *chatRun) match(ctx context.Context, user, email string) (objectids.UserID, error) {
	if email != "" && r.email != "" && strings.EqualFold(email, r.email) {
		return r.person, nil
	}
	id, ok := objectids.Param[objectids.UserID](user)
	if !ok {
		return objectids.UserID{}, nil
	}
	if id == r.person {
		return r.person, nil
	}
	// A member of the target is linked only under the setting, and only when
	// this installation made the archive: an id in a file from elsewhere proves
	// nothing about who wrote the text.
	if !r.in.Others || !r.in.SameInstallation || !r.target.Valid() {
		return objectids.UserID{}, nil
	}
	state, err := r.state(ctx, id)
	if err != nil {
		return objectids.UserID{}, err
	}
	if state == userMember {
		return id, nil
	}
	return objectids.UserID{}, nil
}

func (r *chatRun) analyzeChatLines(ctx context.Context, analysis *chatAnalysis) error {
	var current *chatDecision
	var head projectbackup.ChatHead
	var last time.Time
	finish := func() error {
		if current == nil {
			return nil
		}
		defer func() { current = nil }()
		if current.reason == "" && head.Private && len(current.users) == 0 {
			current.reason = projectbackup.ReasonPersonNotFound
			erased := false
			for _, participant := range head.Participants {
				if participant.Kind != "user" {
					continue
				}
				id, ok := objectids.Param[objectids.UserID](participant.User)
				if !ok {
					continue
				}
				state, err := r.state(ctx, id)
				if err != nil {
					return err
				}
				if state != userAbsent {
					erased = false
					break
				}
				erased = true
			}
			if erased {
				current.reason = projectbackup.ReasonPersonErased
			}
		}
		if current.reason == "" && r.days != nil && r.now.Sub(last) > time.Duration(*r.days)*24*time.Hour {
			current.reason = projectbackup.ReasonRetentionWouldRemove
		}
		if current.reason != "" {
			analysis.cannot[current.reason]++
			return nil
		}
		analysis.result.Chats++
		analysis.result.Messages += current.messages
		return nil
	}
	err := r.in.Chats(func(line projectbackup.ChatLine) error {
		if line.Chat != nil {
			if err := finish(); err != nil {
				return err
			}
			head, last = *line.Chat, line.Chat.CreatedAt
			current = &chatDecision{id: objectids.New[objectids.ConversationID](), users: map[string]objectids.UserID{}, writers: map[string]writerName{}}
			for _, participant := range head.Participants {
				if participant.Kind != "user" {
					continue
				}
				id, err := r.match(ctx, participant.User, participant.Email)
				if err != nil {
					return err
				}
				if id.Valid() {
					current.users[participant.Ref] = id
					if participant.User == head.Owner {
						current.owner = id
					}
					continue
				}
				name := shownName(participant.Name)
				if account, ok := objectids.Param[objectids.UserID](participant.User); ok && r.in.SameInstallation {
					state, err := r.state(ctx, account)
					if err != nil {
						return err
					}
					if state == userAbsent {
						name = "" // the account is gone here: no name
					}
				}
				if name == "" {
					current.writers[participant.Ref] = current.nextFormer()
				} else {
					current.writers[participant.Ref] = writerName{text: name}
				}
			}
			analysis.decisions[head.Ref] = current
			return nil
		}
		if current != nil {
			current.messages++
			if line.Message.CreatedAt.After(last) {
				last = line.Message.CreatedAt
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return finish()
}

// attachmentChecks says why the bytes of an attachment cannot be restored, or "".
func attachmentCheck(meta projectbackup.ChatAttachmentMeta) string {
	limits := conversations.CurrentAttachmentLimits(nil)
	if meta.Size > limits.MaxFileBytes {
		return projectbackup.ReasonAttachmentTooLarge
	}
	if _, _, err := mime.ParseMediaType(meta.ContentType); err != nil {
		return projectbackup.ReasonAttachmentNotValid
	}
	if agentexecutionapp.AttachmentKind(meta.Name) == agentexecutionapp.AttachmentKindImage && meta.Size > limits.MaxImageBytes {
		return projectbackup.ReasonAttachmentTooLarge
	}
	if meta.Name == "" || len(meta.Name) > 200 || strings.ContainsAny(meta.Name, "/\\") {
		return projectbackup.ReasonAttachmentNotValid
	}
	return ""
}

func (r *chatRun) analyzeAttachments(analysis *chatAnalysis) {
	for _, meta := range r.in.Attachments {
		decision, ok := analysis.decisions[meta.Chat]
		if !ok || decision.reason != "" || meta.Entry == "" {
			continue
		}
		plan := &chatAttachmentPlan{meta: meta, reason: attachmentCheck(meta)}
		if r.k.attachments == nil || r.k.h.store == nil {
			plan.reason = projectbackup.ReasonAttachmentNotValid
		}
		analysis.attachments[[2]string{meta.Chat, meta.Key}] = plan
		analysis.order = append(analysis.order, plan)
		if plan.reason != "" {
			analysis.cannot[plan.reason]++
			continue
		}
		analysis.result.Attachments++
	}
}

func (r *chatRun) analyzeMemory(ctx context.Context, analysis *chatAnalysis) error {
	return r.in.Memory(func(entry projectbackup.PersonalMemoryEntry) error {
		id, err := r.match(ctx, entry.User, entry.Email)
		if err != nil {
			return err
		}
		if !id.Valid() {
			analysis.cannot[projectbackup.ReasonPersonNotFound]++
			return nil
		}
		analysis.memory = append(analysis.memory, entry)
		analysis.memoryUsers = append(analysis.memoryUsers, id)
		analysis.result.PersonalMemory++
		return nil
	})
}

// storeChatAttachments stores the bytes of the restorable attachments under the
// new chat, the way an upload does: the size checks, the system bucket, the
// record and the extraction. A refusal of those checks makes that attachment a
// plain text; any other failure ends the restore. It returns what it stored so
// that a failure can remove it.
func (k *BackupSink) storeChatAttachments(ctx context.Context, target objectids.ProjectID, in projectbackup.ChatRestore, analysis *chatAnalysis) ([]storedAttachment, error) {
	var stored []storedAttachment
	for _, plan := range analysis.order {
		if plan.reason != "" {
			continue
		}
		decision := analysis.decisions[plan.meta.Chat]
		body, err := in.OpenAttachment(plan.meta.Entry)
		if err != nil {
			return stored, err
		}
		content, readErr := io.ReadAll(io.LimitReader(body, projectbackup.MaxChatAttachmentBytes+1))
		_ = body.Close()
		if readErr != nil {
			return stored, projectbackup.ErrUnreadable
		}
		if int64(len(content)) > projectbackup.MaxChatAttachmentBytes {
			return stored, projectbackup.ErrLimits
		}
		// The stored type is the bare media type, as a download then serves it
		// with the same safe headers as any upload.
		mediaType, _, parseErr := mime.ParseMediaType(plan.meta.ContentType)
		if parseErr != nil {
			mediaType = "application/octet-stream"
		}
		filepath, err := conversations.StoreConversationAttachment(ctx, k.h.store, k.attachments, target,
			decision.id.String(), plan.meta.Name, mediaType, content)
		var refusal *apierr.APIError
		if errors.As(err, &refusal) && refusal.Status == 400 {
			plan.reason = projectbackup.ReasonAttachmentNotValid
			analysis.cannot[plan.reason]++
			analysis.result.Attachments--
			continue
		}
		if err != nil {
			return stored, fmt.Errorf("restore: store a chat attachment: %w", err)
		}
		bucket, key, ok := strings.Cut(strings.TrimPrefix(filepath, "/"), "/")
		if !ok || bucket == "" || key == "" {
			return stored, errors.New("restore: the attachment store gave an unreadable path")
		}
		plan.bucket, plan.key = bucket, key
		stored = append(stored, storedAttachment{bucket: bucket, key: key})
	}
	return stored, nil
}

type storedAttachment struct{ bucket, key string }

// removeStoredAttachments takes back the attachments of a restore that failed.
// Best effort: what stays is an object that no message names, which the
// attachment sweep removes.
func (k *BackupSink) removeStoredAttachments(ctx context.Context, target objectids.ProjectID, stored []storedAttachment) {
	if len(stored) == 0 || k.h.store == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	byBucket := map[string][]string{}
	for _, item := range stored {
		if ref, err := storage.NewObjectRef(target.String(), item.bucket, item.key); err == nil {
			_ = k.h.store.Delete(ctx, ref)
		}
		byBucket[item.bucket] = append(byBucket[item.bucket], item.key)
	}
	if k.attachments == nil {
		return
	}
	for bucket, keys := range byBucket {
		if id, err := k.attachments.LookupAttachmentBucket(ctx, target, bucket); err == nil {
			_ = k.attachments.DeleteAttachmentObjects(ctx, id, keys)
		}
	}
}

// chatWriter writes the chats of one restore in the caller's transaction.
type chatWriter struct {
	tx       pgx.Tx
	s        string
	target   objectids.ProjectID
	person   objectids.UserID
	outcome  importOutcome
	analysis *chatAnalysis
	unknown  objectids.ParticipantID
	named    map[string]objectids.ParticipantID
}

// writeChats writes the chats and the personal memory that the analysis accepted.
// It runs with `elitea.sync_cascade = conversation` as the fork does, and it
// resets that before it returns.
func (k *BackupSink) writeChats(ctx context.Context, tx pgx.Tx, s string, target objectids.ProjectID, person objectids.UserID, outcome importOutcome, in projectbackup.ChatRestore, analysis *chatAnalysis) error {
	w := &chatWriter{tx: tx, s: s, target: target, person: person, outcome: outcome, analysis: analysis, named: map[string]objectids.ParticipantID{}}
	if in.WithChats && in.Chats != nil {
		if _, err := tx.Exec(ctx, `SELECT set_config('elitea.sync_cascade', 'conversation', true)`); err != nil {
			return err
		}
		if err := w.chats(ctx, in); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('elitea.sync_cascade', '', true)`); err != nil {
			return err
		}
	}
	return w.memory(ctx)
}

func (w *chatWriter) memory(ctx context.Context) error {
	for index, entry := range w.analysis.memory {
		// Switched off: a memory entry is read into prompts once it is on, so a
		// person turns on what they want back.
		if _, err := w.tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.personal_memory_entries
			(user_id, content, tags, source_conversation_uuid, enabled, created_at, updated_at)
			VALUES ($1, $2, $3, NULL, FALSE, $4, $5)`, w.s),
			w.analysis.memoryUsers[index], entry.Content, nonNilStrings(entry.Tags), entry.CreatedAt.UTC(), entry.UpdatedAt.UTC()); err != nil {
			return fmt.Errorf("restore: write a personal memory entry: %w", err)
		}
	}
	return nil
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

const participantLookup = `SELECT id FROM %s.chat_participants
	WHERE entity_name = $1::text
	  AND CASE $1::text
	        WHEN 'llm'   THEN entity_meta->>'model_name' IS NOT DISTINCT FROM $2::jsonb->>'model_name'
	        WHEN 'dummy' THEN TRUE
	        WHEN 'user'  THEN entity_meta->>'id' IS NOT DISTINCT FROM $2::jsonb->>'id'
	        ELSE entity_meta->>'id' IS NOT DISTINCT FROM $2::jsonb->>'id'
	         AND entity_meta->>'project_id' IS NOT DISTINCT FROM $2::jsonb->>'project_id'
	      END
	ORDER BY seq LIMIT 1`

// participant finds the shared participant row for an identity, or makes it.
func (w *chatWriter) participant(ctx context.Context, entity string, meta map[string]any, shown []byte) (objectids.ParticipantID, error) {
	encoded, err := json.Marshal(meta)
	if err != nil {
		return objectids.ParticipantID{}, err
	}
	var id objectids.ParticipantID
	err = w.tx.QueryRow(ctx, fmt.Sprintf(participantLookup, w.s), entity, encoded).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return id, fmt.Errorf("restore: find a participant: %w", err)
	}
	id = objectids.New[objectids.ParticipantID]()
	if _, err := w.tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.chat_participants (id, entity_name, entity_meta, meta)
		VALUES ($1, $2, $3::jsonb, $4::json)`, w.s), id, entity, encoded, shown); err != nil {
		return id, fmt.Errorf("restore: make a participant: %w", err)
	}
	return id, nil
}

// writer makes the participant of a writer who is not linked to an account. It
// is new for each chat, has no id in its meta, and is marked as restored; the
// shown text is the name or "Former member N".
func (w *chatWriter) writer(ctx context.Context, name writerName) (objectids.ParticipantID, error) {
	meta := map[string]any{"user_name": name.text, chatRestoredFlag: true}
	if name.former > 0 {
		meta["former_member"] = name.former
	}
	shown, _ := json.Marshal(meta)
	id := objectids.New[objectids.ParticipantID]()
	if _, err := w.tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.chat_participants (id, entity_name, entity_meta, meta)
		VALUES ($1, 'user', '{}'::jsonb, $2::json)`, w.s), id, shown); err != nil {
		return id, fmt.Errorf("restore: make a participant: %w", err)
	}
	return id, nil
}

// unknownWriter is the writer of a message whose author the file does not list.
func (w *chatWriter) unknownWriter(ctx context.Context, decision *chatDecision) (objectids.ParticipantID, error) {
	if w.unknown.Valid() {
		return w.unknown, nil
	}
	id, err := w.writer(ctx, decision.nextFormer())
	if err != nil {
		return id, err
	}
	w.unknown = id
	return id, nil
}

// named makes a participant of its own for an agent or a toolkit that is not in
// the target: it keeps the name as text and has no id.
func (w *chatWriter) nameOnly(ctx context.Context, name string) (objectids.ParticipantID, error) {
	if name == "" {
		name = "Agent"
	}
	if id, ok := w.named[name]; ok {
		return id, nil
	}
	shown, _ := json.Marshal(map[string]any{"name": name, chatRestoredFlag: true})
	id := objectids.New[objectids.ParticipantID]()
	if _, err := w.tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.chat_participants (id, entity_name, entity_meta, meta)
		VALUES ($1, 'dummy', '{}'::jsonb, $2::json)`, w.s), id, shown); err != nil {
		return id, fmt.Errorf("restore: make a participant: %w", err)
	}
	w.named[name] = id
	return id, nil
}

func (w *chatWriter) chats(ctx context.Context, in projectbackup.ChatRestore) error {
	var current *chatDecision
	var head projectbackup.ChatHead
	var participants map[string]objectids.ParticipantID
	var messages map[string]objectids.MessageID
	batch := &pgx.Batch{}
	flush := func() error {
		if batch.Len() == 0 {
			return nil
		}
		results := w.tx.SendBatch(ctx, batch)
		for range batch.Len() {
			if _, err := results.Exec(); err != nil {
				_ = results.Close()
				return fmt.Errorf("restore: write the messages of a chat: %w", err)
			}
		}
		batch = &pgx.Batch{}
		return results.Close()
	}
	err := in.Chats(func(line projectbackup.ChatLine) error {
		if line.Chat != nil {
			if err := flush(); err != nil {
				return err
			}
			head = *line.Chat
			current = w.analysis.decisions[head.Ref]
			if current == nil || current.reason != "" {
				current = nil
				return nil
			}
			var err error
			if participants, err = w.chatHead(ctx, current, head); err != nil {
				return err
			}
			messages = map[string]objectids.MessageID{}
			w.unknown = objectids.ParticipantID{}
			return nil
		}
		if current == nil {
			return nil
		}
		if err := w.message(ctx, batch, current, head, participants, messages, *line.Message); err != nil {
			return err
		}
		if batch.Len() >= 600 {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	return flush()
}

// chatHead writes the conversation and its participants and returns the new
// participant of each participant ref of the archive.
func (w *chatWriter) chatHead(ctx context.Context, decision *chatDecision, head projectbackup.ChatHead) (map[string]objectids.ParticipantID, error) {
	author := w.person
	if decision.owner.Valid() {
		author = decision.owner
	}
	updated := head.UpdatedAt
	if _, err := w.tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.chat_conversations
		(id, name, is_private, author_id, meta, source, instructions, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5::jsonb, 'elitea', $6, $7, $8)`, w.s),
		decision.id, head.Name, head.Private, author, []byte(`{"`+chatRestoredFlag+`":true}`),
		nilIfEmpty(head.Instructions), head.CreatedAt.UTC(), utcPtr(updated)); err != nil {
		return nil, fmt.Errorf("restore: write a chat: %w", err)
	}
	out := map[string]objectids.ParticipantID{}
	mapped := map[objectids.ParticipantID]bool{}
	mapping := func(id objectids.ParticipantID, settings map[string]any) error {
		if mapped[id] {
			return nil
		}
		mapped[id] = true
		data, _ := json.Marshal(settings)
		if _, err := w.tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.chat_participant_mapping
			(conversation_id, participant_id, entity_settings, created_at)
			VALUES ($1, $2, $3::jsonb, $4) ON CONFLICT (participant_id, conversation_id) DO NOTHING`, w.s),
			decision.id, id, data, head.CreatedAt.UTC()); err != nil {
			return fmt.Errorf("restore: map a participant: %w", err)
		}
		return nil
	}
	for _, participant := range head.Participants {
		var id objectids.ParticipantID
		var settings map[string]any
		var err error
		switch participant.Kind {
		case "user":
			if user, ok := decision.users[participant.Ref]; ok {
				id, err = w.participant(ctx, "user", map[string]any{"id": user.String()}, []byte(`{}`))
			} else {
				id, err = w.writer(ctx, decision.writers[participant.Ref])
			}
		case "application":
			if agent, ok := w.outcome.agents[participant.Entity]; ok && participant.Entity != "" {
				shown, _ := json.Marshal(map[string]any{"name": agent.name})
				id, err = w.participant(ctx, "application",
					map[string]any{"id": agent.appID.String(), "project_id": w.target.String()}, shown)
				settings = map[string]any{"version_id": agent.versionID.String()}
			} else {
				id, err = w.nameOnly(ctx, participant.Name)
			}
		case "toolkit":
			if toolkit, ok := w.outcome.toolkits[participant.Entity]; ok && participant.Entity != "" {
				shown, _ := json.Marshal(map[string]any{"name": participant.Name})
				id, err = w.participant(ctx, "toolkit",
					map[string]any{"id": toolkit.String(), "project_id": w.target.String()}, shown)
			} else {
				id, err = w.nameOnly(ctx, participant.Name)
			}
		case "llm":
			shown, _ := json.Marshal(map[string]any{"name": participant.Name})
			id, err = w.participant(ctx, "llm", map[string]any{"model_name": participant.Name}, shown)
		default:
			id, err = w.participant(ctx, "dummy", map[string]any{}, []byte(`{"name":"Elitea"}`))
		}
		if err != nil {
			return nil, err
		}
		out[participant.Ref] = id
		if err := mapping(id, settings); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func nilIfEmpty(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// message queues the rows of one message group.
func (w *chatWriter) message(ctx context.Context, batch *pgx.Batch, decision *chatDecision, head projectbackup.ChatHead, participants map[string]objectids.ParticipantID, messages map[string]objectids.MessageID, message projectbackup.ChatMessage) error {
	author, ok := participants[message.Author]
	if !ok {
		// An author that the head does not list is a forged or a broken ref: it
		// is a former member, never the person who restores.
		var err error
		if author, err = w.unknownWriter(ctx, decision); err != nil {
			return err
		}
	}
	var sentTo *objectids.ParticipantID
	if id, found := participants[message.SentTo]; found && message.SentTo != "" {
		sentTo = &id
	}
	addressed := []objectids.ParticipantID{}
	for _, ref := range message.AddressedTo {
		if id, found := participants[ref]; found {
			addressed = append(addressed, id)
		}
	}
	var replyTo *objectids.MessageID
	if id, found := messages[message.ReplyTo]; found && message.ReplyTo != "" {
		replyTo = &id
	}
	id := objectids.New[objectids.MessageID]()
	messages[message.Ref] = id
	meta := map[string]any{chatRestoredFlag: true}
	if message.IsError {
		meta["is_error"] = true
		if message.Error != "" {
			meta["error"] = message.Error
		}
		if message.ErrorCode != "" {
			meta["error_code"] = message.ErrorCode
		}
	}
	if parent, found := messages[message.Parent]; found && message.Parent != "" {
		meta["parent_message_id"] = parent.String()
	}
	encoded, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	created := message.CreatedAt.UTC()
	batch.Queue(fmt.Sprintf(`INSERT INTO %s.chat_message_group
		(id, author_participant_id, conversation_id, sent_to_id, reply_to_id, meta, is_streaming, created_at, updated_at,
		 task_id, addressed_to, visibility)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, FALSE, $7, $8, NULL, $9::uuid[], $10)`, w.s),
		id, author, decision.id, sentTo, replyTo, encoded, created, utcPtr(message.UpdatedAt), addressed, message.Visibility)
	for order, item := range message.Items {
		itemID := objectids.New[objectids.ObjectID]()
		kind := ""
		switch item.Type {
		case projectbackup.ItemText:
			kind = "text_message"
		case projectbackup.ItemCanvas:
			kind = "canvas_message"
		case projectbackup.ItemAttachment:
			kind = "attachment_message"
		default:
			continue
		}
		var plan *chatAttachmentPlan
		if item.Type == projectbackup.ItemAttachment {
			plan = w.analysis.attachments[[2]string{head.Ref, item.Attachment.Key}]
			if plan == nil || plan.reason != "" || plan.key == "" {
				// The bytes were not carried or not restored: the message keeps
				// a plain text where the file was.
				kind = "text_message"
				item = projectbackup.ChatItem{Type: projectbackup.ItemText, Text: "[attachment not restored: " + item.Attachment.Name + "]"}
				plan = nil
			}
		}
		batch.Queue(fmt.Sprintf(`INSERT INTO %s.chat_message_items
			(id, item_type, order_index, meta, created_at, updated_at, message_group_id)
			VALUES ($1, $2, $3, '{}'::jsonb, $4, $4, $5)`, w.s), itemID, kind, order, created, id)
		switch kind {
		case "text_message":
			batch.Queue(fmt.Sprintf(`INSERT INTO %s.chat_messages_text (id, content) VALUES ($1, $2)`, w.s), itemID, item.Text)
		case "attachment_message":
			kindName := agentexecutionapp.AttachmentKind(plan.meta.Name)
			content, _ := json.Marshal([]map[string]any{{"type": "text", "text": "Bucket: " + plan.bucket + "\nFilename: " + plan.key + "\nfilepath: /" + plan.bucket + "/" + plan.key}})
			batch.Queue(fmt.Sprintf(`INSERT INTO %s.chat_messages_attachment (id, name, bucket, attachment_type, content)
				VALUES ($1, $2, $3, $4, $5::json)`, w.s), itemID, plan.key, plan.bucket, kindName, content)
		case "canvas_message":
			batch.Queue(fmt.Sprintf(`INSERT INTO %s.chat_messages_canvas (id, name, canvas_type) VALUES ($1, $2, $3)`, w.s),
				itemID, item.Canvas.Name, nonEmpty(item.Canvas.Type, "code"))
			for _, version := range item.Canvas.Versions {
				batch.Queue(fmt.Sprintf(`INSERT INTO %s.chat_canvas_versions (code_language, canvas_content, canvas_item_id, created_at)
					VALUES ($1, $2, $3, $4)`, w.s), nilIfEmpty(version.Language), version.Content, itemID, version.CreatedAt.UTC())
			}
		}
	}
	return nil
}

func nonEmpty(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
