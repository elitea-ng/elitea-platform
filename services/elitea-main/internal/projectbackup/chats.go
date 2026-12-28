package projectbackup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Chats and personal memory (issue 3920, step D).
//
// WHAT IS CARRIED. The chats of the person who makes the backup, and the
// shared chats that person may read, with their messages in order and the
// attachments of those messages. Chats of other members only when the platform
// setting allows it (platformconfig.KeyBackupOthersChats). Personal memory
// belongs to its person: the caller's own, and the others' under the same
// setting.
//
// WHAT IS NOT. Anything that would start work or carry authority: a running
// turn, a pending approval or question, a token count, a trace of tool calls,
// a share by link, a pin, a folder, a read mark, a like, a legal hold. A
// restored message is closed history; people continue it with a new message.
//
// THE FORMAT. chats/chats.jsonl holds one JSON line for each chat, followed by
// one line for each of its messages, in the order of the source. Attachments
// are one entry each (attachments/N) and chats/attachments.jsonl says which
// chat and which message item names which entry. Every id in these files is a
// name inside the file: a restore makes new ids and maps each reference; a
// reference to something that was not restored becomes empty or plain text.

// The entries of the chats section.
const (
	ChatsName             = "chats/chats.jsonl"
	ChatAttachmentsName   = "chats/attachments.jsonl"
	PersonalMemoryName    = "chats/personal_memory.jsonl"
	ChatAttachmentPrefix  = "attachments/"
	chatAttachmentEntryFm = ChatAttachmentPrefix + "%d"
)

// The limits of the chats section. A limit that is passed is a clear refusal,
// never a silent cut.
const (
	// MaxChats is the number of chats of one archive.
	MaxChats = 5000
	// MaxChatMessages is the number of messages of one archive.
	MaxChatMessages = 500_000
	// MaxChatMessagesPerChat is the number of messages of one chat.
	MaxChatMessagesPerChat = 100_000
	// MaxChatLineBytes is the longest line of a chat file.
	MaxChatLineBytes = 20 << 20
	// MaxChatAttachments is the number of attachments of one archive.
	MaxChatAttachments = 10_000
	// MaxChatAttachmentBytes is the size of one attachment.
	MaxChatAttachmentBytes = MaxFileBytes
	// MaxChatAttachmentsTotal is the sum of the sizes of the attachments.
	MaxChatAttachmentsTotal = 4 << 30
	// MaxPersonalMemory is the number of personal memory entries of one archive.
	MaxPersonalMemory = 50_000
	// MaxPersonalMemoryBytes is the size of one personal memory entry.
	MaxPersonalMemoryBytes = 64 << 10
	// MaxPersonalMemoryRunes is the length that the memory page allows.
	MaxPersonalMemoryRunes = 4000
	// maxChatParticipants bounds the participants of one chat.
	maxChatParticipants = 64
	// maxChatItems bounds the items of one message.
	maxChatItems = 200
	// maxCanvasVersions bounds the versions of one canvas.
	maxCanvasVersions = 1000
	// MaxChatNameRunes is the longest name of a chat.
	MaxChatNameRunes = 256
	maxRefBytes      = 128
)

// FormerMemberName is the text shown for a person who is not a member of the
// project that receives a restore. The archive's own text for that person
// (a name, an e-mail address) is never restored: it keeps a person that was
// erased erased, and it makes a forged name useless.
const FormerMemberName = "Former member"

// The reasons that a chat or a part of one cannot be restored. They are the
// wire values of cannot_restore[].reason. ReasonPersonNotFound and
// ReasonPersonErased are declared with the members.
const (
	ReasonRetentionWouldRemove = "retention_would_remove"
	ReasonAttachmentNotValid   = "attachment_not_valid"
	ReasonAttachmentTooLarge   = "attachment_too_large"
	// ReasonPrivateChatsOfOthers is the reason of the left-out count of the
	// chats category in the manifest.
	ReasonPrivateChatsOfOthers = "private_chats_of_others"
)

// ChatSelection says which chats a backup carries.
type ChatSelection struct {
	// Person makes the backup. Their own chats and the shared chats they may
	// read are carried.
	Person objectids.UserID
	// Others adds the chats of the other members. It is the platform setting,
	// read when the job starts. An unreadable setting is false.
	Others bool
}

