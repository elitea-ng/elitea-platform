package eliteacore

// The keyset cursor of the Audit Trail span list (ADR-0058 E11.6b, issue
// 2714): its encoding round-trips a 64-bit id and a microsecond timestamp,
// and anything the list did not give out, or a sort it cannot page, is
// refused before any read (a nil pool proves the database is not reached).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAuditCursorRoundTripsA64BitIDAndMicroseconds(t *testing.T) {
	at := time.Date(2026, 12, 9, 10, 11, 12, 123456000, time.UTC)
	for _, c := range []auditCursor{
		{at: at, id: 1<<31 + 5},
		{ascending: true, at: at, id: 1<<62 + 1},
		{at: time.UnixMicro(0).UTC(), id: 1},
	} {
		got, err := decodeAuditCursor(c.encode())
		if err != nil {
			t.Fatalf("decode %+v: %v", c, err)
		}
		if got.id != c.id || !got.at.Equal(c.at) || got.ascending != c.ascending {
			t.Fatalf("round trip %+v gave %+v", c, got)
		}
	}
}

func TestAuditCursorRefusesWhatTheListDidNotGiveOut(t *testing.T) {
	for _, raw := range []string{
		"", "%%%", "bm90LWEtY3Vyc29y", // "not-a-cursor"
		auditCursor{at: time.Now(), id: 1}.encode()[:6],
		strings.Repeat("A", 200),
	} {
		if _, err := decodeAuditCursor(raw); err == nil {
			t.Errorf("%q was accepted", raw)
		}
	}
	if _, err := decodeAuditCursor(auditCursor{at: time.Now(), id: 0}.encode()); err == nil {
		t.Error("an id of 0 was accepted")
	}
}

func TestSpanPagingTiesTheCursorToTheTimeSort(t *testing.T) {
	cursor := auditCursor{at: time.Now(), id: 9}.encode()
	for _, sort := range []string{"", "timestamp", "no_such_column"} {
		if _, err := parseSpanPaging(cursor, "", sort, "desc"); err != nil {
			t.Errorf("sort %q: %v", sort, err)
		}
	}
	for _, sort := range []string{"action", "user_email", "duration_ms"} {
		if _, err := parseSpanPaging(cursor, "", sort, "desc"); err == nil {
			t.Errorf("sort %q accepted a cursor", sort)
		}
	}
	if _, err := parseSpanPaging(cursor, "", "timestamp", "asc"); err == nil {
		t.Error("a descending cursor was accepted for an ascending read")
	}
	paging, _ := parseSpanPaging("", "false", "", "")
	if paging.includeTotal {
		t.Error("include_total=false still counts")
	}
	if paging, _ := parseSpanPaging("", "", "", ""); !paging.includeTotal {
		t.Error("the default does not count")
	}
}

func TestNextSpanCursorOnlyWhenARowFollowsATimeSortedPage(t *testing.T) {
	at := time.Now()
	full := []auditSpan{{ID: 3, Timestamp: &at}, {ID: 2, Timestamp: &at}}
	if nextSpanCursor(full, true, "", "desc") == nil {
		t.Fatal("a page with rows after it has no cursor")
	}
	// A full page that ends on the last row: no cursor, no empty next page.
	if nextSpanCursor(full, false, "", "desc") != nil {
		t.Fatal("the last page has a cursor")
	}
	if nextSpanCursor(full, true, "action", "desc") != nil {
		t.Fatal("an offset-paged sort has a cursor")
	}
	got, err := decodeAuditCursor(*nextSpanCursor(full, true, "timestamp", "asc"))
	if err != nil || got.id != 2 || !got.ascending {
		t.Fatalf("cursor %+v %v, want after id 2 ascending", got, err)
	}
	if total, capped := cappedTotal(auditTotalCap + 1); total != auditTotalCap || !capped {
		t.Fatalf("capped total %d %v", total, capped)
	}
	if total, capped := cappedTotal(auditTotalCap); total != auditTotalCap || capped {
		t.Fatalf("exact total at the cap %d %v", total, capped)
	}
}

// A refused cursor answers 400 audit.cursor_invalid before any read.
func TestAuditTrailRefusesABadCursorBeforeReading(t *testing.T) {
	handler := NewHandler(nil)
	recorder := httptest.NewRecorder()
	handler.AuditTrail(recorder, httptest.NewRequest(http.MethodGet, "/elitea_core/audit/administration?cursor=bm90LWEtY3Vyc29y", nil))
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "audit.cursor_invalid") {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}
}
