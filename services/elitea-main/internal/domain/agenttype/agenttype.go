// Package agenttype is the one list of the agent types a stored agent may have
// on a WRITE path (#3742).
//
// The worker runs only an agent whose stored agent_type is `openai` (the direct
// agent, which main renames to `agent` for the runtime), `pipeline`, or none.
// Every other value reaches the runtime's "Configuration type is not
// supported" refusal, so a write path that stores one creates an agent that can
// never answer. The Agent & Pipeline Builder, the import and the fork all
// check against this list instead of keeping their own.
//
// Rows that already store another value are untouched; only new writes are
// checked.
package agenttype

import "strings"

const (
	// Agent is the stored spelling of a plain agent.
	Agent = "openai"
	// Pipeline is the stored spelling of a pipeline.
	Pipeline = "pipeline"
)

// Allowed returns the stored values a write may carry, in display order.
func Allowed() []string { return []string{Agent, Pipeline} }

// Valid reports whether value is a stored agent type a write may carry.
func Valid(value string) bool { return value == Agent || value == Pipeline }

// RuntimeAlias is the runtime's name for the plain agent. Clients and files
// send it (the markdown export writes it); every write path stores Agent.
const RuntimeAlias = "agent"

// Normalize maps a value a client sent onto the stored spelling and reports
// whether a write may carry it: `agent` becomes `openai`, `openai` and
// `pipeline` stay, anything else (the empty string included) is not accepted.
func Normalize(value string) (string, bool) {
	if value == RuntimeAlias {
		return Agent, true
	}
	return value, Valid(value)
}

// Message is the refusal text for a value that is not allowed.
func Message(value string) string {
	return "agent_type " + quote(value) + " is not supported; allowed values are " +
		strings.Join(Allowed(), ", ") + " (omit agent_type for a plain agent)"
}

func quote(value string) string { return `"` + value + `"` }
