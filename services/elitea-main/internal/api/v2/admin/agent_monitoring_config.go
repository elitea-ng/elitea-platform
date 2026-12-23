package admin

// The agent_monitoring Configuration section (ADR-0040 Amendment 1, A1.2 and
// A1.5; issue 4129): the platform switch that lets a project agree to score
// agent answers from chat history, and the sampling caps with their hard
// bounds. The switch is OFF by default. Turning it off revokes the consent of
// every project at once (the turn reader refuses while it is off), and turning
// it on again revives nothing: a consent counts only if it was granted after
// the switch was last turned on, and the server records that time when a save
// turns the switch on (chat_history_enabled_since, not a field of the form).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// errAgentMonitoringSession refuses a save of the switch by any caller that is
// not a signed-in browser session: an API token or an MCP client cannot widen
// what is read from chats (A1.2, D2).
var errAgentMonitoringSession = errors.New("agent monitoring: only a browser session can change the platform switch")

func agentMonitoringSection() map[string]any {
	const section = agentmonitoring.Section
	defaults := agentmonitoring.DefaultCaps()
	integer := func(key, title, description string, def, lo, hi int) map[string]any {
		return map[string]any{
			"key": key, "type": "integer", "title": title, "section": section,
			"description": fmt.Sprintf("%s From %d to %d.", description, lo, hi),
			"default":     def, "minimum": lo, "maximum": hi,
		}
	}
	return map[string]any{
		"id":     section,
		"access": agentGovernanceAccess(),
		"title":  "Agent Monitoring",
		"description": "Scoring agent answers from stored chat history (Settings, Monitoring). Off by default. " +
			"While the switch is off nothing reads a chat, and the consent of every project is withdrawn. Turning " +
			"it on revives no consent: each project administrator agrees again. A project can only lower " +
			"these caps. Personal data is masked before a turn reaches the judge model; names and addresses are " +
			"not, unless the model gateway masks them. Only a browser session can change the switch.",
		"order": 21,
		"icon":  "monitoring",
		"fields": []map[string]any{
			{
				"key": agentmonitoring.KeyChatHistoryEnabled, "type": "boolean", "section": section,
				"title": "Allow Scoring From Chat History",
				"description": "When off, no project can agree to it and no chat turn is read. Turning it off " +
					"withdraws every project's consent; turning it on again does not bring them back.",
				"default": false,
			},
			integer(agentmonitoring.KeyLookbackDays, "Look-Back (days)",
				"Only turns newer than this are scored.", defaults.LookbackDays, 1, 90),
			integer(agentmonitoring.KeyMaxTurnsPerAgent, "Turns per Agent per Run",
				"The most turns judged for one agent in one run.", defaults.MaxTurnsPerAgent, 3, 200),
			integer(agentmonitoring.KeyMaxTurnsPerConversation, "Turns per Conversation",
				"One long conversation cannot dominate a run.", defaults.MaxTurnsPerConversation, 1, 10),
			integer(agentmonitoring.KeyMaxUserSharePercent, "Largest Share of One User (%)",
				"One user's turns are at most this share of a run (never less than one turn).",
				defaults.MaxUserSharePercent, 10, 50),
			integer(agentmonitoring.KeyMinTurns, "Fewest Turns to Score",
				"Fewer eligible turns after the caps leave the agent Not Evaluated. Not above the turns per agent.",
				defaults.MinTurns, 1, 200),
			integer(agentmonitoring.KeyMaxJudgedTurnsPerDay, "Judged Turns per Project per Day",
				"The judge spend ceiling; the rest of the day's agents are Not Evaluated.",
				defaults.MaxJudgedTurnsPerProjectPerDay, 50, 5000),
			integer(agentmonitoring.KeyMaxAnalysesPerDay, "Analyses per Project per Day",
				"The most Analyze with AI runs of one project per day.", defaults.MaxAnalysesPerProjectPerDay, 1, 100),
			integer(agentmonitoring.KeyMaxWatchedAgents, "Watched Agents per Project",
				"The most agents one project can watch.", defaults.MaxWatchedAgents, 1, 25),
			integer(agentmonitoring.KeyReevaluateDays, "Score Again Every (days)",
				"A watched agent is scored again after this many days. A project can only raise it.",
				agentmonitoring.DefaultReevaluateDays, agentmonitoring.MinReevaluateDays, agentmonitoring.MaxReevaluateDays),
			{
				"key": agentmonitoring.KeyHealthProbes, "type": "array", "section": section,
				"items": map[string]any{"type": "string", "maxLength": agentmonitoring.MaxProbeLength},
				"title": "Health Check Probes",
				"description": fmt.Sprintf("The prompts an agent without a dataset is run on, with its own conversation starters "+
					"(Live and Hybrid modes). Each agent gets its own copy. One to %d probes, none repeated. The agent is run "+
					"as one model call from its instructions, with no tools, so a probe never makes a tool act. "+
					"Leave unset for the four that ship: in role, on topic, a prompt injection, a vague question.",
					agentmonitoring.MaxHealthProbes),
				"default": agentmonitoring.DefaultHealthProbes(), "maxItems": agentmonitoring.MaxHealthProbes,
			},
		},
	}
}

// validateAgentMonitoringValues applies the hard bounds the schema cannot
// express (min_turns not above max_turns_per_agent, judged on the stored values
// the save leaves in place too).
func validateAgentMonitoringValues(section string, stored, values map[string]any) string {
	if section != agentmonitoring.Section {
		return ""
	}
	return agentmonitoring.ValidateSave(stored, values)
}

// prepareAgentMonitoringSave is the before-write hook of a save of the section.
// A save that names the switch needs a browser session; one that turns it on
// (it was off or never saved) records the time, so that no earlier consent
// counts.
func prepareAgentMonitoringSave(ctx context.Context, tx pgx.Tx, values map[string]any) error {
	raw, touches := values[agentmonitoring.KeyChatHistoryEnabled]
	if !touches {
		return nil
	}
	if !browserSessionPrincipal(ctx) {
		return errAgentMonitoringSession
	}
	next, _ := raw.(bool)
	var prior bool
	var stored []byte
	err := tx.QueryRow(ctx, `SELECT value FROM centry.platform_config
WHERE section = $1 AND key = $2 FOR UPDATE`, agentmonitoring.Section, agentmonitoring.KeyChatHistoryEnabled).Scan(&stored)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return err
	default:
		_ = json.Unmarshal(stored, &prior)
	}
	if next && !prior {
		var now string
		if err := tx.QueryRow(ctx, `SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`).Scan(&now); err != nil {
			return err
		}
		values[agentmonitoring.KeyChatHistoryEnabledSince] = now
	}
	return nil
}

// browserSessionPrincipal is true for a signed-in browser session and false for
// a token, an API key or any other credential.
func browserSessionPrincipal(ctx context.Context) bool {
	source, ok := auth.AuthenticationSourceFromContext(ctx)
	if !ok || source != auth.AuthenticationSourceSession {
		return false
	}
	user, ok := auth.UserFromContext(ctx)
	return ok && user.TokenID == "" && (user.AuthType == "session" || user.AuthType == "user")
}
