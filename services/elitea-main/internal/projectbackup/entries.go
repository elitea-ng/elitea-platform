package projectbackup

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// entryNamePatterns are the only names an archive may carry. A name is never
// built from text of the archive; a new section of a later format adds its own
// pattern here.
var entryNamePatterns = []*regexp.Regexp{
	regexp.MustCompile(`^manifest\.json$`),
	regexp.MustCompile(`^definitions\.json$`),
	regexp.MustCompile(`^memory\.jsonl$`),
	regexp.MustCompile(`^members\.json$`),
	regexp.MustCompile(`^secrets\.json$`),
	regexp.MustCompile(`^files/index\.json$`),
	regexp.MustCompile(`^files/[0-9a-f]{64}$`),
	regexp.MustCompile(`^chats/[a-z0-9_-]{1,64}\.jsonl$`),
	regexp.MustCompile(`^history/[a-z0-9_-]{1,64}\.jsonl$`),
	regexp.MustCompile(`^attachments/[0-9]{1,6}$`),
}

// ValidEntryName reports a name that a writer may write and a reader may read.
// It has no directory part that climbs, no absolute start, no backslash, no
// control character and no repeat of a separator: the patterns allow nothing
// else.
func ValidEntryName(name string) bool {
	if name == "" || len(name) > MaxNameBytes || !utf8.ValidString(name) {
		return false
	}
	if strings.ContainsAny(name, "\\\x00") || strings.Contains(name, "..") || strings.HasPrefix(name, "/") {
		return false
	}
	for _, pattern := range entryNamePatterns {
		if pattern.MatchString(name) {
			return true
		}
	}
	return false
}

// entryLimit is the most an entry may hold when unpacked.
func entryLimit(name string) int64 {
	switch {
	case name == DefinitionsName:
		return MaxDefinitionsBytes
	case name == ManifestName:
		return 8 << 20
	case strings.HasPrefix(name, FilesPrefix) && name != FilesIndexName:
		return MaxFileBytes
	case strings.HasPrefix(name, ChatAttachmentPrefix):
		return MaxChatAttachmentBytes
	case name == FilesIndexName:
		return 32 << 20
	default:
		return MaxEntryBytes
	}
}
