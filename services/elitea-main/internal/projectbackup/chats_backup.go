package projectbackup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ErrChatAttachmentMissing is returned by a ChatSource when the stored bytes of
// an attachment are gone. The backup then lists the attachment as left out; the
// chat comes back with a plain text where the file was.
var ErrChatAttachmentMissing = errors.New("projectbackup: the bytes of an attachment are missing")

// chatsWritten is what the chats section of a backup reports.
type chatsWritten struct {
	record CategoryRecord
	counts []CountRecord
	// excluded lists what the chats category does not hold, for the summary.
	excluded []CountRecord
	// notes lists what IS in the archive with a caveat; it is not a list of what
	// is left out.
	notes []CountRecord
}

// streamEntry writes one entry of the archive from a producer that runs in its
// own goroutine, so a section of any length passes through a pipe and is never
// held whole. A failure of the producer or of the writer ends both.
func streamEntry(archive *Writer, name string, produce func(w io.Writer) error) error {
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := produce(writer)
		_ = writer.CloseWithError(err)
		done <- err
	}()
	addErr := archive.Add(name, reader)
	_ = reader.CloseWithError(addErr)
	produceErr := <-done
	if addErr != nil {
		return addErr
	}
	return produceErr
}

// definitionNames lists the agents and the toolkits that the definitions hold,
// by the name that the definitions give them inside the file.
func definitionNames(defs Definitions) (agents, toolkits map[string]bool) {
	agents, toolkits = map[string]bool{}, map[string]bool{}
	for _, entry := range defs.Applications {
		if name, _ := entry["import_uuid"].(string); name != "" {
			agents[name] = true
		}
	}
	for _, entry := range defs.Toolkits {
		if name, _ := entry["import_uuid"].(string); name != "" {
			toolkits[name] = true
		}
	}
	return agents, toolkits
}

// resolveParticipants turns what the source read about an agent or a toolkit
// into a name inside the archive. A participant that the definitions do not hold
// (an agent of another project, one that was deleted) keeps its display text
// only; it never keeps an id.
func resolveParticipants(head *ChatHead, project objectids.ProjectID, agents, toolkits map[string]bool) {
	for index := range head.Participants {
		participant := &head.Participants[index]
		inProject := participant.EntityProject == "" || participant.EntityProject == project.String()
		switch participant.Kind {
		case "application":
			if inProject && agents[participant.EntityID] {
				participant.Entity = participant.EntityID
			}
		case "toolkit":
			if inProject && toolkits["tool-"+participant.EntityID] {
				participant.Entity = "tool-" + participant.EntityID
			}
		}
		participant.EntityID, participant.EntityProject = "", ""
	}
}

// chatRef is the name of the nth chat inside the archive.
func chatRef(number int) string { return fmt.Sprintf("c%d", number) }

// textContent says whether the bytes of an attachment are text that the
// scrubber can read.
func textContent(contentType, name string) bool {
	contentType = strings.ToLower(contentType)
	if strings.HasPrefix(contentType, "text/") {
		return true
	}
	switch contentType {
	case "application/json", "application/xml", "application/x-yaml", "application/yaml",
		"application/csv", "application/javascript", "image/svg+xml":
		return true
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".txt", ".md", ".csv", ".json", ".xml", ".yaml", ".yml", ".html", ".htm", ".log", ".svg", ".tsv":
		return true
	}
	return false
}

