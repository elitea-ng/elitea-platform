package rules

// The response bindings of a rule (ADR-0058 decision 5, stories E5.14a
// #2416 and E5.14b #2676): the `responses` column of
// elitea_runtime.security_signal_rules (shared 0348), empty until an
// administrator binds one. Every response but the notification is off by
// default, and a notify-only rule (Rule.NotifyOnly) takes none.
//
// A binding is a kind and two optional bounds:
//
//	{"throttle_user":    {"duration_seconds": 3600, "requests_per_min": 5},
//	 "require_approval": {"duration_seconds": 3600}}
//
// A missing bound takes the default; a bound outside its limits is refused
// by the rules API and, on a row written by hand, clamped by the engine
// (package response), never applied as written.

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"
)

// The response kinds.
const (
	ResponseThrottleUser    = "throttle_user"
	ResponseRequireApproval = "require_approval"
)

// ResponseKinds are every kind a rule may bind, in a fixed order.
var ResponseKinds = []string{ResponseThrottleUser, ResponseRequireApproval}

// The bounds of a response (the platform maximum and the defaults of the
// issue: one hour, five requests a minute).
const (
	DefaultResponseDuration = time.Hour
	MinResponseDuration     = time.Minute
	MaxResponseDuration     = 24 * time.Hour
	DefaultThrottleRPM      = 5
	MinThrottleRPM          = 1
	MaxThrottleRPM          = 60
)

// ErrResponseBinding refuses a binding outside its bounds, of an unknown
// kind, or on a notify-only rule.
var ErrResponseBinding = errors.New("security signal rule response binding is invalid")

// ResponseBinding is one bound response.
type ResponseBinding struct {
	// DurationSeconds is how long a response lasts; nil is the default.
	DurationSeconds *int64 `json:"duration_seconds,omitempty"`
	// RequestsPerMin is the throttle's ceiling (throttle_user only); nil is
	// the default.
	RequestsPerMin *int64 `json:"requests_per_min,omitempty"`
}

// Duration answers the binding's duration, clamped to the bounds.
func (b ResponseBinding) Duration() time.Duration {
	if b.DurationSeconds == nil {
		return DefaultResponseDuration
	}
	return min(max(time.Duration(*b.DurationSeconds)*time.Second, MinResponseDuration), MaxResponseDuration)
}

// RPM answers the throttle's ceiling, clamped to the bounds.
func (b ResponseBinding) RPM() int64 {
	if b.RequestsPerMin == nil {
		return DefaultThrottleRPM
	}
	return min(max(*b.RequestsPerMin, MinThrottleRPM), MaxThrottleRPM)
}

// Responses are a rule's bindings by kind.
type Responses map[string]ResponseBinding

// Kinds answers the bound kinds in ResponseKinds order.
func (r Responses) Kinds() []string {
	out := make([]string, 0, len(r))
	for _, k := range ResponseKinds {
		if _, ok := r[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

// CheckResponses refuses bindings of an unknown kind, outside the bounds,
// or on a notify-only rule.
func CheckResponses(rule Rule, r Responses) error {
	if len(r) == 0 {
		return nil
	}
	if rule.NotifyOnly {
		return fmt.Errorf("%w: %s is notify only and starts no response", ErrResponseBinding, rule.ID)
	}
	keys := make([]string, 0, len(r))
	for k := range r {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b := r[k]
		if !slices.Contains(ResponseKinds, k) {
			return fmt.Errorf("%w: unknown kind %q", ErrResponseBinding, k)
		}
		if d := b.DurationSeconds; d != nil &&
			(*d < int64(MinResponseDuration/time.Second) || *d > int64(MaxResponseDuration/time.Second)) {
			return fmt.Errorf("%w: duration_seconds must be from %d to %d", ErrResponseBinding,
				int64(MinResponseDuration/time.Second), int64(MaxResponseDuration/time.Second))
		}
		if b.RequestsPerMin != nil {
			if k != ResponseThrottleUser {
				return fmt.Errorf("%w: requests_per_min applies to throttle_user only", ErrResponseBinding)
			}
			if *b.RequestsPerMin < MinThrottleRPM || *b.RequestsPerMin > MaxThrottleRPM {
				return fmt.Errorf("%w: requests_per_min must be from %d to %d", ErrResponseBinding, MinThrottleRPM, MaxThrottleRPM)
			}
		}
	}
	return nil
}

// DecodeResponses reads the stored column. A value that does not decode, or
// an unknown kind, is dropped: a hand-written row never starts a response
// it does not name.
func DecodeResponses(raw []byte) Responses {
	if len(raw) == 0 {
		return nil
	}
	var stored map[string]ResponseBinding
	if json.Unmarshal(raw, &stored) != nil {
		return nil
	}
	out := Responses{}
	for k, b := range stored {
		if slices.Contains(ResponseKinds, k) {
			out[k] = b
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func encodeResponses(r Responses) (string, error) {
	if r == nil {
		r = Responses{}
	}
	b, err := json.Marshal(r)
	return string(b), err
}
