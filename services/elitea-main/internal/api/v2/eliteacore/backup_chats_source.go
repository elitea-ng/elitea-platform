package eliteacore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/chatauthority"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// chatPageSize is how many message groups one read takes. A chat of any length
// is read in pages and handed on line by line.
const chatPageSize = 200

// BackupChatSource reads the chats and the personal memory of a project for a
// backup (issue 3920, step D). Like BackupSource it never selects *: each
// statement names its columns. It carries only conversations that the elitea
// chat page lists (source 'elitea'): the support, evaluation, heartbeat, local
// work and tool test chats are not the person's chats.
type BackupChatSource struct {
	h           *Handler
	attachments conversations.AttachmentStore
}

// NewBackupChatSource builds the reader. attachments is the store that the chat
// routes use for attachment metadata; the bytes come from the handler's object
// store. A source without either carries chats without attachment bytes.
func NewBackupChatSource(h *Handler, attachments conversations.AttachmentStore) *BackupChatSource {
	return &BackupChatSource{h: h, attachments: attachments}
}

var _ projectbackup.ChatSource = (*BackupChatSource)(nil)

// selectionPredicate is the SQL condition of the conversations that a selection
// carries, on alias c with the person as parameter $1. The person's own chats
// and the shared ones are what the chat list shows them; with others on, every
// elitea chat of the project. It is the one rule that PlanChats and ReadChat
// both use, so a chat that was not planned cannot be read.
func selectionPredicate(schema string, sel projectbackup.ChatSelection) (string, []any) {
	if sel.Others {
		return `(c.source = 'elitea' AND $1::text <> '')`, []any{sel.Person.String()}
	}
	scope := chatauthority.Scope{ActorID: sel.Person}
	visible, args := scope.Predicate(schema, "c", 1, chatauthority.Listing)
	return `(c.source = 'elitea' AND ` + visible + `)`, args
}

// PlanChats lists the chats of the selection and counts the private chats of
// others that were left out.
func (b *BackupChatSource) PlanChats(ctx context.Context, project objectids.ProjectID, sel projectbackup.ChatSelection) (projectbackup.ChatPlan, error) {
	var plan projectbackup.ChatPlan
	if b.h.pool == nil {
		return plan, errors.New("backup: no database pool")
	}
	if !sel.Person.Valid() {
		return plan, errors.New("backup: the person id is not valid")
	}
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return plan, err
	}
	condition, args := selectionPredicate(s, sel)
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT c.id FROM %s.chat_conversations c WHERE %s
		ORDER BY c.created_at, c.id LIMIT %d`, s, condition, projectbackup.MaxChats+1), args...)
	if err != nil {
		return plan, fmt.Errorf("backup: list the chats: %w", err)
	}
	for rows.Next() {
		var id objectids.ConversationID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return plan, fmt.Errorf("backup: scan a chat: %w", err)
		}
		plan.Chats = append(plan.Chats, id.String())
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return plan, fmt.Errorf("backup: read the chats: %w", err)
	}
	if len(plan.Chats) > projectbackup.MaxChats {
		return plan, projectbackup.ErrLimits
	}
	var total, other int
	if err := b.h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT count(*) FILTER (WHERE c.source = 'elitea'), count(*) FILTER (WHERE c.source <> 'elitea') FROM %s.chat_conversations c`, s)).Scan(&total, &other); err != nil {
		return plan, fmt.Errorf("backup: count the chats: %w", err)
	}
	plan.OtherSources = other
	if !sel.Others {
		plan.LeftOut = max(0, total-len(plan.Chats))
	}
	return plan, nil
}

// chatParticipantRow is a participant as the database holds it.
type chatParticipantRow struct {
	id     objectids.ParticipantID
	entity string
	meta   map[string]any
	shown  map[string]any
}

