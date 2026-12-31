package conversations

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/chatauthority"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// Chat import: POST /conversation_import/prompt_lib/{projectID}.
//
// The file is untrusted. The importer reads the title and, for each message,
// the role, the text and the time, and nothing else: no id, author, project,
// permission, participant, feedback, metadata or tool call of the file reaches
// the database. A message is closed history. It has no run, no task and no
// stream, and nothing in it is executed. The new chat belongs to the person
// who imports, is private, and carries "Imported:" in its title. The rows are
// written in one transaction (ConversationImporter), so a refused or failed
// import leaves nothing behind.
//
// WHAT IS READ. The JSON of the chat export (`format=json`), or the archive of
// the export with files (`format=zip`), whose `transcript.json` is read. The
// files of an archive are not imported; the message that carried one keeps a
// line of plain text that names it.
//
// REFUSED, WITH A NAMED REASON: a body over the size bound, a file that is not
// JSON or a zip, a zip without `transcript.json` or with an entry over the
// bound, more than ImportMaxMessages messages, a text over ImportMaxMessageBytes,
// a role other than `user` and `assistant` (what an export contains), a time that
// is not RFC 3339 or lies outside the accepted range, text that is not valid
// UTF-8 or holds a NUL, and a `message_count` that does not match the messages.

const (
	// ImportMaxJSONBytes bounds the JSON document.
	ImportMaxJSONBytes = 16 << 20
	// ImportMaxBodyBytes bounds the request body, a zip included.
	ImportMaxBodyBytes = 64 << 20
	// ImportMaxMessages is the longest chat the importer accepts, as the export's own bound.
	ImportMaxMessages = exportMessageCap
	// ImportMaxMessageBytes bounds the text of one message.
	ImportMaxMessageBytes = 1 << 20
	// ImportTitlePrefix is put before the title of the file, so the chat is seen to be imported.
	ImportTitlePrefix = "Imported: "
	// ImportMetaKey is the server-owned `chat_conversations.meta` key of an imported chat.
	ImportMetaKey = "imported_from_file"

	// ImportMaxAttachments bounds the files one message may name. A real export
	// holds a handful; more is refused, not cut, so a file never loses a name quietly.
	ImportMaxAttachments = 50
	// ImportMaxConcurrent is the number of imports one replica reads and parses at
	// the same time. An import holds up to the body bound in memory, so a full set
	// of slots answers 429 with Retry-After instead of queueing more of it.
	ImportMaxConcurrent = 4
	// importReadWindow is how long one import may take to send its body.
	importReadWindow = 2 * time.Minute

	importTranscriptName = "transcript.json"
	importMaxZipEntries  = 2000
	importMaxFileName    = 120
	importEarliest       = "2000-01-01T00:00:00Z"
	importFutureSlack    = 24 * time.Hour
)

// ImportMessage is one message that an import writes.
type ImportMessage struct {
	// Role is `user` or `assistant`.
	Role      string
	Text      string
	CreatedAt time.Time
}

// ImportRequest is one import: the already validated chat.
type ImportRequest struct {
	// Name is the title, with ImportTitlePrefix, within MaxConversationNameLength.
	Name     string
	Messages []ImportMessage
}

// ImportResult names the new chat.
type ImportResult struct {
	ID objectids.ConversationID
}

// ErrImportNotAllowed: the project takes no import (the public project).
var ErrImportNotAllowed = errors.New("conversations: this project takes no import")

// ConversationImporter is the optional repository half of the import. The
// production repository implements it, and a composition without it answers 501.
type ConversationImporter interface {
	ImportConversation(ctx context.Context, projectID string, request ImportRequest) (ImportResult, error)
}

// importRefusal is the answer to a file that cannot be imported.
type importRefusal struct {
	status  int
	code    string
	message string
}

func (e *importRefusal) Error() string { return e.message }

func refuseImport(code, message string) error {
	return &importRefusal{status: http.StatusBadRequest, code: code, message: message}
}

func writeImportRefusal(w http.ResponseWriter, err error) bool {
	var refusal *importRefusal
	if !errors.As(err, &refusal) {
		return false
	}
	writeJSON(w, refusal.status, map[string]any{"error": refusal.code, "message": refusal.message, "retryable": false})
	return true
}

