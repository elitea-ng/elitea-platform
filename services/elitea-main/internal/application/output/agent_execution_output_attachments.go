package output

import (
	"bytes"
	"encoding/json"
	"strings"
)

const (
	MaxAgentExecutionOutputAttachments     = 32
	MaxAgentExecutionOutputAttachmentBytes = 48 * 1024
	maxOutputAttachmentFieldBytes          = 256
)

// AgentExecutionOutputAttachment is one validated assistant-produced file
// uploaded by the worker to conversation-scoped artifact storage and linked
// onto the assistant response message group.
type AgentExecutionOutputAttachment struct {
	ItemID         string
	Name           string
	Bucket         string
	AttachmentType string
	Content        []byte
	MediaType      string
	SizeBytes      uint64
	SHA256         string
}

func (a AgentExecutionOutputAttachment) Validate() error {
	if !validAttachmentItemID(a.ItemID) ||
		!validOutputAttachmentField(a.Name) ||
		!validOutputAttachmentField(a.Bucket) ||
		!validOutputAttachmentKind(a.AttachmentType) ||
		!validAttachmentContentChunks(a.Content) ||
		len(a.Content) > MaxAgentExecutionAttachmentContentBytes {
		return ErrInvalidAgentExecutionOutput
	}
	if a.MediaType != "" && !validOutputAttachmentField(a.MediaType) {
		return ErrInvalidAgentExecutionOutput
	}
	if a.SHA256 != "" && !validLowerHexSHA256(a.SHA256) {
		return ErrInvalidAgentExecutionOutput
	}
	return nil
}

// AcceptedAgentExecutionOutputAttachments mirrors
// AcceptedAgentExecutionAttachmentContents: keeps only well-formed entries
// within bounds and drops malformed/duplicate ones so a bad attachment never
// forfeits the assistant's persisted answer.
func AcceptedAgentExecutionOutputAttachments(
	entries []AgentExecutionOutputAttachment,
) []AgentExecutionOutputAttachment {
	if len(entries) == 0 || len(entries) > MaxAgentExecutionOutputAttachments {
		return nil
	}
	total := 0
	for _, entry := range entries {
		total += len(entry.Content)
		if total > MaxAgentExecutionOutputAttachmentBytes {
			return nil
		}
	}
	seenIDs := make(map[string]int, len(entries))
	for _, entry := range entries {
		seenIDs[entry.ItemID]++
	}
	accepted := make([]AgentExecutionOutputAttachment, 0, len(entries))
	for _, entry := range entries {
		if seenIDs[entry.ItemID] != 1 {
			continue
		}
		if entry.Validate() != nil {
			continue
		}
		var compact bytes.Buffer
		if json.Compact(&compact, entry.Content) != nil {
			continue
		}
		entry.Content = compact.Bytes()
		accepted = append(accepted, entry)
	}
	if len(accepted) == 0 {
		return nil
	}
	return accepted
}

func validateAgentExecutionOutputAttachments(entries []AgentExecutionOutputAttachment) error {
	if len(entries) > MaxAgentExecutionOutputAttachments {
		return ErrInvalidAgentExecutionOutput
	}
	total := 0
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if err := entry.Validate(); err != nil {
			return err
		}
		if _, dup := seen[entry.ItemID]; dup {
			return ErrInvalidAgentExecutionOutput
		}
		seen[entry.ItemID] = struct{}{}
		total += len(entry.Content)
		if total > MaxAgentExecutionOutputAttachmentBytes {
			return ErrInvalidAgentExecutionOutput
		}
	}
	return nil
}

func validOutputAttachmentField(value string) bool {
	return value != "" &&
		len(value) <= maxOutputAttachmentFieldBytes &&
		!strings.ContainsAny(value, "\x00\r\n") &&
		!strings.Contains(value, "..")
}

func validOutputAttachmentKind(value string) bool {
	return value == "file" || value == "image"
}

func validLowerHexSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