// writeChats writes the chats section: the attachments first (so the index
// says what was left out), then the index, the chats and the personal memory.
// Every text goes through the scrubber. Nothing is held whole: the chats and the
// memory pass through a pipe, an attachment is held one at a time.
func (s *Service) writeChats(ctx context.Context, project objectids.ProjectID, person objectids.UserID, defs Definitions, archive *Writer, scrub *Scrubber, alive func() error) (chatsWritten, error) {
	var out chatsWritten
	others := false
	if s.ChatPolicy != nil {
		// An unreadable setting is off: a database fault never widens the policy.
		if allowed, err := s.ChatPolicy.AllowOthersChats(ctx); err == nil {
			others = allowed
		}
	}
	selection := ChatSelection{Person: person, Others: others}
	plan, err := s.Chats.PlanChats(ctx, project, selection)
	if err != nil {
		return out, err
	}
	if len(plan.Chats) > MaxChats {
		return out, ErrLimits
	}

	position := make(map[string]int, len(plan.Chats))
	for index, id := range plan.Chats {
		position[id] = index + 1
	}
	var metas []ChatAttachmentMeta
	if err := s.Chats.ChatAttachments(ctx, project, plan.Chats, func(chat string, meta ChatAttachmentMeta) error {
		if len(metas) >= MaxChatAttachments {
			return ErrLimits
		}
		number, known := position[chat]
		if !known {
			return ErrUnreadable
		}
		meta.Chat = chatRef(number)
		metas = append(metas, meta)
		return nil
	}); err != nil {
		return out, err
	}
	var total int64
	carried, leftOutFiles, unscanned := 0, 0, 0
	for index := range metas {
		if err := alive(); err != nil {
			return out, err
		}
		written, err := s.writeChatAttachment(ctx, project, archive, scrub, &metas[index], index+1, &total)
		if err != nil {
			return out, err
		}
		if written {
			carried++
			if !textContent(metas[index].ContentType, metas[index].Name) {
				unscanned++
			}
		} else {
			leftOutFiles++
		}
	}
	// The key of a stored object holds the id of the source chat: the file shows
	// a number instead, in the index and in the items alike.
	keys := make(map[[2]string]string, len(metas))
	for i := range metas {
		original := metas[i].Key
		metas[i].Key = fmt.Sprintf("f%d", i+1)
		keys[[2]string{metas[i].Chat, original}] = metas[i].Key
	}
	var index bytes.Buffer
	lines := json.NewEncoder(&index)
	for _, meta := range metas {
		if err := lines.Encode(meta); err != nil {
			return out, fmt.Errorf("projectbackup: encode the attachment index: %w", err)
		}
	}
	if err := archive.AddBytes(ChatAttachmentsName, index.Bytes()); err != nil {
		return out, err
	}

	agents, toolkits := definitionNames(defs)
	chatCount, messageCount := 0, 0
	err = streamEntry(archive, ChatsName, func(w io.Writer) error {
		encoder := json.NewEncoder(w)
		for _, id := range plan.Chats {
			if err := alive(); err != nil {
				return err
			}
			label, messageNo, chatNumber := "", 0, 0
			err := s.Chats.ReadChat(ctx, project, selection, id, func(line ChatLine) error {
				if line.Chat != nil && line.Message != nil || line.Chat == nil && line.Message == nil {
					return ErrUnreadable
				}
				if head := line.Chat; head != nil {
					chatCount++
					chatNumber = chatCount
					head.Ref = chatRef(chatNumber)
					label, messageNo = fmt.Sprintf("chat %d", chatCount), 0
					resolveParticipants(head, project, agents, toolkits)
					if err := scrubChatHead(scrub, label, head); err != nil {
						return err
					}
					return encoder.Encode(line)
				}
				messageCount++
				messageNo++
				line.Message.Chat = chatRef(chatNumber)
				line.Message.Ref = fmt.Sprintf("m%d", messageNo)
				for i := range line.Message.Items {
					if attachment := line.Message.Items[i].Attachment; attachment != nil {
						attachment.Key = keys[[2]string{chatRef(chatNumber), attachment.Key}]
						if attachment.Key == "" {
							attachment.Key = "f0" // a file that is not listed: the text shows without it
						}
					}
				}
				if messageCount > MaxChatMessages || messageNo > MaxChatMessagesPerChat {
					return ErrLimits
				}
				if err := scrubChatMessage(scrub, label, messageNo, line.Message); err != nil {
					return err
				}
				return encoder.Encode(line)
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return out, err
	}

	memoryCount, memoryLeftOut := 0, 0
	err = streamEntry(archive, PersonalMemoryName, func(w io.Writer) error {
		encoder := json.NewEncoder(w)
		var err error
		memoryLeftOut, err = s.Chats.PersonalMemory(ctx, project, selection, func(entry PersonalMemoryEntry) error {
			memoryCount++
			if memoryCount > MaxPersonalMemory {
				return ErrLimits
			}
			text, err := scrub.Text("personal_memory", fmt.Sprintf("entry %d", memoryCount), "content", entry.Content)
			if err != nil {
				return err
			}
			entry.Content = text
			if strings.TrimSpace(entry.Content) == "" || len(entry.Content) > MaxPersonalMemoryBytes || utf8.RuneCountInString(entry.Content) > MaxPersonalMemoryRunes {
				memoryCount--
				return nil
			}
			return encoder.Encode(entry)
		})
		return err
	})
	if err != nil {
		return out, err
	}

	out.record = CategoryRecord{Category: CategoryChats, Included: true, Count: chatCount}
	if left := plan.LeftOut + memoryLeftOut; left > 0 {
		out.record.LeftOut, out.record.LeftOutReason = left, ReasonPrivateChatsOfOthers
	}
	out.counts = []CountRecord{
		{Type: "chats", Count: chatCount}, {Type: "chat_messages", Count: messageCount},
		{Type: "chat_attachments", Count: carried}, {Type: "personal_memory", Count: memoryCount},
	}
	if plan.OtherSources > 0 {
		out.excluded = append(out.excluded, CountRecord{Type: "chats_other_sources", Count: plan.OtherSources})
	}
	if unscanned > 0 {
		// Files that are not text cannot be checked for secrets. They are IN the
		// archive, so they are a note and never stand among the excluded.
		out.notes = append(out.notes, CountRecord{Type: "chat_attachments_not_scanned", Count: unscanned})
	}
	if leftOutFiles > 0 {
		out.counts = append(out.counts, CountRecord{Type: "chat_attachments_left_out", Count: leftOutFiles})
	}
	return out, nil
}

// writeChatAttachment copies the bytes of one attachment into its entry. A file
// that is over the size limit, whose bytes are gone, or whose text looks like it
// holds a credential, is left out and the index says why. A binary file is not
// read for secrets: no scanner can judge it.
func (s *Service) writeChatAttachment(ctx context.Context, project objectids.ProjectID, archive *Writer, scrub *Scrubber, meta *ChatAttachmentMeta, number int, total *int64) (bool, error) {
	meta.Entry, meta.LeftOut = "", ""
	if meta.Size > MaxChatAttachmentBytes {
		meta.LeftOut = AttachmentTooLarge
		return false, nil
	}
	if *total+meta.Size > MaxChatAttachmentsTotal {
		return false, ErrLimits
	}
	reader, err := s.Chats.OpenChatAttachment(ctx, project, *meta)
	if errors.Is(err, ErrChatAttachmentMissing) {
		meta.LeftOut = AttachmentMissing
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = reader.Close() }()
	entry := fmt.Sprintf(chatAttachmentEntryFm, number)
	if textContent(meta.ContentType, meta.Name) {
		data, err := io.ReadAll(io.LimitReader(reader, MaxChatAttachmentBytes+1))
		if err != nil {
			return false, err
		}
		if len(data) > MaxChatAttachmentBytes {
			meta.LeftOut = AttachmentTooLarge
			return false, nil
		}
		label := fmt.Sprintf("attachment %d", number)
		if len(data) > MaxScanBytes {
			scrub.Note("chat_attachment", label, "file")
			meta.LeftOut = AttachmentWithheld
			return false, nil
		}
		cleaned, err := scrub.Text("chat_attachment", label, "file", string(data))
		if err != nil {
			return false, err
		}
		if cleaned != string(data) {
			meta.LeftOut = AttachmentWithheld
			return false, nil
		}
		if err := archive.AddBytes(entry, data); err != nil {
			return false, err
		}
		meta.Entry, meta.Size = entry, int64(len(data))
		*total += meta.Size
		return true, nil
	}
	if err := archive.Add(entry, io.LimitReader(reader, MaxChatAttachmentBytes+1)); err != nil {
		return false, err
	}
	records := archive.Records()
	size := records[len(records)-1].Size
	meta.Entry, meta.Size = entry, size
	*total += size
	return true, nil
}

// scrubChatHead scrubs the texts of a chat head.
func scrubChatHead(scrub *Scrubber, label string, head *ChatHead) error {
	name, err := scrub.Text("chat", label, "name", head.Name)
	if err != nil {
		return err
	}
	head.Name = name
	instructions, err := scrub.Text("chat", label, "instructions", head.Instructions)
	if err != nil {
		return err
	}
	head.Instructions = instructions
	for index := range head.Participants {
		participant := &head.Participants[index]
		text, err := scrub.Text("chat", label, "participant name", participant.Name)
		if err != nil {
			return err
		}
		participant.Name = text
	}
	return nil
}

// scrubChatMessage scrubs every text of a message. The report names the chat by
// its place in the archive and the message by its number, never by a title.
func scrubChatMessage(scrub *Scrubber, label string, number int, message *ChatMessage) error {
	field := func(part string) string { return fmt.Sprintf("message %d %s", number, part) }
	if message.Error != "" {
		text, err := scrub.Text("chat", label, field("error"), message.Error)
		if err != nil {
			return err
		}
		message.Error = text
	}
	for index := range message.Items {
		item := &message.Items[index]
		switch item.Type {
		case ItemText:
			text, err := scrub.Text("chat", label, field("text"), item.Text)
			if err != nil {
				return err
			}
			item.Text = text
		case ItemCanvas:
			if item.Canvas == nil {
				continue
			}
			name, err := scrub.Text("chat", label, field("canvas name"), item.Canvas.Name)
			if err != nil {
				return err
			}
			item.Canvas.Name = name
			for version := range item.Canvas.Versions {
				text, err := scrub.Text("chat", label, field("canvas"), item.Canvas.Versions[version].Content)
				if err != nil {
					return err
				}
				item.Canvas.Versions[version].Content = text
			}
		}
	}
	return nil
}
