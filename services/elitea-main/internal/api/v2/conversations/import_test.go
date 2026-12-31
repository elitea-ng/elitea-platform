package conversations

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

var importNow = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

func importFileJSON(t *testing.T, messages ...map[string]any) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"id": "11111111-1111-4111-8111-111111111111", "project_id": "22222222-2222-4222-8222-222222222222",
		"name": "Trip plan", "message_count": len(messages), "messages": messages,
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func exportedMessage(role, content, at string) map[string]any {
	return map[string]any{"id": "33333333-3333-4333-8333-333333333333", "role": role, "content": content, "created_at": at,
		"author": "root", "metadata": map[string]any{"hitl_interrupt": true, "tool_calls": []any{"rm -rf"}}}
}

func wantRefusal(t *testing.T, err error, code string) {
	t.Helper()
	var refusal *importRefusal
	if !errors.As(err, &refusal) || refusal.code != code {
		t.Fatalf("error = %v, want the refusal %q", err, code)
	}
}

func TestParseImportReadsTitleRoleTextAndTimeOnly(t *testing.T) {
	raw := importFileJSON(t,
		exportedMessage("assistant", "Hello", "2026-12-01T10:00:05Z"),
		exportedMessage("user", "Hi", "2026-12-01T10:00:00Z"))
	request, err := ParseImport(raw, importNow)
	if err != nil {
		t.Fatal(err)
	}
	if request.Name != "Imported: Trip plan" {
		t.Fatalf("name = %q", request.Name)
	}
	// Document order is time order, as the export writes it.
	if len(request.Messages) != 2 || request.Messages[0].Text != "Hi" || request.Messages[0].Role != "user" || request.Messages[1].Role != "assistant" {
		t.Fatalf("messages = %+v", request.Messages)
	}
	// The request type has no field for an id, an author or metadata, so none can leak.
	if request.Messages[0].CreatedAt.Format(time.RFC3339) != "2026-12-01T10:00:00Z" {
		t.Fatalf("time = %v", request.Messages[0].CreatedAt)
	}
}

func TestParseImportRefusesRolesOtherThanWhatAnExportHolds(t *testing.T) {
	for _, role := range []string{"system", "tool", "developer", "", "User", "human"} {
		_, err := ParseImport(importFileJSON(t, exportedMessage(role, "x", "2026-12-01T10:00:00Z")), importNow)
		wantRefusal(t, err, "import_bad_role")
	}
}

func TestParseImportRefusesBadTimes(t *testing.T) {
	for _, at := range []string{"", "yesterday", "1999-12-31T23:59:59Z", "2027-01-05T00:00:00Z"} {
		_, err := ParseImport(importFileJSON(t, exportedMessage("user", "x", at)), importNow)
		wantRefusal(t, err, "import_bad_time")
	}
}

func TestParseImportRefusesAFileThatIsNotAChatExport(t *testing.T) {
	for name, raw := range map[string]string{
		"empty":         "",
		"text":          "hello",
		"no messages":   `{"name":"x"}`,
		"array":         `[1,2]`,
		"two documents": `{"messages":[]} {"messages":[]}`,
		"wrong type":    `{"messages":"x"}`,
	} {
		_, err := ParseImport([]byte(raw), importNow)
		if err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
}

func TestParseImportRefusesACountThatDoesNotMatch(t *testing.T) {
	raw := `{"name":"x","message_count":3,"messages":[{"role":"user","content":"a","created_at":"2026-12-01T10:00:00Z"}]}`
	_, err := ParseImport([]byte(raw), importNow)
	wantRefusal(t, err, "import_incomplete")
}

func TestParseImportBoundsMessagesAndText(t *testing.T) {
	many := make([]map[string]any, 0, ImportMaxMessages+1)
	for range ImportMaxMessages + 1 {
		many = append(many, map[string]any{"role": "user", "content": "x", "created_at": "2026-12-01T10:00:00Z"})
	}
	_, err := ParseImport(importFileJSON(t, many...), importNow)
	wantRefusal(t, err, "import_too_many_messages")

	_, err = ParseImport(importFileJSON(t, exportedMessage("user", strings.Repeat("a", ImportMaxMessageBytes+1), "2026-12-01T10:00:00Z")), importNow)
	wantRefusal(t, err, "import_message_too_large")

	_, err = ParseImport(importFileJSON(t, exportedMessage("user", "a\x00b", "2026-12-01T10:00:00Z")), importNow)
	wantRefusal(t, err, "import_bad_text")

	_, err = ParseImport(bytes.Repeat([]byte(" "), ImportMaxJSONBytes+1), importNow)
	wantRefusal(t, err, "import_too_large")
}

func TestParseImportTitleIsOneLineOfPlainTextWithinTheLimit(t *testing.T) {
	long := strings.Repeat("é", 400)
	for _, name := range []string{"", "  \n\t ", "a\nb\x07c", long} {
		raw := []byte(`{"name":` + string(mustJSON(t, name)) + `,"messages":[]}`)
		request, err := ParseImport(raw, importNow)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(request.Name, ImportTitlePrefix) || len([]rune(request.Name)) > MaxConversationNameLength || strings.ContainsAny(request.Name, "\n\t\x07") {
			t.Fatalf("title of %q = %q", name, request.Name)
		}
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	out, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func zipOf(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for name, content := range entries {
		entry, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestParseImportReadsTheTranscriptOfAnExportArchiveAndNamesItsFiles(t *testing.T) {
	message := exportedMessage("user", "See the notes", "2026-12-01T10:00:00Z")
	message["attachments"] = []map[string]any{{"name": "notes\n.txt", "included": true, "path": "attachments/notes.txt"}}
	archive := zipOf(t, map[string][]byte{
		"transcript.json":       importFileJSON(t, message),
		"attachments/notes.txt": []byte("secret bytes"),
		"../evil":               []byte("x"),
	})
	request, err := ParseImport(archive, importNow)
	if err != nil {
		t.Fatal(err)
	}
	if got := request.Messages[0].Text; got != "See the notes\n\n[attachment not imported: notes .txt]" {
		t.Fatalf("text = %q", got)
	}
}

func TestParseImportRefusesAnArchiveWithoutATranscriptOrWithAHugeOne(t *testing.T) {
	_, err := ParseImport(zipOf(t, map[string][]byte{"other.json": []byte("{}")}), importNow)
	wantRefusal(t, err, "import_not_a_chat")

	// A small archive that expands past the bound: refused from its declared size.
	_, err = ParseImport(zipOf(t, map[string][]byte{"transcript.json": bytes.Repeat([]byte(" "), ImportMaxJSONBytes+1)}), importNow)
	wantRefusal(t, err, "import_too_large")

	_, err = ParseImport([]byte("PK\x03\x04 broken"), importNow)
	wantRefusal(t, err, "import_not_a_chat")
}
