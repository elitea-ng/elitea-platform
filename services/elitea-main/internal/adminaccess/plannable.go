package adminaccess

import (
	"sync"
)

// The entries a plan tool may plan, as the tools' own declarations name them.
// The administration MCP package registers them from its declarations when it
// loads (RegisterPlannable); nothing else lists them. The assistant's gate
// admits a mutating plan step only for one of these, so the gate steps of the
// verbs on plans (apply, confirm, discard, approve), which no declaration names,
// are refused by the gate itself and not only by the tool list.
var (
	plannableMu sync.RWMutex
	plannable   = map[string]bool{}
)

func plannableKey(method, pattern string) string { return method + " " + pattern }

// RegisterPlannable records the entries a declared plan tool may plan.
func RegisterPlannable(entries ...Action) {
	plannableMu.Lock()
	defer plannableMu.Unlock()
	for _, entry := range entries {
		plannable[plannableKey(entry.Method, entry.Pattern)] = true
	}
}

// Plannable reports whether a declared plan tool may plan the entry. Nothing
// registered: nothing is plannable, the closed failure.
func Plannable(entry Action) bool {
	plannableMu.RLock()
	defer plannableMu.RUnlock()
	return plannable[plannableKey(entry.Method, entry.Pattern)]
}
