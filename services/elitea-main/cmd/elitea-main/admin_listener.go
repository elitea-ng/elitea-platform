package main

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/health"
)

// The admin listener (ELITEA_ADMIN_ADDR) is a second, small HTTP listener for
// the cluster's probes. /readyz and /startupz on the public port answer only a
// probe inside the container (their body names each dependency, #2955), so the
// chart used to run `elitea-main -healthcheck <path>` as an exec probe, which
// starts the whole binary every few seconds inside the pod's CPU limit. The
// admin listener answers 200 or 503 with a fixed body that names no
// dependency, so the chart can use a plain httpGet instead. It is on no
// Ingress and on no Service.
const (
	adminAddressEnv     = "ELITEA_ADMIN_ADDR"
	defaultAdminAddress = ":8081"
	adminAddressOff     = "off"
)

// The addresses of the listeners this process also opens, read from the
// environment they are configured by, and the runtime listeners' default
// ports (control, output, content and platform: 9443 to 9446).
var otherListenerEnvs = []string{
	"ELITEA_RUNTIME_CONTROL_ADDRESS",
	"ELITEA_RUNTIME_OUTPUT_ADDRESS",
	"ELITEA_RUNTIME_CONTENT_ADDRESS",
	"ELITEA_RUNTIME_PLATFORM_ADDRESS",
	"ELITEA_AUDIT_EXPORT_METRICS_ADDR",
}

const (
	runtimeListenerPortFirst = 9443
	runtimeListenerPortLast  = 9446
)

// configuredAdminAddress returns the admin listener's address, or "" when the
// listener is switched off with the value "off". Unset keeps ":8081". It must
// name a TCP port that differs from the public one.
func configuredAdminAddress(lookup func(string) (string, bool), publicAddress string) (string, error) {
	if lookup == nil {
		return "", errors.New("admin address environment lookup is required")
	}
	address, ok := lookup(adminAddressEnv)
	if !ok || address == "" {
		address = defaultAdminAddress
	}
	if strings.EqualFold(address, adminAddressOff) {
		return "", nil
	}
	if len(address) > 256 || strings.ContainsAny(address, "\r\n\x00") {
		return "", fmt.Errorf("%s is invalid", adminAddressEnv)
	}
	_, portValue, err := net.SplitHostPort(address)
	if err != nil {
		return "", fmt.Errorf("%s must include a numeric TCP port, or be %q", adminAddressEnv, adminAddressOff)
	}
	port, err := strconv.Atoi(portValue)
	if err != nil || port <= 0 || port > 65535 || strconv.Itoa(port) != portValue {
		return "", fmt.Errorf("%s must include a numeric TCP port, or be %q", adminAddressEnv, adminAddressOff)
	}
	if _, publicPort, err := net.SplitHostPort(publicAddress); err == nil && publicPort == portValue {
		return "", fmt.Errorf("%s uses port %s, which is the public port: the admin listener needs its own", adminAddressEnv, portValue)
	}
	// Every other port this process listens on: a clash would stop that
	// listener from binding, or this one.
	for _, other := range otherListenerEnvs {
		value, set := lookup(other)
		if !set || value == "" {
			continue
		}
		if _, otherPort, err := net.SplitHostPort(value); err == nil && otherPort == portValue {
			return "", fmt.Errorf("%s uses port %s, which %s already listens on: the admin listener needs its own", adminAddressEnv, portValue, other)
		}
	}
	if port >= runtimeListenerPortFirst && port <= runtimeListenerPortLast {
		return "", fmt.Errorf("%s uses port %s, which is in the runtime listeners' range %d-%d: the admin listener needs its own", adminAddressEnv, portValue, runtimeListenerPortFirst, runtimeListenerPortLast)
	}
	return address, nil
}

// newAdminServer builds the admin listener's server over the same readiness
// checks as the public /readyz. Its timeouts are short: a probe sends one
// small request.
func newAdminServer(address string, deps health.Deps, gate *health.Gate) *http.Server {
	return &http.Server{
		Addr:              address,
		Handler:           health.AdminHandlerWithGate(deps, gate),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
}
