package scheduling

import (
	"os"
	"strings"
)

// defaultInstanceID names this replica when nothing better is available. It is
// a constant, so two replicas that both fall back to it share one identity,
// which is acceptable: the occurrence lease is held in the database, and a
// shared name only costs a retry, never a double run.
const defaultInstanceID = "elitea-main"

// InstanceID is a replica name the scheduler accepts: the configured one, else
// the host name, else a constant.
//
// The host name is the preferred default: in a container it is the container id
// and in Kubernetes it is the pod name, so each replica gets a DISTINCT lease
// holder, which is what a cross-replica lease wants. An operator-set value
// still wins, so a deployment that names its scheduler keeps one name for every
// runner.
func InstanceID(configured string) string {
	if identifier := canonicalInstanceID(configured); identifier != "" {
		return identifier
	}
	if hostname, err := os.Hostname(); err == nil {
		if identifier := canonicalInstanceID(hostname); identifier != "" {
			return identifier
		}
	}
	return defaultInstanceID
}

// canonicalInstanceID projects arbitrary text onto the scheduler's
// identifier alphabet, or answers "" when nothing usable survives.
//
// The scheduler accepts `^[a-z0-9][a-z0-9._-]{0,127}$`
// (types.go), so this lower-cases, drops every
// other byte, refuses to open with a separator, and bounds the length. It never
// SUBSTITUTES a character: a name that shares no bytes with the alphabet is
// reported as absent rather than silently turned into something else.
func canonicalInstanceID(raw string) string {
	var builder strings.Builder
	for index := range len(raw) {
		if builder.Len() >= 128 {
			break
		}
		character := raw[index]
		if character >= 'A' && character <= 'Z' {
			character += 'a' - 'A'
		}
		switch {
		case (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9'):
			builder.WriteByte(character)
		case character == '.' || character == '_' || character == '-':
			// Never first: the pattern demands an alphanumeric opener.
			if builder.Len() > 0 {
				builder.WriteByte(character)
			}
		}
	}
	return builder.String()
}
