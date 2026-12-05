package retention

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCheckSignalStreamWindow(t *testing.T) {
	days := func(n int) *int { return &n }
	const window = 72 * time.Hour
	err := CheckSignalStreamWindow(ClassGatewayRequestLog, days(2), window)
	if !errors.Is(err, ErrBelowSignalStreamWindow) || !errors.Is(err, ErrInvalid) {
		t.Fatalf("2 days under 3: %v, want ErrBelowSignalStreamWindow", err)
	}
	for _, want := range []string{SignalStreamName, SignalStreamRetentionValue, "3 days", "max_age_days 2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q does not name %q", err, want)
		}
	}
	for name, ok := range map[string]error{
		"at the window":     CheckSignalStreamWindow(ClassGatewayRequestLog, days(3), window),
		"above the window":  CheckSignalStreamWindow(ClassGatewayRequestLog, days(30), window),
		"keep forever":      CheckSignalStreamWindow(ClassGatewayRequestLog, nil, window),
		"another class":     CheckSignalStreamWindow(ClassConversation, days(1), window),
		"no window":         CheckSignalStreamWindow(ClassGatewayRequestLog, days(1), 0),
		"the default 7 day": CheckSignalStreamWindow(ClassGatewayRequestLog, days(7), 7*24*time.Hour),
	} {
		if ok != nil {
			t.Errorf("%s: refused: %v", name, ok)
		}
	}
	if SignalStreamWindowCheck(ClassConversation, window) != nil || SignalStreamWindowCheck(ClassGatewayRequestLog, 0) != nil {
		t.Fatal("a check for another class or no window")
	}
	if err := SignalStreamWindowCheck(ClassGatewayRequestLog, window).Run(Bounds{}, Bounds{MaxAgeDays: days(1)}); !errors.Is(err, ErrBelowSignalStreamWindow) {
		t.Fatalf("the write check passed 1 day under 3: %v", err)
	}
	check := SignalStreamWindowCheck(ClassGatewayRequestLog, window)
	// A stored maximum already under the window may be kept or lengthened,
	// not shortened.
	if err := check.Run(Bounds{MaxAgeDays: days(1)}, Bounds{MinAgeDays: 1, MaxAgeDays: days(1)}); err != nil {
		t.Fatalf("keeping a stored 1-day maximum: %v", err)
	}
	if err := check.Run(Bounds{MaxAgeDays: days(1)}, Bounds{MaxAgeDays: days(2)}); err != nil {
		t.Fatalf("lengthening 1 day to 2: %v", err)
	}
	if err := check.Run(Bounds{MaxAgeDays: days(2)}, Bounds{MaxAgeDays: days(1)}); !errors.Is(err, ErrBelowSignalStreamWindow) {
		t.Fatalf("shortening 2 days to 1 under a 3-day window: %v", err)
	}
	if err := check.Run(Bounds{MaxAgeDays: days(92)}, Bounds{MaxAgeDays: days(2)}); !errors.Is(err, ErrBelowSignalStreamWindow) {
		t.Fatalf("shortening 92 days to 2 under a 3-day window: %v", err)
	}
}

func TestWindowDaysAndFormat(t *testing.T) {
	for window, want := range map[time.Duration]struct {
		days int
		text string
	}{
		72 * time.Hour:  {3, "3 days"},
		24 * time.Hour:  {1, "1 day"},
		100 * time.Hour: {5, "100h0m0s"},
		168 * time.Hour: {7, "7 days"},
	} {
		if got := WindowDays(window); got != want.days {
			t.Errorf("WindowDays(%s) = %d, want %d", window, got, want.days)
		}
		if got := FormatWindow(window); got != want.text {
			t.Errorf("FormatWindow(%s) = %q, want %q", window, got, want.text)
		}
	}
}