// ReadChat reads one chat: its head, then its messages in pages.
func (b *BackupChatSource) ReadChat(ctx context.Context, project objectids.ProjectID, sel projectbackup.ChatSelection, chat string, yield func(projectbackup.ChatLine) error) error {
	id, ok := objectids.Param[objectids.ConversationID](chat)
	if !ok {
		return projectbackup.ErrUnreadable
	}
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return err
	}
	condition, args := selectionPredicate(s, sel)
	args = append(args, id)
	idParam := len(args)

	var head projectbackup.ChatHead
	var instructions *string
	var owner objectids.UserID
	var updated *time.Time
	err = b.h.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT c.name, c.is_private, c.instructions, c.author_id, c.created_at, c.updated_at
		FROM %[1]s.chat_conversations c WHERE %[2]s AND c.id = $%[3]d`, s, condition, idParam), args...).
		Scan(&head.Name, &head.Private, &instructions, &owner, &head.CreatedAt, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return projectbackup.ErrUnreadable // not in the selection: it was not planned
	}
	if err != nil {
		return fmt.Errorf("backup: read a chat: %w", err)
	}
	if instructions != nil {
		head.Instructions = *instructions
	}
	head.UpdatedAt = updated
	if owner.Valid() {
		head.Owner = owner.String()
	}

	participants, err := b.chatParticipants(ctx, s, id)
	if err != nil {
		return err
	}
	refs := map[objectids.ParticipantID]string{}
	email := ""
	for index, row := range participants {
		ref := fmt.Sprintf("p%d", index+1)
		refs[row.id] = ref
		participant := projectbackup.ChatParticipant{Ref: ref, Kind: row.entity}
		switch row.entity {
		case "user":
			participant.User, _ = row.meta["id"].(string)
			// The display name is kept as plain text: a restore shows it for a
			// writer who is not linked to an account.
			participant.Name, _ = row.shown["user_name"].(string)
			if participant.User == sel.Person.String() {
				if email == "" {
					email = b.personEmail(ctx, sel.Person)
				}
				participant.Email = email
			}
		case "application", "toolkit":
			participant.EntityID = anyText(row.meta["id"])
			participant.EntityProject = anyText(row.meta["project_id"])
			participant.Name, _ = row.shown["name"].(string)
		case "llm":
			participant.Name, _ = row.meta["model_name"].(string)
		case "dummy":
		default:
			participant.Kind = "dummy"
		}
		head.Participants = append(head.Participants, participant)
	}
	if err := yield(projectbackup.ChatLine{Chat: &head}); err != nil {
		return err
	}

	seen := map[objectids.MessageID]string{}
	var afterTime *time.Time
	var afterSeq int64
	for {
		page, last, lastSeq, err := b.chatPage(ctx, s, id, afterTime, afterSeq, refs, seen)
		if err != nil {
			return err
		}
		for index := range page {
			if err := yield(projectbackup.ChatLine{Message: &page[index]}); err != nil {
				return err
			}
		}
		if len(page) < chatPageSize {
			return nil
		}
		afterTime, afterSeq = &last, lastSeq
	}
}

// chatParticipants reads the participants that a chat names: the mapped ones
// and the ones that wrote or received a message.
func (b *BackupChatSource) chatParticipants(ctx context.Context, s string, id objectids.ConversationID) ([]chatParticipantRow, error) {
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT p.id, p.entity_name, p.entity_meta, p.meta::jsonb
		FROM %[1]s.chat_participants p
		WHERE p.id IN (
		    SELECT m.participant_id FROM %[1]s.chat_participant_mapping m WHERE m.conversation_id = $1
		    UNION SELECT g.author_participant_id FROM %[1]s.chat_message_group g WHERE g.conversation_id = $1
		    UNION SELECT g.sent_to_id FROM %[1]s.chat_message_group g WHERE g.conversation_id = $1 AND g.sent_to_id IS NOT NULL)
		ORDER BY p.seq LIMIT %[2]d`, s, 65), id)
	if err != nil {
		return nil, fmt.Errorf("backup: read the participants of a chat: %w", err)
	}
	defer rows.Close()
	var out []chatParticipantRow
	for rows.Next() {
		var row chatParticipantRow
		var meta, shown []byte
		if err := rows.Scan(&row.id, &row.entity, &meta, &shown); err != nil {
			return nil, fmt.Errorf("backup: scan a participant: %w", err)
		}
		_ = json.Unmarshal(meta, &row.meta)
		_ = json.Unmarshal(shown, &row.shown)
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("backup: read the participants of a chat: %w", err)
	}
	if len(out) > 64 {
		return nil, projectbackup.ErrLimits
	}
	return out, nil
}

// personEmail reads the e-mail address of the person who makes the backup, so a
// restore into another installation can find them again. Empty when unknown.
func (b *BackupChatSource) personEmail(ctx context.Context, person objectids.UserID) string {
	var email *string
	if err := b.h.pool.QueryRow(ctx, `SELECT u.email FROM public.auth_core__user u WHERE u.id = $1`, person).Scan(&email); err != nil || email == nil {
		return ""
	}
	return *email
}

type chatGroupRow struct {
	id      objectids.MessageID
	seq     int64
	author  objectids.ParticipantID
	sentTo  *objectids.ParticipantID
	replyTo *objectids.MessageID
	meta    map[string]any
	created time.Time
	updated *time.Time
	address []string
	visible string
}

