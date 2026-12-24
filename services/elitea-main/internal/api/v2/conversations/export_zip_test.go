package conversations_test

// format=zip (issue 3748): the transcript plus the files of the conversation.

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type zipFixture struct {
	router  chi.Router
	repo    *mockRepo
	objects *readableObjectStore
	store   *fakeAttachmentStore
}

func attachmentItem(name, bucket string) map[string]any {
	return map[string]any{
		"item_type":    "attachment_message",
		"order_index":  1,
		"item_details": map[string]any{"name": name, "bucket": bucket, "attachment_type": "file"},
	}
}

func newZipFixture(t *testing.T, items ...map[string]any) *zipFixture {
	t.Helper()
	store := newFakeAttachmentStore()
	objects := &readableObjectStore{fakeAttachmentObjectStore: newFakeAttachmentObjectStore()}
	repo := &mockRepo{
		getFn: func(_ context.Context, projectID, id string) (conversations.Conversation, error) {
			return conversations.Conversation{ID: "7", UUID: downloadConversation, ProjectID: projectID, Name: "Quarterly review"}, nil
		},
		listMessagesFn: func(_ context.Context, _, _ string, _ conversations.MessagesQuery) (conversations.MessagesListResponse, error) {
			return conversations.MessagesListResponse{Items: []conversations.Message{{
				ID: "1", UUID: "m-1", Role: "user", Content: "see the file", CreatedAt: time.Unix(1700000000, 0).UTC(), MessageItems: items,
			}}}, nil
		},
	}
	handler := conversations.NewHandler(repo).WithObjectStore(objects).WithAttachmentStore(store)
	router := chi.NewRouter()
	router.Get("/{projectID}/export/{conversationID}", handler.Export)
	return &zipFixture{router: router, repo: repo, objects: objects, store: store}
}

func (f *zipFixture) put(key string, content []byte, recordedLength int64) {
	bucketID, _ := f.store.RequireAttachmentBucket(context.Background(), objectids.ProjectIDFromTestNumber(1), "chat-attachments", 30)
	f.objects.objects[key] = content
	_ = f.store.RecordAttachmentObject(context.Background(), bucketID, key, recordedLength, "text/plain", nil)
}

func (f *zipFixture) get() *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "/00000000-0000-0000-0000-000000000001/export/"+downloadConversation+"?format=zip", nil)
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, request)
	return recorder
}

func readZip(t *testing.T, body []byte) map[string][]byte {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("response is not a zip: %v", err)
	}
	out := map[string][]byte{}
	for _, file := range archive.File {
		reader, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(reader)
		_ = reader.Close()
		out[file.Name] = data
	}
	return out
}