// importFile is the part of an export that the importer reads. Every other key
// of the file is ignored by the decoder and never copied.
type importFile struct {
	Name         string         `json:"name"`
	MessageCount *int           `json:"message_count"`
	Messages     importMessages `json:"messages"`
}

type importMessage struct {
	Role        string            `json:"role"`
	Content     string            `json:"content"`
	CreatedAt   string            `json:"created_at"`
	Attachments importAttachments `json:"attachments"`
}

type importAttachment struct {
	Name string `json:"name"`
}

// importMessages is the `messages` array, decoded with a bound: the decoder
// stops at the first element past ImportMaxMessages instead of building the
// whole array and counting it afterwards (a 16 MiB document can hold millions of
// `{}`). A second `messages` key is refused, so a repeated key cannot multiply
// the work. A `null` is the same as an absent array.
//
// The text of all messages together is bounded by the 16 MiB document
// (ImportMaxJSONBytes), not by ImportMaxMessages x ImportMaxMessageBytes: ten
// thousand messages of 1 MiB do not fit in the document.
type importMessages struct {
	items   []importMessage
	present bool
	seen    bool
}

func (m *importMessages) UnmarshalJSON(data []byte) error {
	if m.seen {
		return refuseImport("import_not_a_chat", "The file is not a chat export. Choose a .json or .zip file that the chat export made.")
	}
	m.seen = true
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token == nil {
		return nil
	}
	if delim, ok := token.(json.Delim); !ok || delim != '[' {
		return refuseImport("import_not_a_chat", "The file is not a chat export. Choose a .json or .zip file that the chat export made.")
	}
	m.present = true
	for decoder.More() {
		if len(m.items) >= ImportMaxMessages {
			return refuseImport("import_too_many_messages", fmt.Sprintf("The chat has more than %d messages.", ImportMaxMessages))
		}
		var message importMessage
		if err := decoder.Decode(&message); err != nil {
			return err
		}
		m.items = append(m.items, message)
	}
	return nil
}

// importAttachments is the `attachments` array of one message, bounded by
// ImportMaxAttachments in the same way, and refused when the key is repeated.
type importAttachments struct {
	items []importAttachment
	seen  bool
}

func (a *importAttachments) UnmarshalJSON(data []byte) error {
	if a.seen {
		return refuseImport("import_not_a_chat", "The file is not a chat export. Choose a .json or .zip file that the chat export made.")
	}
	a.seen = true
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token == nil {
		return nil
	}
	if delim, ok := token.(json.Delim); !ok || delim != '[' {
		return refuseImport("import_not_a_chat", "The file is not a chat export. Choose a .json or .zip file that the chat export made.")
	}
	for decoder.More() {
		if len(a.items) >= ImportMaxAttachments {
			return refuseImport("import_too_many_attachments", fmt.Sprintf("A message names more than %d files.", ImportMaxAttachments))
		}
		var attachment importAttachment
		if err := decoder.Decode(&attachment); err != nil {
			return err
		}
		a.items = append(a.items, attachment)
	}
	return nil
}

// ParseImport reads a chat export, JSON or zip, into a request. now bounds the
// accepted message times.
func ParseImport(raw []byte, now time.Time) (ImportRequest, error) {
	if len(raw) == 0 {
		return ImportRequest{}, refuseImport("import_empty", "The file is empty.")
	}
	if bytes.HasPrefix(raw, []byte("PK\x03\x04")) {
		transcript, err := readImportTranscript(raw)
		if err != nil {
			return ImportRequest{}, err
		}
		raw = transcript
	}
	if len(raw) > ImportMaxJSONBytes {
		return ImportRequest{}, refuseImport("import_too_large", "The chat is too large to import.")
	}
	var file importFile
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&file); err != nil {
		var refusal *importRefusal
		if errors.As(err, &refusal) {
			return ImportRequest{}, refusal
		}
		return ImportRequest{}, refuseImport("import_not_a_chat", "The file is not a chat export. Choose a .json or .zip file that the chat export made.")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return ImportRequest{}, refuseImport("import_not_a_chat", "The file is not a chat export. Choose a .json or .zip file that the chat export made.")
	}
	if !file.Messages.present {
		return ImportRequest{}, refuseImport("import_not_a_chat", "The file is not a chat export. Choose a .json or .zip file that the chat export made.")
	}
	messages := file.Messages.items
	if file.MessageCount != nil && *file.MessageCount != len(messages) {
		return ImportRequest{}, refuseImport("import_incomplete", "The file says it has a different number of messages than it holds. It may be cut short.")
	}
	request := ImportRequest{Name: importTitle(file.Name), Messages: make([]ImportMessage, 0, len(messages))}
	for index, message := range messages {
		parsed, err := parseImportMessage(index+1, message, now)
		if err != nil {
			return ImportRequest{}, err
		}
		request.Messages = append(request.Messages, parsed)
	}
	sort.SliceStable(request.Messages, func(i, j int) bool { return request.Messages[i].CreatedAt.Before(request.Messages[j].CreatedAt) })
	return request, nil
}

