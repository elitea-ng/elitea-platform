package conversations

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"encoding/json"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The bounds of the chat importer are bounds of work, not only of size: each
// test below fails if its bound is taken away.

func TestImportMessagesDecoderStopsAtTheBoundInsteadOfBuildingTheArray(t *testing.T) {
	// About 15 MiB of empty messages: without the bound the decoder would build five million of them.
	raw := []byte(`{"messages":[` + strings.Repeat("{},", 5_000_000) + `{}]}`)
	if len(raw) > ImportMaxJSONBytes {
		t.Fatalf("the test document is %d bytes, over the document bound", len(raw))
	}
	var file importFile
	err := json.Unmarshal(raw, &file)
	wantRefusal(t, err, "import_too_many_messages")
	if got := len(file.Messages.items); got != ImportMaxMessages {
		t.Fatalf("the decoder read %d messages before it stopped, want %d", got, ImportMaxMessages)
	}
	_, err = ParseImport(raw, importNow)
	wantRefusal(t, err, "import_too_many_messages")
}

func TestImportAttachmentsDecoderStopsAtTheBound(t *testing.T) {
	raw := []byte(`{"role":"user","attachments":[` + strings.Repeat(`{"name":"a"},`, 100_000) + `{}]}`)
	var message importMessage
	err := json.Unmarshal(raw, &message)
	wantRefusal(t, err, "import_too_many_attachments")
	if got := len(message.Attachments.items); got != ImportMaxAttachments {
		t.Fatalf("the decoder read %d attachments before it stopped, want %d", got, ImportMaxAttachments)
	}
	_, err = ParseImport([]byte(`{"messages":[`+string(raw)+`]}`), importNow)
	wantRefusal(t, err, "import_too_many_attachments")
}

func TestImportRefusesARepeatedMessagesOrAttachmentsKey(t *testing.T) {
	one := `{"role":"user","content":"x","created_at":"2026-12-01T10:00:00Z"}`
	_, err := ParseImport([]byte(`{"messages":[`+one+`],"messages":[`+one+`]}`), importNow)
	wantRefusal(t, err, "import_not_a_chat")

	_, err = ParseImport([]byte(`{"messages":[{"role":"user","content":"x","created_at":"2026-12-01T10:00:00Z","attachments":[],"attachments":[]}]}`), importNow)
	wantRefusal(t, err, "import_not_a_chat")
}

func TestImportMessageWithAttachmentsStopsAtTheTextBound(t *testing.T) {
	message := exportedMessage("user", strings.Repeat("a", ImportMaxMessageBytes-10), "2026-12-01T10:00:00Z")
	message["attachments"] = []map[string]any{{"name": "notes.txt"}}
	_, err := ParseImport(importFileJSON(t, message), importNow)
	wantRefusal(t, err, "import_message_too_large")

	message["attachments"] = []map[string]any{}
	if _, err := ParseImport(importFileJSON(t, message), importNow); err != nil {
		t.Fatalf("the same text without files is within the bound: %v", err)
	}
}

func TestImportRefusesAnArchiveWithTwoTranscripts(t *testing.T) {
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for range 2 {
		entry, err := archive.Create("transcript.json")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = entry.Write(importFileJSON(t))
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := ParseImport(buffer.Bytes(), importNow)
	wantRefusal(t, err, "import_not_a_chat")
}

// lyingArchive is an archive whose transcript.json declares `declared` bytes
// and holds `real` bytes of spaces.
func lyingArchive(t *testing.T, declared, real int) []byte {
	t.Helper()
	var packed bytes.Buffer
	compressor, err := flate.NewWriter(&packed, flate.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	chunk := bytes.Repeat([]byte(" "), 1<<20)
	sum := crc32.NewIEEE()
	for written := 0; written < real; written += len(chunk) {
		n := min(len(chunk), real-written)
		_, _ = compressor.Write(chunk[:n])
		_, _ = sum.Write(chunk[:n])
	}
	if err := compressor.Close(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	entry, err := archive.CreateRaw(&zip.FileHeader{
		Name: "transcript.json", Method: zip.Deflate, CRC32: sum.Sum32(),
		CompressedSize64: uint64(packed.Len()), UncompressedSize64: uint64(declared),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = entry.Write(packed.Bytes())
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestImportArchiveEntryLargerThanItDeclaresIsRefused(t *testing.T) {
	// Declares 100 bytes, holds 20 MiB: over the document bound.
	_, err := ParseImport(lyingArchive(t, 100, ImportMaxJSONBytes+(4<<20)), importNow)
	var refusal *importRefusal
	if err == nil || !asRefusal(err, &refusal) || (refusal.code != "import_too_large" && refusal.code != "import_not_a_chat") {
		t.Fatalf("error = %v, want a refusal", err)
	}
}

func asRefusal(err error, target **importRefusal) bool {
	refusal, ok := err.(*importRefusal)
	*target = refusal
	return ok
}

func TestImportArchiveBombStopsAtTheBound(t *testing.T) {
	// 300 MiB of spaces in a few hundred KiB of archive, declared as 100 bytes.
	bomb := lyingArchive(t, 100, 300<<20)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, err := ParseImport(bomb, importNow)
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("a bomb was accepted")
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 100<<20 {
		t.Fatalf("reading the bomb allocated %d MiB, want under 100 MiB: the read is not bounded", allocated>>20)
	}
}

type busyImporter struct{ Repository }

func (busyImporter) ImportConversation(context.Context, string, ImportRequest) (ImportResult, error) {
	return ImportResult{}, nil
}

func TestImportAnswers429WithRetryAfterWhenAllSlotsAreTaken(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	router := chi.NewRouter()
	router.Post("/import/{projectID}", NewHandler(busyImporter{}).WithPool(pool).Import)

	for range ImportMaxConcurrent {
		if !acquireImportSlot() {
			t.Fatal("a free slot was refused")
		}
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/import/00000000-0000-0000-0000-000000000001", strings.NewReader("")))
	if recorder.Code != http.StatusTooManyRequests || recorder.Header().Get("Retry-After") == "" {
		t.Fatalf("status %d, Retry-After %q, want 429 with Retry-After; body=%s", recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	if acquireImportSlot() {
		t.Fatal("a slot was free beyond the bound")
	}

	for range ImportMaxConcurrent {
		releaseImportSlot()
	}
	if !acquireImportSlot() {
		t.Fatal("a released slot was not free")
	}
	releaseImportSlot()
}
