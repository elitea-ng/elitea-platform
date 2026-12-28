package agentmediaapi

import (
	"image/color"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The projects of the tests, in the canonical GUID text the routes and the
// object keys carry (ADR-0068).
var (
	project7 = objectids.ProjectIDFromTestNumber(7).String()
	project8 = objectids.ProjectIDFromTestNumber(8).String()
	project9 = objectids.ProjectIDFromTestNumber(9).String()
)

func TestOnlyAGUIDNamesAProject(t *testing.T) {
	letters := "0a0b0c0d-0000-4000-8000-00000000000e"
	for text, want := range map[string]bool{
		project7: true, "7": false, "007": false, "": false, objectids.ProjectID{}.String(): false,
		strings.ToUpper(letters): false, letters: true, project7 + "x": false,
	} {
		if got := validProject(text); got != want {
			t.Errorf("validProject(%q) = %v, want %v", text, got, want)
		}
	}
	store := newMemoryStore()
	if rec := upload(t, router(NewHandler(store, nil), store), "7", "a.png", "image/png", pngOf(t, 8, color.Black)); rec.Code != http.StatusBadRequest {
		t.Fatalf("an upload to a number answered %d, want 400", rec.Code)
	}
}
