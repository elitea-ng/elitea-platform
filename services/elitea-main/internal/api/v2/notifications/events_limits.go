package notifications

import (
	"fmt"
	"strconv"
)

// The notification stream caps (#4859). Each open notification stream holds a
// connection and a goroutine of one elitea-main pod, so the caps are per pod:
// a cluster admits MaxStreams times its replicas. Until now they were written
// into the source as 64 and 4.
const (
	// EnvMaxStreams is the most notification streams one pod keeps open.
	EnvMaxStreams = "ELITEA_NOTIFICATION_SSE_MAX_STREAMS"
	// EnvMaxPerUser is the most one person may hold open on one pod: a few
	// browser tabs, not a script.
	EnvMaxPerUser = "ELITEA_NOTIFICATION_SSE_MAX_PER_USER"

	DefaultMaxStreams = 64
	DefaultMaxPerUser = 4
)

// StreamLimits are the notification stream caps of one pod.
type StreamLimits struct {
	MaxStreams int
	MaxPerUser int
}

// DefaultStreamLimits are the caps that were fixed in the source.
func DefaultStreamLimits() StreamLimits {
	return StreamLimits{MaxStreams: DefaultMaxStreams, MaxPerUser: DefaultMaxPerUser}
}

// StreamLimitsFromEnv reads the two caps. Unset or empty keeps the default.
// A value that is not a canonical positive whole number, or a per-person cap
// above the per-pod cap, is an error that names the setting.
func StreamLimitsFromEnv(lookup func(string) (string, bool)) (StreamLimits, error) {
	if lookup == nil {
		return StreamLimits{}, fmt.Errorf("notification stream limits require an environment lookup")
	}
	limits := DefaultStreamLimits()
	var err error
	if limits.MaxStreams, err = optionalLimit(lookup, EnvMaxStreams, limits.MaxStreams); err != nil {
		return StreamLimits{}, err
	}
	if limits.MaxPerUser, err = optionalLimit(lookup, EnvMaxPerUser, limits.MaxPerUser); err != nil {
		return StreamLimits{}, err
	}
	if limits.MaxPerUser > limits.MaxStreams {
		return StreamLimits{}, fmt.Errorf("%s (%d) must not exceed %s (%d)",
			EnvMaxPerUser, limits.MaxPerUser, EnvMaxStreams, limits.MaxStreams)
	}
	return limits, nil
}

func optionalLimit(lookup func(string) (string, bool), name string, fallback int) (int, error) {
	raw, _ := lookup(name)
	if raw == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || parsed <= 0 || strconv.FormatInt(parsed, 10) != raw {
		return 0, fmt.Errorf("%s must be a canonical positive integer, got %q", name, raw)
	}
	return int(parsed), nil
}

// RouteOption changes how NewCurrentNotificationEventsRoute is composed.
type RouteOption func(*routeOptions)

type routeOptions struct{ limits StreamLimits }

// WithStreamLimits sets the stream caps; without it the defaults apply.
func WithStreamLimits(limits StreamLimits) RouteOption {
	return func(o *routeOptions) { o.limits = limits }
}
