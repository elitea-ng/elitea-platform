package conversations

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// Conversation export as a zip (`format=zip`, issue 3748): the JSON transcript
// plus the files the conversation carries.
//
// LAYOUT. `transcript.json` is the same document `format=json` serves, with one
// addition: each message that carried files lists them under `attachments`,
// and every entry names the zip path of its bytes (`attachments/<name>`). The
// path is the file's own stored name, which is unique within a conversation
// (an upload whose name is taken is numbered, issue 1059), so a path is stable
// across two exports of the same conversation.
//
// WHICH FILES. Exactly the attachments the transcript's own message items name,
// and only those the caller may read: the conversation was authorised by the
// route (authorizeConversation), and a file is added only when it sits in the
// project's attachment bucket under THIS conversation's key prefix and has a
// metadata row, the same three gates DownloadAttachment applies. An item that
// names anything else is listed in the transcript with `included: false` and
// no path, never fetched. Agent-produced files are stored as attachment items
// of the answer that made them, so they travel the same way; files held in
// other buckets are not conversation-scoped and are not reachable here.
//
// BOUNDS. At most exportZipMaxFiles files and exportZipMaxBytes bytes of file
// content, judged on the metadata rows BEFORE any byte is written. A
// conversation over either bound is refused with 413 `export_too_large` and
// nothing is sent: a zip that stopped part-way would look complete.
//
// STREAMING. The archive is written straight to the response; a file is copied
// from the object store to the zip without being held in memory, so the
// server's memory use does not grow with the size of the export. A failure
// after the first byte aborts the connection rather than finishing a zip that
// is missing files.
const (
	exportZipMaxFiles = 200
	// exportZipMaxItems bounds the attachment items one export inspects, each
	// of which costs a metadata read. The web client holds the archive in
	// memory to save it, so the byte bound is also what a browser can hold.
	exportZipMaxItems = 1000
	// exportZipSlots is how many zip exports one process serves at once; each
	// can deflate up to exportZipMaxBytes.
	exportZipSlots    = 8
	exportZipMaxBytes = 256 << 20
)

// exportZipGate holds the slots; a request that finds none is refused.
var exportZipGate = make(chan struct{}, exportZipSlots)

// uuidKeyPrefix matches the `{conversationUUID}` an attachment key starts with.
var uuidKeyPrefix = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// exportAttachment is one file of a message in the zip transcript.
type exportAttachment struct {
	Name      string `json:"name"`
	MediaType string `json:"media_type,omitempty"`
	Size      int64  `json:"size,omitempty"`
	// Included is false for a file the export could not add: it is not in
	// the conversation's own attachment space or its stored object is gone.
	Included bool `json:"included"`
	// Path is where the bytes are in the zip; empty when Included is false.
	Path string `json:"path,omitempty"`
}

// exportFile is one object the zip copies.
type exportFile struct {
	ref  storage.ObjectRef
	path string
	size int64
}

// exportTooLarge is the 413 for a conversation whose files exceed a bound.
func exportTooLarge(message string) error {
	return &apierr.APIError{Status: http.StatusRequestEntityTooLarge, Code: "export_too_large", Message: message}
}

// exportAttachmentItem reads one message item's file name and bucket.
func exportAttachmentItem(item map[string]any) (name, bucket, mediaType string, ok bool) {
	if kind, _ := item["item_type"].(string); kind != "attachment_message" {
		return "", "", "", false
	}
	details, _ := item["item_details"].(map[string]any)
	name, _ = details["name"].(string)
	bucket, _ = details["bucket"].(string)
	mediaType, _ = details["attachment_type"].(string)
	return name, bucket, mediaType, name != ""
}

