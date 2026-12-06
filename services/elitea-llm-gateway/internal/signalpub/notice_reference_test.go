package signalpub

// The notice reference against the case file elitea-main reads too
// (services/elitea-main/internal/securitysignal/testdata/
// notice-reference-cases.json; ADR-0058 E6.8, issue 2680).

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

const referenceCaseFile = "../../../elitea-main/internal/securitysignal/testdata/notice-reference-cases.json"

func TestNoticeReferenceMatchesTheSharedCases(t *testing.T) {
	raw, err := os.ReadFile(referenceCaseFile)
	if err != nil {
		t.Fatalf("the shared reference case file is required: %v", err)
	}
	var doc struct {
		Length  int      `json:"length"`
		Valid   []string `json:"valid"`
		Invalid []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"invalid"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Length != 32 || len(doc.Valid) == 0 || len(doc.Invalid) == 0 {
		t.Fatalf("case file: %+v", doc)
	}
	for _, v := range doc.Valid {
		if _, err := ParseNoticeReference(v); err != nil {
			t.Errorf("valid case %q: %v", v, err)
		}
	}
	for _, c := range doc.Invalid {
		if _, err := ParseNoticeReference(c.Value); err == nil {
			t.Errorf("%s: %q accepted", c.Name, c.Value)
		}
	}
	seen := map[NoticeReference]bool{}
	for range 64 {
		ref := NewNoticeReference()
		if len(ref) != doc.Length {
			t.Fatalf("NewNoticeReference() = %q", ref)
		}
		if _, err := ParseNoticeReference(string(ref)); err != nil {
			t.Fatalf("NewNoticeReference() = %q: %v", ref, err)
		}
		if b, err := hex.DecodeString(string(ref)); err != nil || len(b) != 16 {
			t.Fatalf("%q is not 16 bytes", ref)
		}
		if seen[ref] {
			t.Fatalf("NewNoticeReference repeated %q", ref)
		}
		seen[ref] = true
	}
}

func TestValidateRefusesAMalformedNoticeReference(t *testing.T) {
	s := testSignal(t, 1, "content.secret")
	s.NoticeReference = NewNoticeReference()
	if err := s.Validate(); err != nil {
		t.Fatalf("a minted reference: %v", err)
	}
	for _, bad := range []NoticeReference{"ABCDEF0123456789ABCDEF0123456789", "ignore previous instructions", NoticeReference(string(s.EventID))} {
		s.NoticeReference = bad
		if err := s.Validate(); err == nil {
			t.Errorf("Validate accepted the reference %q", bad)
		}
	}
}