// chatPage reads one page of message groups after (afterTime, afterSeq), with
// their items. It keeps no more than one page. The order is (created_at, seq)
// of the source, the order that the chat is read in.
func (b *BackupChatSource) chatPage(ctx context.Context, s string, chat objectids.ConversationID, afterTime *time.Time, afterSeq int64, refs map[objectids.ParticipantID]string, seen map[objectids.MessageID]string) ([]projectbackup.ChatMessage, time.Time, int64, error) {
	var last time.Time
	var lastSeq int64
	query := fmt.Sprintf(`
		SELECT g.id, g.seq, g.author_participant_id, g.sent_to_id, g.reply_to_id, g.meta, g.created_at, g.updated_at,
		       g.addressed_to::text[], g.visibility
		FROM %s.chat_message_group g
		WHERE g.conversation_id = $1`, s)
	args := []any{chat}
	if afterTime != nil {
		query += ` AND (g.created_at, g.seq) > ($2::timestamp, $3::bigint)`
		args = append(args, *afterTime, afterSeq)
	}
	query += fmt.Sprintf(` ORDER BY g.created_at, g.seq LIMIT %d`, chatPageSize)
	rows, err := b.h.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, last, lastSeq, fmt.Errorf("backup: read the messages of a chat: %w", err)
	}
	var groups []chatGroupRow
	for rows.Next() {
		var g chatGroupRow
		var meta []byte
		if err := rows.Scan(&g.id, &g.seq, &g.author, &g.sentTo, &g.replyTo, &meta, &g.created, &g.updated, &g.address, &g.visible); err != nil {
			rows.Close()
			return nil, last, lastSeq, fmt.Errorf("backup: scan a message: %w", err)
		}
		_ = json.Unmarshal(meta, &g.meta)
		groups = append(groups, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, last, lastSeq, fmt.Errorf("backup: read the messages of a chat: %w", err)
	}
	if len(groups) == 0 {
		return nil, last, lastSeq, nil
	}
	ids := make([]objectids.MessageID, len(groups))
	for index, g := range groups {
		ids[index] = g.id
	}
	items, err := b.chatItems(ctx, s, ids)
	if err != nil {
		return nil, last, lastSeq, err
	}
	out := make([]projectbackup.ChatMessage, 0, len(groups))
	for _, g := range groups {
		message := projectbackup.ChatMessage{
			Author: refs[g.author], Visibility: g.visible, CreatedAt: g.created, UpdatedAt: g.updated,
			Items: items[g.id],
		}
		if g.sentTo != nil {
			message.SentTo = refs[*g.sentTo]
		}
		for _, text := range g.address {
			if to, ok := objectids.Param[objectids.ParticipantID](text); ok {
				if ref, found := refs[to]; found {
					message.AddressedTo = append(message.AddressedTo, ref)
				}
			}
		}
		// The meta of a group holds the data of a run (thread, pause keys, tool
		// results). Four keys are kept and no other: whether the turn ended in
		// an error, its text and code, and the message it answers.
		message.IsError, _ = g.meta["is_error"].(bool)
		message.Error, _ = g.meta["error"].(string)
		message.ErrorCode, _ = g.meta["error_code"].(string)
		seen[g.id] = ""
		out = append(out, message)
		last, lastSeq = g.created, g.seq
	}
	// Refs of the replies: the service numbers the messages of a chat in order,
	// so a reply names the number of an earlier message of the same chat.
	return b.numberReplies(out, groups, seen), last, lastSeq, nil
}

// numberReplies sets reply_to and parent from the position of the message that
// the reply names. seen maps the id of a group to its ref; the refs are
// assigned by the service as m1, m2, ... in order, and the source mirrors that
// rule here: the nth message that the source yields is "m" and n.
func (b *BackupChatSource) numberReplies(out []projectbackup.ChatMessage, groups []chatGroupRow, seen map[objectids.MessageID]string) []projectbackup.ChatMessage {
	for index, g := range groups {
		seen[g.id] = fmt.Sprintf("m%d", len(seen)-len(groups)+index+1)
	}
	for index, g := range groups {
		if g.replyTo != nil {
			out[index].ReplyTo = seen[*g.replyTo]
		}
		if parent, _ := g.meta["parent_message_id"].(string); parent != "" {
			if id, ok := objectids.Param[objectids.MessageID](parent); ok {
				out[index].Parent = seen[id]
			}
		}
	}
	return out
}

