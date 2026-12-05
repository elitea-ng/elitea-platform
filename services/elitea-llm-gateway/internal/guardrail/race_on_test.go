//go:build race

package guardrail

// raceEnabled: the race detector slows pure-Go regexp matching about
// twentyfold, so timing bounds that model production are only logged.
const raceEnabled = true
