package agentmonitoring

import (
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"time"
)

// Modes of a watched agent (ADR-0040 A1.6). The platform default is Live.
const (
	ModeLive    = "live"
	ModeHistory = "history"
	ModeHybrid  = "hybrid"
)

// ValidMode reports whether mode is one of the three.
func ValidMode(mode string) bool {
	return mode == ModeLive || mode == ModeHistory || mode == ModeHybrid
}

// Statuses of a watched agent in the list (A1.6).
const (
	StatusPassed       = "passed"
	StatusWarning      = "warning"
	StatusFailed       = "failed"
	StatusNotEvaluated = "not_evaluated"
)

// NotEvaluated reasons: a closed list (A1.6).
const (
	ReasonConsentMissing  = "consent_missing"
	ReasonPlatformOff     = "platform_disabled"
	ReasonHistoryTooThin  = "history_too_thin"
	ReasonDailyCap        = "daily_cap"
	ReasonNoLiveSource    = "no_live_source"
	ReasonActorLostAccess = "actor_lost_access"
	ReasonNeverRun        = "never_run"
)

// ValidReason reports whether reason is on the closed list.
func ValidReason(reason string) bool {
	switch reason {
	case ReasonConsentMissing, ReasonPlatformOff, ReasonHistoryTooThin, ReasonDailyCap,
		ReasonNoLiveSource, ReasonActorLostAccess, ReasonNeverRun:
		return true
	}
	return false
}

// Errors of the watch list. The handler maps them to the registered codes.
var (
	// ErrCapReached: the project already watches the most agents it may.
	ErrCapReached = errors.New("agent monitoring: the project watches the most agents it may")
	// ErrAgentNotFound: the agent is not an agent of the project.
	ErrAgentNotFound = errors.New("agent monitoring: the agent is not an agent of this project")
	// ErrDisabledByPlatform: the consent cannot be granted while the platform
	// switch is off.
	ErrDisabledByPlatform = errors.New("agent monitoring: the platform setting is off")
)

// Watched is one row of the watch list with what the list shows of it.
type Watched struct {
	ApplicationID objectids.ApplicationID
	Name          string
	Mode          string
	AddedAt       time.Time
	UpdatedAt     time.Time
	// NotEvaluatedReason is the reason the last attempt made no run, or "".
	NotEvaluatedReason string
}

// RunSummary is one finished or ended monitoring run, as the list needs it. It
// holds figures and codes only: no text of a chat, no rationale.
type RunSummary struct {
	ID         objectids.ObjectID
	Mode       string
	Trigger    string
	Status     string // running, finished, errored, cancelled
	Outcome    string // passed, warning, failed, or ""
	Headline   *float64
	Judged     int
	Sampled    int
	Fallback   string
	Reason     string
	ErrorCode  string
	FinishedAt *time.Time
	CreatedAt  time.Time
}

// TrendPoint is one point of the score trend of an agent.
type TrendPoint struct {
	RunID      objectids.ObjectID
	Mode       string
	Score      float64
	FinishedAt time.Time
}

// Row is a watched agent as the Monitoring list shows it.
type Row struct {
	Watched
	Status   string
	Reason   string
	Score    *float64
	Trend    []TrendPoint
	LastRun  *RunSummary
	Fallback string
}

// TrendLength is how many finished runs the trend holds.
const TrendLength = 10

// Derive builds the list row of a watched agent from its recent runs, newest
// first. The status is the outcome of the newest FINISHED run that has one: the
// list never computes pass or fail, the run that finished wrote it (A1.6). An
// agent with no such run, or one whose last attempt recorded a reason, is Not
// Evaluated with that reason, "never_run" when it has none. The figures of the
// last finished run stay visible next to the reason.
func Derive(watched Watched, runs []RunSummary) Row {
	row := Row{Watched: watched, Status: StatusNotEvaluated}
	var scored *RunSummary
	for i := range runs {
		run := runs[i]
		if i == 0 {
			last := run
			row.LastRun = &last
		}
		if run.Status == "finished" && run.Headline != nil && run.FinishedAt != nil && len(row.Trend) < TrendLength {
			row.Trend = append(row.Trend, TrendPoint{RunID: run.ID, Mode: run.Mode, Score: *run.Headline, FinishedAt: *run.FinishedAt})
		}
		if scored == nil && run.Status == "finished" && run.Outcome != "" {
			pick := run
			scored = &pick
		}
	}
	// The trend reads oldest first.
	for i, j := 0, len(row.Trend)-1; i < j; i, j = i+1, j-1 {
		row.Trend[i], row.Trend[j] = row.Trend[j], row.Trend[i]
	}
	if scored != nil {
		row.Score = scored.Headline
		row.Fallback = scored.Fallback
		row.Reason = scored.Reason
		if watched.NotEvaluatedReason == "" {
			row.Status = scored.Outcome
		}
	}
	if row.Status == StatusNotEvaluated {
		row.Reason = watched.NotEvaluatedReason
		if row.Reason == "" {
			row.Reason = ReasonNeverRun
		}
	}
	return row
}
