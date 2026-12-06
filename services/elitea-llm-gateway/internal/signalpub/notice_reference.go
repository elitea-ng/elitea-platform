package signalpub

// notice_reference.go: the support reference of a refusal a person sees
// (ADR-0058 decision 10, story E6.8, issue 2680). A copy of elitea-main's
// securitysignal.NewReference (reference.go), which this module cannot
// import; the case file
// services/elitea-main/internal/securitysignal/testdata/notice-reference-cases.json
// pins the format in both modules.
//
// The reference is 16 bytes from crypto/rand written as 32 lower-case hex
// characters. It is never derived from the event id or the run id: an event
// id is time ordered, so a value computed from it could be guessed in bulk.
// It is minted when the refusal is decided (requestlog.Enrichment holds it
// for the request), carried on the signal as notice_reference, and stored by
// elitea-main only in security_signal_references.

import (
	"crypto/rand"
	"encoding/hex"
	"regexp"
)

// NoticeReference is a refusal's support reference: 32 lower-case hex
// characters.
type NoticeReference string

var noticeReferencePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// NewNoticeReference mints a reference: 16 bytes from crypto/rand.
// crypto/rand.Read never fails (Go 1.24): a broken system source stops the
// process rather than return weak bytes.
func NewNoticeReference() NoticeReference {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return NoticeReference(hex.EncodeToString(b[:]))
}

// ParseNoticeReference checks a reference.
func ParseNoticeReference(s string) (NoticeReference, error) {
	if !noticeReferencePattern.MatchString(s) {
		return "", invalid("notice_reference")
	}
	return NoticeReference(s), nil
}
