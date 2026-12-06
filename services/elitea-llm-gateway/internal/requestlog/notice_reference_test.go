package requestlog

// The support reference of a request's refusal (ADR-0058 E6.8, issue 2680):
// minted once per refusal key where the refusal is decided, read back by
// the deferred signal publish without minting.

import (
	"strconv"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

func TestNoticeReferenceIsMintedOncePerRefusal(t *testing.T) {
	e := &Enrichment{eventID: uuid.New()}
	if got := e.NoticeReferenceOf("guardrail:a"); got != "" {
		t.Fatalf("a reference before any refusal: %q", got)
	}
	first := e.NoticeReference("guardrail:a")
	if _, err := signalpub.ParseNoticeReference(string(first)); err != nil {
		t.Fatalf("minted %q: %v", first, err)
	}
	if again := e.NoticeReference("guardrail:a"); again != first {
		t.Fatalf("the same refusal gave %q then %q", first, again)
	}
	if got := e.NoticeReferenceOf("guardrail:a"); got != first {
		t.Fatalf("NoticeReferenceOf = %q, want %q", got, first)
	}
	// Another verdict of the request was not the refusal: no reference.
	if got := e.NoticeReferenceOf("guardrail:b"); got != "" {
		t.Fatalf("another key read %q", got)
	}
	// A later refusal of a long-lived request (a realtime episode) gets its
	// own reference.
	next := e.NoticeReference("resource:2")
	if next == first || next == "" {
		t.Fatalf("a second refusal reused %q", next)
	}
	// The earlier refusal keeps its reference: its signal is published
	// after the later refusal (review of PR 3277).
	if got := e.NoticeReferenceOf("guardrail:a"); got != first {
		t.Fatalf("the earlier refusal's key reads %q, want %q", got, first)
	}
	if got := e.NoticeReferenceOf("resource:2"); got != next {
		t.Fatalf("the later refusal's key reads %q, want %q", got, next)
	}
}

func TestNoticeReferencesAreBoundedOldestFirst(t *testing.T) {
	e := &Enrichment{eventID: uuid.New()}
	first := e.NoticeReference("resource:0")
	for i := 1; i <= maxNoticeReferences; i++ {
		e.NoticeReference("resource:" + strconv.Itoa(i))
	}
	if len(e.notices) != maxNoticeReferences {
		t.Fatalf("%d references held, want %d", len(e.notices), maxNoticeReferences)
	}
	if got := e.NoticeReferenceOf("resource:0"); got != "" {
		t.Fatalf("the oldest reference %q is still held", first)
	}
	if got := e.NoticeReferenceOf("resource:1"); got == "" {
		t.Fatal("the second oldest was dropped")
	}
}

func TestNoticeReferenceIsNilSafeAndRaceFree(t *testing.T) {
	var nilHandle *Enrichment
	if nilHandle.NoticeReference("guardrail:a") != "" || nilHandle.NoticeReferenceOf("guardrail:a") != "" {
		t.Fatal("a nil handle minted a reference")
	}
	e := &Enrichment{eventID: uuid.New()}
	if e.NoticeReference("") != "" {
		t.Fatal("an empty key minted a reference")
	}
	var wg sync.WaitGroup
	refs := make([]signalpub.NoticeReference, 8)
	for i := range refs {
		wg.Go(func() { refs[i] = e.NoticeReference("guardrail:a") })
	}
	wg.Wait()
	for _, r := range refs {
		if r != refs[0] {
			t.Fatalf("concurrent callers saw %q and %q", refs[0], r)
		}
	}
}