func parseImportMessage(number int, message importMessage, now time.Time) (ImportMessage, error) {
	if message.Role != "user" && message.Role != "assistant" {
		return ImportMessage{}, refuseImport("import_bad_role", fmt.Sprintf("Message %d has a role that is not user or assistant.", number))
	}
	created, err := time.Parse(time.RFC3339, message.CreatedAt)
	earliest, _ := time.Parse(time.RFC3339, importEarliest)
	if err != nil || created.Before(earliest) || created.After(now.Add(importFutureSlack)) {
		return ImportMessage{}, refuseImport("import_bad_time", fmt.Sprintf("Message %d has no valid time.", number))
	}
	tooLong := refuseImport("import_message_too_large", fmt.Sprintf("Message %d is too long.", number))
	if len(message.Content) > ImportMaxMessageBytes {
		return ImportMessage{}, tooLong
	}
	var builder strings.Builder
	builder.WriteString(message.Content)
	for _, attachment := range message.Attachments.items {
		name := importFileName(attachment.Name)
		if name == "" {
			continue
		}
		line := "\n\n[attachment not imported: " + name + "]"
		if builder.Len()+len(line) > ImportMaxMessageBytes {
			return ImportMessage{}, tooLong
		}
		builder.WriteString(line)
	}
	text := builder.String()
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return ImportMessage{}, refuseImport("import_bad_text", fmt.Sprintf("Message %d is not valid text.", number))
	}
	return ImportMessage{Role: message.Role, Text: text, CreatedAt: created.UTC()}, nil
}

// importTitle is the title of the new chat: the title of the file, cleaned to
// one line of plain text, after ImportTitlePrefix. A file with no title gets the
// prefix alone with "chat".
func importTitle(name string) string {
	cleaned := strings.Join(strings.FieldsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }), " ")
	if cleaned == "" {
		cleaned = "chat"
	}
	room := MaxConversationNameLength - utf8.RuneCountInString(ImportTitlePrefix)
	if runes := []rune(cleaned); len(runes) > room {
		cleaned = string(runes[:room])
	}
	return ImportTitlePrefix + cleaned
}

// importFileName is a file name of the export, as one line of plain text.
func importFileName(name string) string {
	cleaned := strings.Join(strings.FieldsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }), " ")
	if runes := []rune(cleaned); len(runes) > importMaxFileName {
		cleaned = string(runes[:importMaxFileName])
	}
	return cleaned
}

// readImportTranscript takes `transcript.json` out of an export archive. Nothing
// else is read or written: the entry is found by its exact name, its declared
// size is checked before it is read, and the read itself is bounded.
func readImportTranscript(raw []byte) ([]byte, error) {
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, refuseImport("import_not_a_chat", "The file is not a chat export. Choose a .json or .zip file that the chat export made.")
	}
	if len(archive.File) > importMaxZipEntries {
		return nil, refuseImport("import_too_large", "The archive holds too many files.")
	}
	var transcript *zip.File
	for _, entry := range archive.File {
		if entry.Name != importTranscriptName {
			continue
		}
		if transcript != nil {
			return nil, refuseImport("import_not_a_chat", "The archive holds more than one transcript.json.")
		}
		transcript = entry
	}
	if transcript != nil {
		return readImportEntry(transcript)
	}
	return nil, refuseImport("import_not_a_chat", "The archive has no transcript.json. Choose a file that the chat export made.")
}

