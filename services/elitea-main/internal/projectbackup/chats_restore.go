package projectbackup

import (
	"bytes"
	"context"
	"fmt"
	"io"
)

// chatRestore builds what the sink reads of the chats section of an opened
// archive. The readers check the shape of every line (ReadChatLines), cut the
// texts that look like a credential (so a file edited by hand cannot plant one),
// and check each entry against the manifest while they read it.
func (s *Service) chatRestore(ctx context.Context, o *Opened, withChats, withMemory bool) (*ChatRestore, error) {
	in := &ChatRestore{WithChats: withChats, WithMemory: withMemory}
	if s.ChatPolicy != nil {
		// An unreadable setting is off: the private chats of others stay out.
		if allowed, err := s.ChatPolicy.AllowOthersChats(ctx); err == nil {
			in.Others = allowed
		}
	}
	now := s.now()
	// The mark stands in every archive, so it counts only for a backup that this
	// server keeps itself. An uploaded file may carry a copied mark.
	in.SameInstallation = o.Kept && o.Manifest.Installation != "" && o.Manifest.Installation == s.installationMark(ctx)
	if _, present := o.Manifest.Entry(ChatsName); !present {
		return nil, ErrUnreadable
	}
	in.Chats = func(yield func(ChatLine) error) error {
		reader, err := o.Reader.Open(ChatsName)
		if err != nil {
			return err
		}
		defer func() { _ = reader.Close() }()
		scrub := NewPlatformScrubber()
		chatNo, messageNo := 0, 0
		return ReadChatLines(reader, now, func(line ChatLine) error {
			if line.Chat != nil {
				chatNo++
				messageNo = 0
				return aroundScrub(scrubChatHead(scrub, fmt.Sprintf("chat %d", chatNo), line.Chat), line, yield)
			}
			messageNo++
			return aroundScrub(scrubChatMessage(scrub, fmt.Sprintf("chat %d", chatNo), messageNo, line.Message), line, yield)
		})
	}
	if _, present := o.Manifest.Entry(ChatAttachmentsName); present {
		data, err := o.Reader.ReadAll(ChatAttachmentsName, 32<<20)
		if err != nil {
			return nil, err
		}
		in.Attachments, err = ReadChatAttachments(bytes.NewReader(data), func(name string) bool {
			_, found := o.Manifest.Entry(name)
			return found
		})
		if err != nil {
			return nil, err
		}
	}
	in.OpenAttachment = func(entry string) (io.ReadCloser, error) { return o.Reader.Open(entry) }
	if _, present := o.Manifest.Entry(PersonalMemoryName); present {
		in.Memory = func(yield func(PersonalMemoryEntry) error) error {
			reader, err := o.Reader.Open(PersonalMemoryName)
			if err != nil {
				return err
			}
			defer func() { _ = reader.Close() }()
			scrub := NewPlatformScrubber()
			number := 0
			return ReadPersonalMemory(reader, now, func(entry PersonalMemoryEntry) error {
				number++
				text, err := scrub.Text("personal_memory", fmt.Sprintf("entry %d", number), "content", entry.Content)
				if err != nil {
					return err
				}
				entry.Content = text
				return yield(entry)
			})
		}
	}
	return in, nil
}

// aroundScrub passes a line on when its texts were scrubbed without a failure.
func aroundScrub(err error, line ChatLine, yield func(ChatLine) error) error {
	if err != nil {
		return err
	}
	return yield(line)
}
