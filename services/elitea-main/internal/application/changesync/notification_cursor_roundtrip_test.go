package changesync

import (
	"testing"
	"time"
)

// A cursor of a stream that does not order by chat GUID must decode again
// after Advance gave it the ceiling position, whose chat bytes are 0xff.
func TestANotificationCursorAtTheCeilingDecodesAgain(t *testing.T) {
	bound := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	rows, _ := Advance(Position{}, nil, false, bound)
	tombs, _ := Advance(Position{}, nil, false, bound)
	raw := Encode(Cursor{Stream: StreamNotifications, Scope: "42", Rows: rows, Tombs: tombs})
	if _, err := Decode(raw, StreamNotifications, "42"); err != nil {
		t.Fatalf("Decode(%q) = %v", raw, err)
	}
}