// readImportEntry reads one entry. The declared size is checked first, and the
// read is bounded whatever the entry declares: an entry that holds more than it
// says (a zip bomb) stops at ImportMaxJSONBytes and is refused.
func readImportEntry(entry *zip.File) ([]byte, error) {
	if entry.UncompressedSize64 > ImportMaxJSONBytes {
		return nil, refuseImport("import_too_large", "The chat is too large to import.")
	}
	reader, err := entry.Open()
	if err != nil {
		return nil, refuseImport("import_not_a_chat", "The archive could not be read.")
	}
	defer func() { _ = reader.Close() }()
	out, err := io.ReadAll(io.LimitReader(reader, ImportMaxJSONBytes+1))
	if err != nil {
		return nil, refuseImport("import_not_a_chat", "The archive could not be read.")
	}
	if len(out) > ImportMaxJSONBytes {
		return nil, refuseImport("import_too_large", "The chat is too large to import.")
	}
	return out, nil
}

// importSlots is one replica's set of imports in flight (ImportMaxConcurrent).
var importSlots = make(chan struct{}, ImportMaxConcurrent)

// acquireImportSlot takes a slot without waiting; false when all are taken.
func acquireImportSlot() bool {
	select {
	case importSlots <- struct{}{}:
		return true
	default:
		return false
	}
}

func releaseImportSlot() { <-importSlots }

// readImportFile reads the `file` part of the multipart body. Nothing else of
// the form is read, and the file is held in memory only up to ImportMaxBodyBytes.
func readImportFile(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, ImportMaxBodyBytes+(1<<20))
	form, err := r.MultipartReader()
	if err != nil {
		return nil, refuseImport("import_not_a_file", "Send the chat file as a multipart form with one file part.")
	}
	for {
		part, err := form.NextPart()
		if errors.Is(err, io.EOF) {
			return nil, refuseImport("import_not_a_file", "Send the chat file as a multipart form with one file part.")
		}
		if err != nil {
			return nil, &importRefusal{status: http.StatusRequestEntityTooLarge, code: "import_too_large", message: "The file is too large to import."}
		}
		if part.FormName() != "file" {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(part, ImportMaxBodyBytes+1))
		if err != nil || len(raw) > ImportMaxBodyBytes {
			return nil, &importRefusal{status: http.StatusRequestEntityTooLarge, code: "import_too_large", message: "The file is too large to import."}
		}
		return raw, nil
	}
}

// Import serves importConversation: the file in the body, the new private chat
// in the answer, in the row shape of listConversations.
func (h *Handler) Import(w http.ResponseWriter, r *http.Request) {
	importer, ok := h.repo.(ConversationImporter)
	pool, _ := h.pool.(*pgxpool.Pool)
	if !ok || pool == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "chat import is not supported by this composition"})
		return
	}
	projectID := chi.URLParam(r, "projectID")
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	if !acquireImportSlot() {
		w.Header().Set("Retry-After", "5")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "import_busy", "message": "Other imports are running. Try again in a few seconds.", "retryable": true})
		return
	}
	defer releaseImportSlot()
	// A slow sender does not hold the slot for ever.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(importReadWindow))
	raw, err := readImportFile(w, r)
	if err != nil {
		if !writeImportRefusal(w, err) {
			apierr.Write(w, err)
		}
		return
	}
	request, err := ParseImport(raw, time.Now())
	if err != nil {
		if !writeImportRefusal(w, err) {
			apierr.Write(w, err)
		}
		return
	}
	result, err := importer.ImportConversation(r.Context(), projectID, request)
	if err != nil {
		if errors.Is(err, ErrImportNotAllowed) {
			apierr.Write(w, apierr.Forbidden("this project takes no import"))
			return
		}
		apierr.Write(w, err)
		return
	}
	row, err := conversationRow(r.Context(), pool, s, projectID, result.ID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	audit.Annotate(r.Context(), audit.Annotation{Action: "conversation.import", EntityType: "conversation", EntityGUID: audit.GUID(result.ID)})
	if h.events != nil {
		payload := map[string]any{"conversation_id": result.ID.String(), "name": row["name"]}
		if actor, actorErr := chatauthority.Actor(r.Context()); actorErr == nil {
			payload["created_by"] = actor.String()
		}
		h.events.Emit(r.Context(), projectID, "conversation.created", payload)
	}
	writeJSON(w, http.StatusCreated, row)
}
