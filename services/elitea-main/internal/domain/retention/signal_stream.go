package retention

import (
	"fmt"
	"time"
)

// The retention write guard of the security signal reconcile window
// (ADR-0058 section 4 "The reconcile window never bricks a start", story
// E1.9b, issue 2649).
//
// elitea-main's reconcile routine rebuilds a gateway security signal from
// its guardrail verdict or refused request-log row for as long as a message
// can wait in the stream GATEWAY_SECURITY_SIGNALS: the stream's max_age, the
// reconcile window. Those rows must be kept at least that long, so a
// platform policy that would delete them sooner is refused where the change
// is made, with what to change first. The guard never stops a start: a
// policy that was already shorter before an upgrade stays as it is, and
// elitea-main shows it on its posture instead.
//
// The ADR names two classes, the verdict class and the request-log class.
// Verdict rows follow the request log's retention
// (services/elitea-llm-gateway/internal/requestlog/verdicts.go), so there
// is one class, gateway_request_log, and the two checks are this one. A
// separate verdict class must be added to signalStreamClasses.
//
// ValidatePlatform stays a pure check of the row: the window is the
// deployment's (the chart renders it into ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE
// from natsBootstrap.securitySignals.retentionDays) and is passed in.

// SignalStreamName is the gateway's security signal stream whose max_age
// the guard holds the retention to.
const SignalStreamName = "GATEWAY_SECURITY_SIGNALS"

// SignalStreamRetentionValue is the chart value that sets the stream's
// max_age (min(7 days, this value)), the value to change first.
const SignalStreamRetentionValue = "natsBootstrap.securitySignals.retentionDays"

// signalStreamClasses are the classes whose rows the reconcile routine
// reads: one today (see above).
var signalStreamClasses = map[DataClass]bool{ClassGatewayRequestLog: true}

// ErrBelowSignalStreamWindow refuses a maximum shorter than the stream's
// max_age.
var ErrBelowSignalStreamWindow = fmt.Errorf("%w: shorter than the security signal stream's max_age", ErrInvalid)

// SignalStreamWindowCheck answers the WriteCheck that refuses a platform
// policy of class whose maximum is shorter than window (the stream's
// max_age). It checks nothing for another class, for a zero window, or for
// a NULL maximum (keep forever; the class refuses it on its own). A stored
// maximum that was already shorter than the window (a policy saved before
// the upgrade) may be kept or lengthened: only a save that makes it shorter
// still is refused, so an administrator is never stuck on a row the guard
// did not create.
func SignalStreamWindowCheck(class DataClass, window time.Duration) WriteCheck {
	if !signalStreamClasses[class] || window <= 0 {
		return nil
	}
	return func(before, after Bounds) error {
		if before.MaxAgeDays != nil && after.MaxAgeDays != nil && *after.MaxAgeDays >= *before.MaxAgeDays {
			return nil
		}
		return CheckSignalStreamWindow(class, after.MaxAgeDays, window)
	}
}

// CheckSignalStreamWindow refuses maxDays of class when it is shorter than
// window. The message names the stream and the value to change first.
func CheckSignalStreamWindow(class DataClass, maxDays *int, window time.Duration) error {
	if !signalStreamClasses[class] || window <= 0 || maxDays == nil {
		return nil
	}
	if time.Duration(*maxDays)*24*time.Hour >= window {
		return nil
	}
	return fmt.Errorf("%w: max_age_days %d for %s is shorter than the max_age of the security signal stream %s (%s, at least %d days), "+
		"which elitea-main needs these rows for; lower %s first (it sets the stream max_age) and then retry",
		ErrBelowSignalStreamWindow, *maxDays, class, SignalStreamName, FormatWindow(window), WindowDays(window), SignalStreamRetentionValue)
}

// WindowDays is the shortest whole number of days that covers window.
func WindowDays(window time.Duration) int {
	day := 24 * time.Hour
	return int((window + day - 1) / day)
}

// FormatWindow writes a window as days when it is a whole number of them
// ("3 days"), else as a duration ("100h0m0s").
func FormatWindow(window time.Duration) string {
	day := 24 * time.Hour
	if window > 0 && window%day == 0 {
		if n := int(window / day); n != 1 {
			return fmt.Sprintf("%d days", n)
		}
		return "1 day"
	}
	return window.String()
}