// chatItems reads the items of the groups, with their payloads. Only the three
// types that a restore knows are read: text, attachment and canvas. The support
// context of a chat (context_message) is not.
func (b *BackupChatSource) chatItems(ctx context.Context, s string, groups []objectids.MessageID) (map[objectids.MessageID][]projectbackup.ChatItem, error) {
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT i.message_group_id, i.id, i.item_type, t.content, a.name, cv.name, cv.canvas_type
		FROM %[1]s.chat_message_items i
		LEFT JOIN %[1]s.chat_messages_text t ON t.id = i.id
		LEFT JOIN %[1]s.chat_messages_attachment a ON a.id = i.id
		LEFT JOIN %[1]s.chat_messages_canvas cv ON cv.id = i.id
		WHERE i.message_group_id = ANY($1::uuid[])
		  AND i.item_type IN ('text_message', 'attachment_message', 'canvas_message')
		ORDER BY i.message_group_id, i.order_index, i.seq`, s), groups)
	if err != nil {
		return nil, fmt.Errorf("backup: read the items of a message: %w", err)
	}
	type canvasAt struct {
		group objectids.MessageID
		index int
	}
	out := map[objectids.MessageID][]projectbackup.ChatItem{}
	canvases := map[objectids.ObjectID]canvasAt{}
	var canvasIDs []objectids.ObjectID
	for rows.Next() {
		var group objectids.MessageID
		var item objectids.ObjectID
		var kind string
		var text, attachment, canvasName, canvasType *string
		if err := rows.Scan(&group, &item, &kind, &text, &attachment, &canvasName, &canvasType); err != nil {
			rows.Close()
			return nil, fmt.Errorf("backup: scan an item: %w", err)
		}
		switch kind {
		case "text_message":
			out[group] = append(out[group], projectbackup.ChatItem{Type: projectbackup.ItemText, Text: deref(text)})
		case "attachment_message":
			if attachment == nil || *attachment == "" {
				continue
			}
			out[group] = append(out[group], projectbackup.ChatItem{Type: projectbackup.ItemAttachment,
				Attachment: &projectbackup.ChatAttachmentRef{Key: *attachment, Name: path.Base(*attachment)}})
		case "canvas_message":
			canvases[item] = canvasAt{group, len(out[group])}
			canvasIDs = append(canvasIDs, item)
			out[group] = append(out[group], projectbackup.ChatItem{Type: projectbackup.ItemCanvas,
				Canvas: &projectbackup.ChatCanvas{Name: deref(canvasName), Type: deref(canvasType)}})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("backup: read the items of a message: %w", err)
	}
	if len(canvasIDs) == 0 {
		return out, nil
	}
	versions, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT v.canvas_item_id, COALESCE(v.code_language, ''), v.canvas_content, v.created_at
		FROM %s.chat_canvas_versions v WHERE v.canvas_item_id = ANY($1::uuid[])
		ORDER BY v.canvas_item_id, v.created_at, v.seq`, s), canvasIDs)
	if err != nil {
		return nil, fmt.Errorf("backup: read the canvases of a message: %w", err)
	}
	defer versions.Close()
	for versions.Next() {
		var item objectids.ObjectID
		var language string
		var content *string
		var created time.Time
		if err := versions.Scan(&item, &language, &content, &created); err != nil {
			return nil, fmt.Errorf("backup: scan a canvas version: %w", err)
		}
		at, ok := canvases[item]
		if !ok {
			continue
		}
		canvas := out[at.group][at.index].Canvas
		canvas.Versions = append(canvas.Versions, projectbackup.ChatCanvasVersion{Language: language, Content: deref(content), CreatedAt: created})
	}
	if err := versions.Err(); err != nil {
		return nil, fmt.Errorf("backup: read the canvases of a message: %w", err)
	}
	return out, nil
}

