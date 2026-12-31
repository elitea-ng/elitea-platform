package egress

import (
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
)

// IdlePerHostEnv names the setting for how many idle connections a guarded
// transport keeps per destination host.
const IdlePerHostEnv = "ELITEA_EGRESS_IDLE_PER_HOST"

// DefaultIdlePerHost is the number of idle connections kept per host. The
// standard library keeps 2, so a burst of parallel calls to one host (the
// model catalogue, an MCP server) opened and closed connections faster than it
// reused them.
const DefaultIdlePerHost = 32

// maxIdlePerHost bounds the setting: more than this is a typing error, and the
// kernel's file descriptors are the limit it would meet.
const maxIdlePerHost = 4096

var idlePerHost atomic.Int64

func init() { idlePerHost.Store(DefaultIdlePerHost) }

// IdlePerHostFromEnv reads ELITEA_EGRESS_IDLE_PER_HOST: unset or empty keeps
// the default; anything but a whole number from 1 to 4096 is an error.
func IdlePerHostFromEnv(lookup func(string) (string, bool)) (int, error) {
	if lookup == nil {
		return 0, errors.New("environment lookup is required")
	}
	value, ok := lookup(IdlePerHostEnv)
	if !ok || value == "" {
		return DefaultIdlePerHost, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > maxIdlePerHost || strconv.Itoa(n) != value {
		return 0, fmt.Errorf("%s must be a whole number from 1 to %d, got %q", IdlePerHostEnv, maxIdlePerHost, value)
	}
	return n, nil
}

// SetIdlePerHost sets MaxIdleConnsPerHost for every guarded transport made
// after the call. The composition root calls it once at start; a transport that
// exists keeps the value it was built with.
func SetIdlePerHost(n int) {
	if n >= 1 {
		idlePerHost.Store(int64(n))
	}
}