// ChatPlan is the chats a backup carries.
type ChatPlan struct {
	// Chats are the source ids of the chats, in the order of the source. An id
	// is a name for ReadChat and is not written to the archive as an id.
	Chats []string
	// LeftOut counts the private chats of other members that were not taken.
	LeftOut int
	// OtherSources counts the conversations of other sources (support,
	// evaluation, heartbeat, local work and so on) that are not chats of a person.
	OtherSources int
}

// ChatParticipant is one participant of a chat.
type ChatParticipant struct {
	// Ref names the participant inside the file.
	Ref string `json:"ref"`
	// Kind is user, application, toolkit, llm or dummy.
	Kind string `json:"kind"`
	// Name is the display text of a participant that is not a person.
	Name string `json:"name,omitempty"`
	// Entity is the name that the definitions give the agent or the toolkit,
	// when the project's definitions hold it. Empty otherwise.
	Entity string `json:"entity,omitempty"`
	// User is the id of the person in the source installation. It is a link
	// that a restore matches against the members of the target; it is never
	// written as it is.
	User string `json:"user,omitempty"`
	// Email is the address of the person who made the backup, to find them
	// again in another installation. No other address is carried.
	Email string `json:"email,omitempty"`

	// EntityID and EntityProject are what the source read; the service turns
	// them into Entity and never writes them.
	EntityID      string `json:"-"`
	EntityProject string `json:"-"`
}

// ChatHead is the first line of a chat.
type ChatHead struct {
	Ref          string            `json:"ref"`
	Name         string            `json:"name"`
	Private      bool              `json:"private"`
	Instructions string            `json:"instructions,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    *time.Time        `json:"updated_at,omitempty"`
	Owner        string            `json:"owner,omitempty"`
	Participants []ChatParticipant `json:"participants"`
}

// ChatCanvasVersion is one version of a canvas.
type ChatCanvasVersion struct {
	Language  string    `json:"language,omitempty"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
}

// ChatCanvas is a canvas of a message.
type ChatCanvas struct {
	Name     string              `json:"name"`
	Type     string              `json:"type"`
	Versions []ChatCanvasVersion `json:"versions"`
}

// ChatAttachmentRef is an attachment of a message. Key is the name of the
// stored object in the source; the index of attachments says which entry holds
// its bytes.
type ChatAttachmentRef struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

// The item types of a chat file.
const (
	ItemText       = "text"
	ItemCanvas     = "canvas"
	ItemAttachment = "attachment"
)

// ChatItem is one part of a message.
type ChatItem struct {
	Type       string             `json:"type"`
	Text       string             `json:"text,omitempty"`
	Canvas     *ChatCanvas        `json:"canvas,omitempty"`
	Attachment *ChatAttachmentRef `json:"attachment,omitempty"`
}

