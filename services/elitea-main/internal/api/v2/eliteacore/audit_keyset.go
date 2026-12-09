package eliteacore

// Keyset paging and the capped total of the Audit Trail span list (ADR-0058
// third round, data model finding F7; story E11.6b, issue 2714).
//
// The span list sorted by time pages by keyset on (timestamp, id): the
// response's `next_cursor` holds the last row's timestamp and id, and the
// next request reads the rows strictly after it in the sort. `id` breaks
// ties, so the order is total: a row inserted between two requests sorts
// before the cursor (it is newer) on a newest-first walk, and is neither
// repeated nor makes another row skip, unlike LIMIT/OFFSET, whose pages
// move by one for each row inserted ahead of them. Each page is an index
// range read (ix_audit_events_timestamp, the composite indexes of shared
// 0345) instead of reading and discarding every row before the offset.
//
// A sort by any other column keeps offset paging, and a cursor sent with
// one is refused (audit.cursor_invalid): the cursor holds a timestamp and an
// id, which do not place a row in another order.
//
// `total` counts at most auditTotalCap rows: a filter that matches more
// answers `total` auditTotalCap with `total_capped` true ("more than 10
// 000"), so the count costs at most that many index entries, not a scan of
// the whole window. `include_total=false` skips the count; `total` is then
// absent, for a caller that already holds it from the first page.

import (
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
)

// auditTotalCap bounds the count of the span list.
const auditTotalCap = 10_000

// auditCursorVersion starts every cursor, so a later form can be told apart.
const auditCursorVersion = "k1"

// auditCursor is a position in the time-sorted span list: the row the next
// page starts after, and the direction it was read in.
type auditCursor struct {
	ascending bool
	at        time.Time
	id        int64
}

var errAuditCursor = errors.New("audit cursor is invalid")

// encode is the opaque cursor: base64url of "k1:<a|d>:<unix microseconds>:<id>".
// PostgreSQL keeps microseconds, so the timestamp round-trips exactly.
func (c auditCursor) encode() string {
	direction := "d"
	if c.ascending {
		direction = "a"
	}
	raw := auditCursorVersion + ":" + direction + ":" + strconv.FormatInt(c.at.UnixMicro(), 10) + ":" + strconv.FormatInt(c.id, 10)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// decodeAuditCursor reads a cursor encode wrote. Anything else is
// errAuditCursor; the value is never echoed.
func decodeAuditCursor(raw string) (auditCursor, error) {
	if raw == "" || len(raw) > 128 {
		return auditCursor{}, errAuditCursor
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return auditCursor{}, errAuditCursor
	}
	parts := strings.Split(string(decoded), ":")
	if len(parts) != 4 || parts[0] != auditCursorVersion || (parts[1] != "a" && parts[1] != "d") {
		return auditCursor{}, errAuditCursor
	}
	micros, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return auditCursor{}, errAuditCursor
	}
	id, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || id <= 0 {
		return auditCursor{}, errAuditCursor
	}
	return auditCursor{ascending: parts[1] == "a", at: time.UnixMicro(micros).UTC(), id: id}, nil
}

// keysetSort reports whether a span listing sorts by time, the only order a
// cursor pages: sort_by timestamp, or empty or unknown (which sort by
// timestamp).
func keysetSort(sortBy string) bool {
	if sortBy == "timestamp" || sortBy == "" {
		return true
	}
	_, known := sortableSpanColumns[sortBy]
	return !known && sortBy != "user_email"
}

// ascendingOrder is the sort direction orderBy applies.
func ascendingOrder(sortOrder string) bool {
	return strings.EqualFold(sortOrder, "asc")
}

// keysetCondition is the predicate of the rows after the cursor in its
// order, over the alias `e`.
func (c auditCursor) condition(args *argList) string {
	comparison := "<"
	if c.ascending {
		comparison = ">"
	}
	return "(e.timestamp, e.id) " + comparison + " (" + args.add(c.at) + "::timestamptz, " + args.add(c.id) + "::bigint)"
}

// spanPaging is how one span list request pages: by offset, or after a
// cursor; and whether it counts.
type spanPaging struct {
	cursor       *auditCursor
	includeTotal bool
}

// parseSpanPaging reads `cursor` and `include_total`. A cursor that does not
// decode, or that is sent with a sort it cannot page (another column, or the
// other direction), is errAuditCursor.
func parseSpanPaging(cursor, includeTotal, sortBy, sortOrder string) (spanPaging, error) {
	paging := spanPaging{includeTotal: !strings.EqualFold(strings.TrimSpace(includeTotal), "false")}
	if cursor == "" {
		return paging, nil
	}
	decoded, err := decodeAuditCursor(cursor)
	if err != nil {
		return paging, err
	}
	if !keysetSort(sortBy) || decoded.ascending != ascendingOrder(sortOrder) {
		return paging, errAuditCursor
	}
	paging.cursor = &decoded
	return paging, nil
}

// nextSpanCursor is the cursor after the last row of a page of a
// time-sorted listing when more rows follow it (the read asked for one row
// more than the page, so a page that ends exactly on the last row has no
// cursor and no empty page after it); nil when the sort is another column or
// nothing follows.
func nextSpanCursor(spans []auditSpan, more bool, sortBy, sortOrder string) *string {
	if !keysetSort(sortBy) || len(spans) == 0 || !more {
		return nil
	}
	last := spans[len(spans)-1]
	if last.Timestamp == nil {
		return nil
	}
	next := auditCursor{ascending: ascendingOrder(sortOrder), at: *last.Timestamp, id: last.ID}.encode()
	return &next
}

// cappedTotal is the count a capped count query read (at most cap+1) as the
// response states it.
func cappedTotal(counted int64) (total int64, capped bool) {
	if counted > auditTotalCap {
		return auditTotalCap, true
	}
	return counted, false
}