func TestExportZipHoldsTheTranscriptAndTheFilesItReferences(t *testing.T) {
	f := newZipFixture(t,
		attachmentItem(downloadConversation+"/notes.txt", "chat-attachments"),
		attachmentItem(downloadConversation+"/data.csv", "chat-attachments"),
	)
	f.put(downloadConversation+"/notes.txt", []byte("hello notes"), 11)
	f.put(downloadConversation+"/data.csv", []byte("a,b\n1,2\n"), 8)

	recorder := f.get()
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/zip" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := recorder.Header().Get("Content-Disposition"); got != `attachment; filename=Quarterly_review.zip` {
		t.Errorf("Content-Disposition = %q", got)
	}
	entries := readZip(t, recorder.Body.Bytes())
	if string(entries["attachments/notes.txt"]) != "hello notes" || string(entries["attachments/data.csv"]) != "a,b\n1,2\n" {
		t.Fatalf("attachment bytes wrong: %v", entries)
	}
	var doc struct {
		Messages []struct {
			Attachments []struct {
				Name     string `json:"name"`
				Path     string `json:"path"`
				Included bool   `json:"included"`
			} `json:"attachments"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(entries["transcript.json"], &doc); err != nil {
		t.Fatalf("transcript.json: %v", err)
	}
	if len(doc.Messages) != 1 || len(doc.Messages[0].Attachments) != 2 {
		t.Fatalf("transcript lists %+v", doc.Messages)
	}
	for _, a := range doc.Messages[0].Attachments {
		if !a.Included || a.Path != "attachments/"+a.Name {
			t.Errorf("attachment %+v is not referenced by a stable path", a)
		}
		if _, ok := entries[a.Path]; !ok {
			t.Errorf("transcript names %s which the zip does not hold", a.Path)
		}
	}
}

// A file outside this conversation's own attachment space is listed as not
// included and its bytes are never read.
func TestExportZipDoesNotReadFilesTheCallerMayNotRead(t *testing.T) {
	other := "11111111-1111-4111-8111-111111111111"
	f := newZipFixture(t,
		attachmentItem(other+"/secret.txt", "chat-attachments"),
		attachmentItem(downloadConversation+"/elsewhere.txt", "some-other-bucket"),
		attachmentItem(downloadConversation+"/../"+other+"/secret.txt", "chat-attachments"),
	)
	f.put(other+"/secret.txt", []byte("secret"), 6)
	f.put(downloadConversation+"/elsewhere.txt", []byte("x"), 1)

	recorder := f.get()
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d", recorder.Code)
	}
	entries := readZip(t, recorder.Body.Bytes())
	if len(entries) != 1 {
		t.Fatalf("zip holds %d entries, want the transcript alone", len(entries))
	}
	if f.objects.gets != 0 {
		t.Fatalf("%d object reads, want none", f.objects.gets)
	}
	if !bytes.Contains(entries["transcript.json"], []byte(`"included": false`)) {
		t.Errorf("transcript does not mark the files as not included: %s", entries["transcript.json"])
	}
}

func TestExportZipRefusesAnUnauthorisedCaller(t *testing.T) {
	f := newZipFixture(t, attachmentItem(downloadConversation+"/notes.txt", "chat-attachments"))
	f.put(downloadConversation+"/notes.txt", []byte("hello"), 5)
	f.repo.authorizeFn = func(context.Context, string, string) error { return apierr.NotFound("conversation not found") }
	recorder := f.get()
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", recorder.Code)
	}
	if f.objects.gets != 0 {
		t.Fatal("an object was read for a caller who may not read the conversation")
	}
}

func TestExportZipRefusesTooManyFilesBeforeSendingAnything(t *testing.T) {
	var items []map[string]any
	for i := 0; i < 201; i++ {
		items = append(items, attachmentItem(fmt.Sprintf("%s/f%03d.txt", downloadConversation, i), "chat-attachments"))
	}
	f := newZipFixture(t, items...)
	for i := 0; i < 201; i++ {
		f.put(fmt.Sprintf("%s/f%03d.txt", downloadConversation, i), []byte("x"), 1)
	}
	recorder := f.get()
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", recorder.Code)
	}
	if f.objects.gets != 0 || bytes.HasPrefix(recorder.Body.Bytes(), []byte("PK")) {
		t.Fatal("the refusal came after the export had started")
	}
}

func TestExportZipRefusesFilesOverTheSizeBound(t *testing.T) {
	f := newZipFixture(t, attachmentItem(downloadConversation+"/huge.bin", "chat-attachments"))
	f.put(downloadConversation+"/huge.bin", []byte("x"), 300<<20)
	recorder := f.get()
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", recorder.Code)
	}
	if !bytes.Contains(recorder.Body.Bytes(), []byte("MiB")) {
		t.Errorf("the refusal does not say what the bound is: %s", recorder.Body.String())
	}
	if f.objects.gets != 0 {
		t.Fatal("bytes were read for a refused export")
	}
}

func TestExportZipOfAChatWithoutFilesIsTheTranscriptAlone(t *testing.T) {
	f := newZipFixture(t)
	recorder := f.get()
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d", recorder.Code)
	}
	if entries := readZip(t, recorder.Body.Bytes()); len(entries) != 1 || entries["transcript.json"] == nil {
		t.Fatalf("entries %v", entries)
	}
}

// A conversation row with no uuid has no attachment space: nothing is read,
// even for an item whose name starts with "/".
func TestExportZipFailsClosedWithoutAConversationUUID(t *testing.T) {
	f := newZipFixture(t, attachmentItem("/x", "chat-attachments"), attachmentItem("x", "chat-attachments"))
	f.repo.getFn = func(_ context.Context, projectID, _ string) (conversations.Conversation, error) {
		return conversations.Conversation{ID: "7", ProjectID: projectID, Name: "legacy"}, nil
	}
	f.put("/x", []byte("planted"), 7)
	f.put("x", []byte("planted"), 7)
	recorder := f.get()
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d", recorder.Code)
	}
	if entries := readZip(t, recorder.Body.Bytes()); len(entries) != 1 {
		t.Fatalf("zip holds %d entries, want the transcript alone", len(entries))
	}
	if f.objects.gets != 0 {
		t.Fatalf("%d object reads for a conversation with no uuid", f.objects.gets)
	}
}

// The same name in another bucket is not the first item's file.
func TestExportZipDoesNotMergeTheSameNameFromAnotherBucket(t *testing.T) {
	f := newZipFixture(t,
		attachmentItem(downloadConversation+"/a.txt", "chat-attachments"),
		attachmentItem(downloadConversation+"/a.txt", "other-bucket"),
	)
	f.put(downloadConversation+"/a.txt", []byte("mine"), 4)
	recorder := f.get()
	entries := readZip(t, recorder.Body.Bytes())
	if len(entries) != 2 {
		t.Fatalf("entries %v", entries)
	}
	if got := bytes.Count(entries["transcript.json"], []byte(`"included": false`)); got != 1 {
		t.Fatalf("%d files marked not included, want the other bucket's one", got)
	}
}

func TestExportZipRefusesMoreItemsThanItWillInspect(t *testing.T) {
	var items []map[string]any
	for i := 0; i < 1001; i++ {
		items = append(items, attachmentItem(fmt.Sprintf("%s/missing%04d.txt", downloadConversation, i), "chat-attachments"))
	}
	f := newZipFixture(t, items...)
	if recorder := f.get(); recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", recorder.Code)
	}
}