// ChatMessage is one message group of a chat.
type ChatMessage struct {
	Ref         string     `json:"ref"`
	Chat        string     `json:"chat"`
	Author      string     `json:"author"`
	SentTo      string     `json:"sent_to,omitempty"`
	ReplyTo     string     `json:"reply_to,omitempty"`
	AddressedTo []string   `json:"addressed_to,omitempty"`
	Visibility  string     `json:"visibility,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
	IsError     bool       `json:"is_error,omitempty"`
	Error       string     `json:"error,omitempty"`
	ErrorCode   string     `json:"error_code,omitempty"`
	Parent      string     `json:"parent,omitempty"`
	Items       []ChatItem `json:"items"`
}

// ChatLine is one line of chats/chats.jsonl: a chat or one of its messages.
type ChatLine struct {
	Chat    *ChatHead    `json:"chat,omitempty"`
	Message *ChatMessage `json:"message,omitempty"`
}

// ChatAttachmentMeta is one line of chats/attachments.jsonl.
type ChatAttachmentMeta struct {
	Chat        string `json:"chat"`
	Key         string `json:"key"`
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	// Entry names the zip entry that holds the bytes. Empty when they were left
	// out; LeftOut then says why.
	Entry   string `json:"entry,omitempty"`
	LeftOut string `json:"left_out,omitempty"`

	// Bucket is where the source keeps the bytes. It is a read hint for the
	// source and is never written to the archive.
	Bucket string `json:"-"`
}

// The reasons that the bytes of an attachment are not in the archive.
const (
	AttachmentTooLarge = "too_large"
	AttachmentWithheld = "withheld"
	AttachmentMissing  = "missing"
)

// PersonalMemoryEntry is a line of chats/personal_memory.jsonl: something that
// one person asked the platform to remember about them.
type PersonalMemoryEntry struct {
	// User is the id of the person in the source installation (a link).
	User string `json:"user"`
	// Email is set for the person who made the backup only.
	Email     string    `json:"email,omitempty"`
	Content   string    `json:"content"`
	Tags      []string  `json:"tags,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ChatSource reads the chats of a project for a backup. It is implemented by
// the product code. Everything it returns is unscrubbed.
type ChatSource interface {
	// PlanChats lists the chats that the selection carries.
	PlanChats(ctx context.Context, project objectids.ProjectID, sel ChatSelection) (ChatPlan, error)
	// ReadChat calls yield with the head of the chat and then with each of its
	// messages in order. The service sets the refs of the chat and of its
	// messages; the source sets the refs of the participants. It reads the messages in pages: it never holds a whole
	// chat.
	ReadChat(ctx context.Context, project objectids.ProjectID, sel ChatSelection, chat string, yield func(ChatLine) error) error
	// ChatAttachments lists the attachments that the messages of the chats name.
	// The first argument of yield is the id of the chat, as PlanChats gave it.
	ChatAttachments(ctx context.Context, project objectids.ProjectID, chats []string, yield func(chat string, meta ChatAttachmentMeta) error) error
	// OpenChatAttachment streams the bytes of one attachment.
	OpenChatAttachment(ctx context.Context, project objectids.ProjectID, meta ChatAttachmentMeta) (io.ReadCloser, error)
	// PersonalMemory calls yield for each personal memory entry that the
	// selection carries and returns the number of others' entries left out.
	PersonalMemory(ctx context.Context, project objectids.ProjectID, sel ChatSelection, yield func(PersonalMemoryEntry) error) (leftOut int, err error)
}

// ChatPolicy is the platform setting for the chats of other members.
type ChatPolicy interface {
	// AllowOthersChats reads the setting. It is read again at the start of each
	// job. An error is returned, and the caller reads it as off.
	AllowOthersChats(ctx context.Context) (bool, error)
}

// CannotRestore counts what a restore cannot bring back, with the reason.
type CannotRestore struct {
	Category Category `json:"category"`
	Reason   string   `json:"reason"`
	Count    int      `json:"count"`
}

// ChatRestore is what a restore reads of the chats section. The readers verify
// the entries against the manifest; a consumer reads to the end.
type ChatRestore struct {
	// Others is the platform setting at the time of the restore. It allows the
	// private chats and the personal memory of other members.
	Others bool
	// WithChats and WithMemory say which of the parts the person chose.
	WithChats, WithMemory bool
	// SameInstallation is true when the archive is a backup that this server
	// keeps itself (never an uploaded file) and its mark is the mark of this
	// installation. Only then may a writer of a message be linked to a member of
	// the target, and only then does an account that is gone mean an erased person.
	SameInstallation bool
	// Chats streams chats/chats.jsonl.
	Chats func(yield func(ChatLine) error) error
	// Attachments is the index of the attachments.
	Attachments []ChatAttachmentMeta
	// OpenAttachment streams the bytes of one entry.
	OpenAttachment func(entry string) (io.ReadCloser, error)
	// Memory streams chats/personal_memory.jsonl. Nil when the archive has none.
	Memory func(yield func(PersonalMemoryEntry) error) error
}

// ChatRestoreResult is what a restore, or a preview, says of the chats.
type ChatRestoreResult struct {
	Chats          int `json:"chats"`
	Messages       int `json:"messages"`
	Attachments    int `json:"attachments"`
	PersonalMemory int `json:"personal_memory"`
	// Cannot are the objects that cannot be restored, with the reason.
	Cannot []CannotRestore `json:"cannot,omitempty"`
}

// ChatSink is the part of a Sink that plans the restore of the chats. A sink
// that does not implement it cannot restore chats, and a preview says so.
type ChatSink interface {
	// PlanChats says what a restore of the chats would do, and writes nothing.
	// target is the project that receives them, or the zero id for a new project.
	PlanChats(ctx context.Context, target objectids.ProjectID, person objectids.UserID, in ChatRestore) (ChatRestoreResult, error)
}

// chatText cleans a text that goes into a field of one line (a name, a label):
// control characters and line breaks become a space, the length is bounded.
func chatText(value string, runes int) string {
	if !utf8.ValidString(value) {
		value = strings.ToValidUTF8(value, "\uFFFD")
	}
	value = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, value)
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) > runes {
		value = string([]rune(value)[:runes])
	}
	return value
}

