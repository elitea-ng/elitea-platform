package agentmonitoring

import (
	"fmt"
	"slices"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// Caps are the sampling caps of the platform section agent_monitoring
// (ADR-0040 A1.5). Every field has a hard bound in this file that the section
// cannot exceed. The zero value is invalid on purpose: a cap that is missing or
// unreadable reads nothing (fail closed).
type Caps struct {
	// LookbackDays: only turns newer than this are eligible.
	LookbackDays int
	// MaxTurnsPerAgent: turns judged per agent per run.
	MaxTurnsPerAgent int
	// MaxTurnsPerConversation: one long conversation cannot dominate.
	MaxTurnsPerConversation int
	// MaxUserSharePercent: one user's turns are at most
	// max(1, floor(share x MaxTurnsPerAgent)) of a run.
	MaxUserSharePercent int
	// MinTurns: fewer eligible turns after the caps is "too thin".
	MinTurns int
	// MaxJudgedTurnsPerProjectPerDay is the judge spend ceiling.
	MaxJudgedTurnsPerProjectPerDay int
	// MaxAnalysesPerProjectPerDay bounds the Analyze with AI runs.
	MaxAnalysesPerProjectPerDay int
	// MaxWatchedAgents is the number of agents a project can watch.
	MaxWatchedAgents int
}

// DefaultCaps are the platform defaults of A1.5.
func DefaultCaps() Caps {
	return Caps{
		LookbackDays:                   30,
		MaxTurnsPerAgent:               50,
		MaxTurnsPerConversation:        3,
		MaxUserSharePercent:            25,
		MinTurns:                       3,
		MaxJudgedTurnsPerProjectPerDay: 500,
		MaxAnalysesPerProjectPerDay:    20,
		MaxWatchedAgents:               25,
	}
}

// Validate reports a cap that is outside its hard bound. The error is
// faults.MonitoringCapsInvalid; it names the cap and never a value of a chat.
func (c Caps) Validate() error {
	var bad []string
	within := func(name string, v, lo, hi int) {
		if v < lo || v > hi {
			bad = append(bad, name)
		}
	}
	within("lookback_days", c.LookbackDays, 1, 90)
	within("max_turns_per_agent", c.MaxTurnsPerAgent, 3, 200)
	within("max_turns_per_conversation", c.MaxTurnsPerConversation, 1, 10)
	within("max_user_share_percent", c.MaxUserSharePercent, 10, 50)
	within("min_turns", c.MinTurns, 1, max(c.MaxTurnsPerAgent, 1))
	within("max_judged_turns_per_project_per_day", c.MaxJudgedTurnsPerProjectPerDay, 50, 5000)
	within("max_analyses_per_project_per_day", c.MaxAnalysesPerProjectPerDay, 1, 100)
	within("max_watched_agents", c.MaxWatchedAgents, 1, 25)
	if len(bad) == 0 {
		return nil
	}
	slices.Sort(bad)
	return fmt.Errorf("%w: %v", &Refusal{Code: faults.MonitoringCapsInvalid}, bad)
}

// Tighten returns the caps a project runs under: each project value clamped to
// the platform value, on the side that means fewer reads. A maximum is lowered,
// MinTurns is raised. A project cannot widen a cap. The result is valid when
// the platform caps are valid and the project's own values are inside the hard
// bounds; Read validates it again.
func Tighten(platform, project Caps) Caps {
	return Caps{
		LookbackDays:                   min(platform.LookbackDays, project.LookbackDays),
		MaxTurnsPerAgent:               min(platform.MaxTurnsPerAgent, project.MaxTurnsPerAgent),
		MaxTurnsPerConversation:        min(platform.MaxTurnsPerConversation, project.MaxTurnsPerConversation),
		MaxUserSharePercent:            min(platform.MaxUserSharePercent, project.MaxUserSharePercent),
		MinTurns:                       max(platform.MinTurns, project.MinTurns),
		MaxJudgedTurnsPerProjectPerDay: min(platform.MaxJudgedTurnsPerProjectPerDay, project.MaxJudgedTurnsPerProjectPerDay),
		MaxAnalysesPerProjectPerDay:    min(platform.MaxAnalysesPerProjectPerDay, project.MaxAnalysesPerProjectPerDay),
		MaxWatchedAgents:               min(platform.MaxWatchedAgents, project.MaxWatchedAgents),
	}
}

// UserCap is the most turns of one user in a run: max(1, floor(share x max)).
func (c Caps) UserCap() int {
	return max(1, c.MaxUserSharePercent*c.MaxTurnsPerAgent/100)
}