// collectExportFiles annotates doc's messages with their attachments and
// returns the objects to copy, judged against the bounds. messages is in
// document order (buildExportDocumentWithMessages).
func (h *Handler) collectExportFiles(r *http.Request, projectIDText string, doc *exportDocument, messages []Message) ([]exportFile, error) {
	type pending struct {
		message int
		name    string
		bucket  string
		media   string
	}
	var wanted []pending
	for i, message := range messages {
		for _, item := range message.MessageItems {
			if name, bucket, media, ok := exportAttachmentItem(item); ok {
				wanted = append(wanted, pending{message: i, name: name, bucket: bucket, media: media})
			}
		}
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	if len(wanted) > exportZipMaxItems {
		return nil, exportTooLarge(fmt.Sprintf("this conversation has more than %d attachments and cannot be exported as a zip", exportZipMaxItems))
	}
	if h.store == nil || h.attachments == nil {
		return nil, apierr.NotImplemented("chat attachments are not stored on this deployment")
	}
	projectID, err := objectids.ParseProjectID(projectIDText)
	if err != nil || projectID <= 0 {
		return nil, apierr.BadRequest("invalid project id")
	}
	bucketName, _, _, err := h.attachments.AttachmentPolicy(r.Context(), projectID.Int64())
	if err != nil {
		return nil, apierr.Internal("get project storage policy: " + err.Error())
	}
	if bucketName == "" {
		bucketName = storage.DefaultAttachmentBucket
	}
	// A conversation with no uuid has no attachment space: the gate below
	// fails closed instead of matching a key that starts with "/".
	prefix := doc.UUID + "/"
	prefixValid := uuidKeyPrefix.MatchString(doc.UUID)

	var files []exportFile
	seen := map[string]int{} // key -> index in files
	var total int64
	for _, want := range wanted {
		entry := exportAttachment{Name: want.name, MediaType: want.media}
		if i := strings.LastIndex(entry.Name, "/"); i >= 0 {
			entry.Name = entry.Name[i+1:]
		}
		dedupeKey := want.bucket + "\x00" + want.name
		if index, dup := seen[dedupeKey]; dup {
			entry.Included, entry.Path, entry.Size = true, files[index].path, files[index].size
			doc.Messages[want.message].Attachments = append(doc.Messages[want.message].Attachments, entry)
			continue
		}
		var file exportFile
		ok := false
		if prefixValid {
			file, ok = h.exportableFile(r, projectID, projectIDText, bucketName, prefix, want.bucket, want.name, &entry)
		}
		if ok {
			if len(files)+1 > exportZipMaxFiles {
				return nil, exportTooLarge(fmt.Sprintf("this conversation has more than %d files and cannot be exported as a zip", exportZipMaxFiles))
			}
			total += file.size
			if total > exportZipMaxBytes {
				return nil, exportTooLarge(fmt.Sprintf("the files of this conversation are larger than %d MiB and cannot be exported as a zip", exportZipMaxBytes>>20))
			}
			seen[dedupeKey] = len(files)
			files = append(files, file)
		}
		doc.Messages[want.message].Attachments = append(doc.Messages[want.message].Attachments, entry)
	}
	return files, nil
}

// exportableFile applies the three read gates to one item and fills entry.
func (h *Handler) exportableFile(r *http.Request, projectID objectids.ProjectID, projectIDText, bucketName, prefix, itemBucket, itemName string, entry *exportAttachment) (exportFile, bool) {
	if itemBucket != bucketName || !strings.HasPrefix(itemName, prefix) {
		return exportFile{}, false
	}
	name, ok := attachmentDownloadName(strings.TrimPrefix(itemName, prefix), false)
	if !ok {
		return exportFile{}, false
	}
	info, err := h.attachments.AttachmentObject(r.Context(), projectID.Int64(), bucketName, itemName)
	if err != nil {
		return exportFile{}, false
	}
	ref, err := storage.NewObjectRef(projectIDText, bucketName, itemName)
	if err != nil {
		return exportFile{}, false
	}
	entry.Name = name
	entry.Included = true
	entry.Path = "attachments/" + name
	entry.Size = info.ByteLength
	if entry.MediaType == "" || entry.MediaType == "file" {
		entry.MediaType = info.MediaType
	}
	return exportFile{ref: ref, path: entry.Path, size: info.ByteLength}, true
}

// exportZip serves `format=zip`.
func (h *Handler) exportZip(w http.ResponseWriter, r *http.Request, projectID, conversationID string) {
	select {
	case exportZipGate <- struct{}{}:
		defer func() { <-exportZipGate }()
	default:
		w.Header().Set("Retry-After", "5")
		apierr.WriteStatus(w, http.StatusTooManyRequests, "too many zip exports are running; try again shortly")
		return
	}
	doc, messages, err := h.buildExportDocumentWithMessages(r, projectID, conversationID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	files, err := h.collectExportFiles(r, projectID, &doc, messages)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	transcript, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		apierr.Write(w, fmt.Errorf("conversations: encode export: %w", err))
		return
	}

	filename := exportFilename(doc.Name, doc.ID, "zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition")
	w.WriteHeader(http.StatusOK)

	if err := h.writeExportZip(r, w, doc.ExportedAt, append(transcript, '\n'), files); err != nil {
		// Headers are out; a truncated archive must not look finished.
		panic(http.ErrAbortHandler)
	}
}

func (h *Handler) writeExportZip(r *http.Request, w io.Writer, modified time.Time, transcript []byte, files []exportFile) error {
	archive := zip.NewWriter(w)
	entry, err := archive.CreateHeader(&zip.FileHeader{Name: "transcript.json", Method: zip.Deflate, Modified: modified})
	if err != nil {
		return err
	}
	if _, err := entry.Write(transcript); err != nil {
		return err
	}
	for _, file := range files {
		if err := h.copyExportFile(r, archive, modified, file); err != nil {
			return err
		}
	}
	return archive.Close()
}

func (h *Handler) copyExportFile(r *http.Request, archive *zip.Writer, modified time.Time, file exportFile) error {
	body, _, err := h.store.Get(r.Context(), file.ref, nil)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	entry, err := archive.CreateHeader(&zip.FileHeader{Name: file.path, Method: zip.Deflate, Modified: modified})
	if err != nil {
		return err
	}
	// One byte past the recorded size, so an object that grew since the
	// bound was judged is caught instead of copied.
	written, err := io.Copy(entry, io.LimitReader(body, file.size+1))
	if err != nil {
		return err
	}
	if written != file.size {
		return errors.New("attachment length disagrees with its metadata row")
	}
	return nil
}