// validRef reports a name of the file: short, one line, no control character.
func validRef(ref string) bool {
	if ref == "" || len(ref) > maxRefBytes || !utf8.ValidString(ref) {
		return false
	}
	for _, r := range ref {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// participantKinds are the kinds of participant that a restore makes. Any other
// kind, the platform's own system kind included, comes back as an agent without
// an identity: an archive cannot make a participant that speaks for the
// platform.
var participantKinds = map[string]bool{"user": true, "application": true, "toolkit": true, "llm": true, "dummy": true}

// safeTime bounds a time of the archive: a zero time or a time in the future is
// the time of the reading, so a forged date cannot hold a chat out of retention
// for ever.
func safeTime(value, fallback, now time.Time) time.Time {
	if value.IsZero() {
		value = fallback
	}
	if value.After(now) {
		return now
	}
	return value.UTC()
}

// ReadChatLines reads chats/chats.jsonl. It checks the shape of every line: a
// line is a chat or a message, a message follows the head of its chat, the
// refs are short names, the kinds are known, and the limits hold. What it
// returns holds no id and no authority that the file could have planted.
func ReadChatLines(r io.Reader, now time.Time, yield func(ChatLine) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), MaxChatLineBytes)
	chats, messages, inChat := 0, 0, 0
	chatRefs := map[string]bool{}
	messageRefs := map[string]bool{}
	participants := map[string]bool{}
	var current *ChatHead
	for scanner.Scan() {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		var line ChatLine
		if err := json.Unmarshal(raw, &line); err != nil {
			return ErrUnreadable
		}
		switch {
		case line.Chat != nil && line.Message == nil:
			chats++
			if chats > MaxChats {
				return ErrLimits
			}
			head := line.Chat
			if !validRef(head.Ref) || chatRefs[head.Ref] {
				return ErrUnreadable
			}
			chatRefs[head.Ref] = true
			if len(head.Participants) > maxChatParticipants {
				return ErrLimits
			}
			clear(participants)
			clear(messageRefs)
			for index := range head.Participants {
				participant := &head.Participants[index]
				if !validRef(participant.Ref) || participants[participant.Ref] {
					return ErrUnreadable
				}
				participants[participant.Ref] = true
				if !participantKinds[participant.Kind] {
					participant.Kind = "dummy"
				}
				participant.Name = chatText(participant.Name, MaxChatNameRunes)
				participant.Email = chatText(participant.Email, 320)
				participant.User = chatText(participant.User, maxRefBytes)
				participant.Entity = chatText(participant.Entity, maxRefBytes)
			}
			head.Name = chatText(head.Name, MaxChatNameRunes)
			if head.Name == "" {
				head.Name = "Chat"
			}
			if utf8.RuneCountInString(head.Instructions) > 1<<16 {
				head.Instructions = string([]rune(head.Instructions)[:1<<16])
			}
			head.CreatedAt = safeTime(head.CreatedAt, now, now)
			if head.UpdatedAt != nil {
				updated := safeTime(*head.UpdatedAt, head.CreatedAt, now)
				head.UpdatedAt = &updated
			}
			current, inChat = head, 0
		case line.Message != nil && line.Chat == nil:
			if current == nil {
				return ErrUnreadable
			}
			message := line.Message
			messages++
			inChat++
			if messages > MaxChatMessages || inChat > MaxChatMessagesPerChat {
				return ErrLimits
			}
			if !validRef(message.Ref) || messageRefs[message.Ref] || message.Chat != current.Ref {
				return ErrUnreadable
			}
			messageRefs[message.Ref] = true
			if len(message.Items) > maxChatItems || len(message.AddressedTo) > maxChatParticipants {
				return ErrLimits
			}
			if message.Visibility != "side" {
				message.Visibility = "all"
			}
			message.CreatedAt = safeTime(message.CreatedAt, current.CreatedAt, now)
			if message.UpdatedAt != nil {
				updated := safeTime(*message.UpdatedAt, message.CreatedAt, now)
				message.UpdatedAt = &updated
			}
			message.ErrorCode = chatText(message.ErrorCode, 64)
			kept := message.Items[:0]
			for _, item := range message.Items {
				switch item.Type {
				case ItemText:
					if len(item.Text) > MaxScanBytes {
						return ErrLimits
					}
					item.Canvas, item.Attachment = nil, nil
				case ItemCanvas:
					if item.Canvas == nil {
						continue
					}
					if len(item.Canvas.Versions) > maxCanvasVersions {
						return ErrLimits
					}
					item.Canvas.Name = chatText(item.Canvas.Name, MaxChatNameRunes)
					item.Canvas.Type = chatText(item.Canvas.Type, 64)
					for index := range item.Canvas.Versions {
						version := &item.Canvas.Versions[index]
						if len(version.Content) > MaxScanBytes {
							return ErrLimits
						}
						version.Language = chatText(version.Language, 32)
						version.CreatedAt = safeTime(version.CreatedAt, message.CreatedAt, now)
					}
					item.Text, item.Attachment = "", nil
				case ItemAttachment:
					if item.Attachment == nil || item.Attachment.Key == "" || len(item.Attachment.Key) > 1024 {
						continue
					}
					item.Attachment.Name = chatText(item.Attachment.Name, 256)
					item.Text, item.Canvas = "", nil
				default:
					// A type this format does not know, the support context of
					// a chat included, is not restored.
					continue
				}
				kept = append(kept, item)
			}
			message.Items = kept
		default:
			return ErrUnreadable
		}
		if err := yield(line); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return ErrLimits
		}
		return ErrUnreadable
	}
	return nil
}

