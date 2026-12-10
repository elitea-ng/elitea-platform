package entitlements

// The action text of the audit row an access review export writes (issue
// 2549), and its reader for the Access history (issue 3188). The writer
// (internal/infra/db/repos RecordAccessReview) and the reader share this
// file, so the two cannot drift:
//
//	export access review <format>: <set>=<rows> ...; period <from> to <to>
//
// where each end of the period is RFC 3339 in UTC or `open`.

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	accessReviewActionPrefix = "export access review "
	accessReviewPeriodMarker = "; period "
	accessReviewOpenEnd      = "open"
)

// AccessReviewSetCount is one set of an export with its row count.
type AccessReviewSetCount struct {
	Set  string `json:"set"`
	Rows int    `json:"rows"`
}

// AccessReviewSummary is what the audit row of one export says.
type AccessReviewSummary struct {
	Format string
	Sets   []AccessReviewSetCount
	// From and To are the period; nil is an open end.
	From, To *time.Time
}

// AccessReviewAction is the action text of the audit row of one export.
func AccessReviewAction(format string, sets []string, counts map[string]int, period AccessReviewPeriod) string {
	parts := make([]string, 0, len(sets))
	for _, set := range sets {
		parts = append(parts, fmt.Sprintf("%s=%d", set, counts[set]))
	}
	return fmt.Sprintf("%s%s: %s%s%s to %s", accessReviewActionPrefix, format, strings.Join(parts, " "),
		accessReviewPeriodMarker, periodEnd(period.From), periodEnd(period.To))
}

func periodEnd(at time.Time) string {
	if at.IsZero() {
		return accessReviewOpenEnd
	}
	return at.UTC().Format(time.RFC3339)
}

// ParseAccessReviewAction reads an action text AccessReviewAction wrote. A
// text of another shape, or a set this build does not know, is not one.
func ParseAccessReviewAction(action string) (AccessReviewSummary, bool) {
	rest, ok := strings.CutPrefix(action, accessReviewActionPrefix)
	if !ok {
		return AccessReviewSummary{}, false
	}
	format, rest, ok := strings.Cut(rest, ": ")
	if !ok || format == "" {
		return AccessReviewSummary{}, false
	}
	sets, period, ok := strings.Cut(rest, accessReviewPeriodMarker)
	if !ok {
		return AccessReviewSummary{}, false
	}
	summary := AccessReviewSummary{Format: format, Sets: []AccessReviewSetCount{}}
	for _, field := range strings.Fields(sets) {
		set, rows, found := strings.Cut(field, "=")
		count, err := strconv.Atoi(rows)
		if !found || err != nil || count < 0 || !IsAccessReviewSet(set) {
			return AccessReviewSummary{}, false
		}
		summary.Sets = append(summary.Sets, AccessReviewSetCount{Set: set, Rows: count})
	}
	from, to, ok := strings.Cut(period, " to ")
	if !ok {
		return AccessReviewSummary{}, false
	}
	if summary.From, ok = parsePeriodEnd(from); !ok {
		return AccessReviewSummary{}, false
	}
	if summary.To, ok = parsePeriodEnd(to); !ok {
		return AccessReviewSummary{}, false
	}
	return summary, true
}

func parsePeriodEnd(raw string) (*time.Time, bool) {
	if raw == accessReviewOpenEnd {
		return nil, true
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, false
	}
	utc := at.UTC()
	return &utc, true
}