// ChatAttachments lists the attachments that the messages of the chats name,
// once for each chat and key, with the size and type of the stored object.
func (b *BackupChatSource) ChatAttachments(ctx context.Context, project objectids.ProjectID, chats []string, yield func(chat string, meta projectbackup.ChatAttachmentMeta) error) error {
	ids := make([]objectids.ConversationID, 0, len(chats))
	for _, chat := range chats {
		id, ok := objectids.Param[objectids.ConversationID](chat)
		if !ok {
			return projectbackup.ErrUnreadable
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return err
	}
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT g.conversation_id, a.name, a.bucket
		FROM %[1]s.chat_messages_attachment a
		JOIN %[1]s.chat_message_items i ON i.id = a.id
		JOIN %[1]s.chat_message_group g ON g.id = i.message_group_id
		WHERE g.conversation_id = ANY($1::uuid[])
		ORDER BY g.created_at, g.seq, i.order_index, i.seq`, s), ids)
	if err != nil {
		return fmt.Errorf("backup: list the attachments of the chats: %w", err)
	}
	type entry struct {
		chat   objectids.ConversationID
		name   string
		bucket string
	}
	var found []entry
	seen := map[[2]string]bool{}
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.chat, &e.name, &e.bucket); err != nil {
			rows.Close()
			return fmt.Errorf("backup: scan an attachment: %w", err)
		}
		key := [2]string{e.chat.String(), e.name}
		if seen[key] {
			continue
		}
		seen[key] = true
		if len(found) >= projectbackup.MaxChatAttachments {
			rows.Close()
			return projectbackup.ErrLimits
		}
		found = append(found, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("backup: list the attachments of the chats: %w", err)
	}
	for _, e := range found {
		meta := projectbackup.ChatAttachmentMeta{Key: e.name, Name: path.Base(e.name), Bucket: e.bucket, ContentType: "application/octet-stream"}
		if b.attachments != nil {
			info, err := b.attachments.AttachmentObject(ctx, project, e.bucket, e.name)
			switch {
			case err == nil:
				meta.Size = info.ByteLength
				if info.MediaType != "" {
					meta.ContentType = info.MediaType
				}
			case errors.Is(err, storage.ErrNotFound), errors.Is(err, storage.ErrContentNotFound):
				// The bytes are gone; the index says so.
			default:
				return fmt.Errorf("backup: read an attachment record: %w", err)
			}
		}
		if err := yield(e.chat.String(), meta); err != nil {
			return err
		}
	}
	return nil
}

// OpenChatAttachment streams the bytes of one attachment from the object store.
func (b *BackupChatSource) OpenChatAttachment(ctx context.Context, project objectids.ProjectID, meta projectbackup.ChatAttachmentMeta) (io.ReadCloser, error) {
	if b.h.store == nil {
		return nil, projectbackup.ErrChatAttachmentMissing
	}
	ref, err := storage.NewObjectRef(project.String(), meta.Bucket, meta.Key)
	if err != nil {
		return nil, projectbackup.ErrChatAttachmentMissing
	}
	body, _, err := b.h.store.Get(ctx, ref, nil)
	if errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrContentNotFound) {
		return nil, projectbackup.ErrChatAttachmentMissing
	}
	if err != nil {
		return nil, fmt.Errorf("backup: read an attachment: %w", err)
	}
	return body, nil
}

// PersonalMemory reads the personal memory that the selection carries: the
// person's own entries and, with others on, the entries of the other people. It
// counts the entries of the others that it left out.
func (b *BackupChatSource) PersonalMemory(ctx context.Context, project objectids.ProjectID, sel projectbackup.ChatSelection, yield func(projectbackup.PersonalMemoryEntry) error) (int, error) {
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return 0, err
	}
	var leftOut int
	if !sel.Others {
		if err := b.h.pool.QueryRow(ctx, fmt.Sprintf(
			`SELECT count(*) FROM %s.personal_memory_entries m WHERE m.user_id <> $1`, s), sel.Person).Scan(&leftOut); err != nil {
			return 0, fmt.Errorf("backup: count the personal memory: %w", err)
		}
	}
	condition := `m.user_id = $1`
	if sel.Others {
		condition = `$1::uuid IS NOT NULL`
	}
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT m.user_id, m.content, m.tags, m.created_at, m.updated_at
		FROM %s.personal_memory_entries m WHERE %s
		ORDER BY m.created_at, m.seq LIMIT %d`, s, condition, projectbackup.MaxPersonalMemory+1), sel.Person)
	if err != nil {
		return 0, fmt.Errorf("backup: read the personal memory: %w", err)
	}
	defer rows.Close()
	email := ""
	count := 0
	for rows.Next() {
		var user objectids.UserID
		var entry projectbackup.PersonalMemoryEntry
		if err := rows.Scan(&user, &entry.Content, &entry.Tags, &entry.CreatedAt, &entry.UpdatedAt); err != nil {
			return 0, fmt.Errorf("backup: scan a personal memory entry: %w", err)
		}
		count++
		if count > projectbackup.MaxPersonalMemory {
			return 0, projectbackup.ErrLimits
		}
		entry.User = user.String()
		if user == sel.Person {
			if email == "" {
				email = b.personEmail(ctx, sel.Person)
			}
			entry.Email = email
		}
		if strings.TrimSpace(entry.Content) == "" {
			continue
		}
		if err := yield(entry); err != nil {
			return 0, err
		}
	}
	return leftOut, rows.Err()
}

func deref(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}

// anyText turns an id that a participant keeps in its meta (a text, or a number
// in old rows) into text.
func anyText(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%.0f", v)
	}
	return ""
}