// ReadChatAttachments reads chats/attachments.jsonl and checks it against the
// limits and against the entries of the manifest.
func ReadChatAttachments(r io.Reader, hasEntry func(name string) bool) ([]ChatAttachmentMeta, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	var out []ChatAttachmentMeta
	var total int64
	seen := map[[2]string]bool{}
	for scanner.Scan() {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		var meta ChatAttachmentMeta
		if err := json.Unmarshal(raw, &meta); err != nil {
			return nil, ErrUnreadable
		}
		if len(out) >= MaxChatAttachments {
			return nil, ErrLimits
		}
		if !validRef(meta.Chat) || meta.Key == "" || len(meta.Key) > 1024 || meta.Size < 0 {
			return nil, ErrUnreadable
		}
		if seen[[2]string{meta.Chat, meta.Key}] {
			return nil, ErrUnreadable
		}
		seen[[2]string{meta.Chat, meta.Key}] = true
		meta.Name = chatText(meta.Name, 256)
		meta.ContentType = chatText(meta.ContentType, 127)
		if meta.Entry != "" {
			if !strings.HasPrefix(meta.Entry, ChatAttachmentPrefix) || !ValidEntryName(meta.Entry) || !hasEntry(meta.Entry) {
				return nil, ErrUnreadable
			}
			if meta.Size > MaxChatAttachmentBytes {
				return nil, ErrLimits
			}
			total += meta.Size
			if total > MaxChatAttachmentsTotal {
				return nil, ErrLimits
			}
		}
		out = append(out, meta)
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, ErrLimits
		}
		return nil, ErrUnreadable
	}
	return out, nil
}

// ReadPersonalMemory reads chats/personal_memory.jsonl.
func ReadPersonalMemory(r io.Reader, now time.Time, yield func(PersonalMemoryEntry) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), 4*MaxPersonalMemoryBytes)
	count := 0
	for scanner.Scan() {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		var entry PersonalMemoryEntry
		if err := json.Unmarshal(raw, &entry); err != nil {
			return ErrUnreadable
		}
		count++
		if count > MaxPersonalMemory {
			return ErrLimits
		}
		if len(entry.Content) > MaxPersonalMemoryBytes || strings.TrimSpace(entry.Content) == "" ||
			utf8.RuneCountInString(entry.Content) > MaxPersonalMemoryRunes {
			return ErrUnreadable
		}
		entry.User = chatText(entry.User, maxRefBytes)
		entry.Email = chatText(entry.Email, 320)
		if len(entry.Tags) > 16 {
			entry.Tags = entry.Tags[:16]
		}
		for index := range entry.Tags {
			entry.Tags[index] = chatText(entry.Tags[index], 64)
		}
		entry.CreatedAt = safeTime(entry.CreatedAt, now, now)
		entry.UpdatedAt = safeTime(entry.UpdatedAt, entry.CreatedAt, now)
		if err := yield(entry); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return ErrLimits
		}
		return ErrUnreadable
	}
	return nil
}
