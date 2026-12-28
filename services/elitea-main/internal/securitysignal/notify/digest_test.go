package notify

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/mailer"
)

func TestAnUnsetDigestHourIsTheDefaultNotMidnight(t *testing.T) {
	if strconv.Itoa(DefaultDigestHourUTC) != digestHourDefault || (Route{}).DigestHour() != DefaultDigestHourUTC {
		t.Fatalf("an unset digest hour is not %d", DefaultDigestHourUTC)
	}
	midnight := 0
	if (Route{DigestHourUTC: &midnight}).DigestHour() != 0 {
		t.Fatal("an explicit midnight was not kept")
	}
	bad := 24
	route := Route{
		Name: "digest", MinSeverity: "high", MinConfidence: "medium", Channels: []Channel{ChannelEmailDigest},
		RateCapPerHour: 1, Recipients: Recipients{Kind: RecipientUsers, UserIDs: []objectids.UserID{objectids.UserIDFromTestNumber(1)}}, DigestHourUTC: &bad,
	}
	if err := route.Validate(); err == nil || !strings.Contains(err.Error(), "digest_hour_utc") {
		t.Fatalf("hour 24 = %v, want refused", err)
	}
}

func TestNextDigestAtIsTheFirstDigestHourAfterNow(t *testing.T) {
	day := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, time.UTC) }
	for _, tc := range []struct {
		now  time.Time
		hour int
		want time.Time
	}{
		{day(7, 6, 30), 8, day(7, 8, 0)},
		{day(7, 8, 0), 8, day(8, 8, 0)},
		{day(7, 8, 1), 8, day(8, 8, 0)},
		{day(7, 23, 59), 0, day(8, 0, 0)},
		{time.Date(2026, 12, 7, 7, 30, 0, 0, time.FixedZone("CET", 3600)), 8, day(7, 8, 0)},
	} {
		if got := NextDigestAt(tc.now, tc.hour); !got.Equal(tc.want) {
			t.Fatalf("NextDigestAt(%v, %d) = %v, want %v", tc.now, tc.hour, got, tc.want)
		}
	}
}

func TestADigestCountsBySeverityAndTypeAndBoundsTheTypes(t *testing.T) {
	var items []digestItem
	for i := range mailer.MaxDigestTypes + 3 {
		items = append(items, digestItem{Type: "content.t" + string(rune('a'+i%26)) + string(rune('a'+i/26)), Severity: "high"})
	}
	items = append(items, digestItem{Type: "content.taa", Severity: "critical"}, digestItem{Severity: "info"})
	p := digestOf(items, true)
	d := p.digest()
	if d.Total != len(items) || len(d.ByType) != mailer.MaxDigestTypes || !d.ConsoleLink {
		t.Fatalf("digest %+v", d)
	}
	if d.ByType[0].Name != "content.taa" || d.ByType[0].Count != 2 {
		t.Fatalf("the most frequent type is not first: %+v", d.ByType[0])
	}
	if d.OtherTypes != 4 {
		t.Fatalf("other types %d, want the 3 types past the bound and the untyped delivery", d.OtherTypes)
	}
	if len(d.BySeverity) != 3 || d.BySeverity[0].Name != "critical" || d.BySeverity[2].Name != "info" {
		t.Fatalf("severities %+v, want the most severe first", d.BySeverity)
	}
	types := d.OtherTypes
	for _, c := range d.ByType {
		types += c.Count
	}
	if types != d.Total {
		t.Fatalf("type counts %d do not add up to %d", types, d.Total)
	}
}
