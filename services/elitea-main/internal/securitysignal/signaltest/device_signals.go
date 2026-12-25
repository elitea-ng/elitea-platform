package signaltest

// The desktop device signal producer in the no-content journey (ADR-0058
// E9.8b #2700): the refused computer, browser and local tool steps of a
// local turn commit at the signal contract, read from the committed tool
// calls the way the commit's store reads them (localturn.DeviceStepOf) and
// stored through the device signal hook. Every free string a step record
// holds carries a marker text: the typed text, the window title, the
// element's name and role, the URL host and path, the screenshot's fields,
// the tool's arguments and output, and a bundle id that is not a bundle id.

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/localturn"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func init() {
	Register(Producer{Name: "desktop-device", Trigger: triggerDesktopDevice})
}

// DeviceToolCalls are the committed tool calls of the journey's device
// commit, with every marker in every free field of the step records.
func DeviceToolCalls(m Markers) map[string]map[string]any {
	text := map[string]any{"chars": 6, "digest": "sha256:ab", "value": m.SecretText()}
	screenshot := map[string]any{"taken": true, "mime": m.PromptText(), "artifact": m.ToolResultText()}
	return map[string]map[string]any{
		"run-secure": {
			"tool_name": "computer_type", "tool_inputs": map[string]any{"text": m.SecretText()},
			"tool_output": m.ToolResultText(),
			"computer_step": map[string]any{
				"v": 1, "tool": "computer_type", "outcome": m.PromptText(), "outcome_kind": "refused_secure_field",
				"bundle_id": "com.example.notes", "window_title": m.PromptText(), "action": "type",
				"ref": m.ToolResultText(), "text": text, "screenshot": screenshot, "typed": m.SecretText(),
			},
		},
		"run-app": {
			"tool_name": "computer_click",
			"computer_step": map[string]any{
				"v": 1, "tool": "computer_click", "outcome_kind": "refused_policy",
				"bundle_id": "/Users/" + m.Secret + "/App.app", "window_title": m.SecretText(),
			},
		},
		"run-browser": {
			"tool_name": "browser_type",
			"browser_step": map[string]any{
				"v": 1, "tool": "browser_type", "outcome_kind": "refused_egress", "host": m.PromptText(),
				"path": "/" + m.ToolResult + "/reset", "ref": "e1", "role": m.PromptText(), "name": m.ToolResultText(),
				"text": text, "screenshot": screenshot,
			},
		},
		"run-shell": {
			"tool_name": "shell", "tool_inputs": map[string]any{"command": m.SecretText()},
			"local_step": map[string]any{"v": 1, "tool": "shell", "outcome_kind": "refused_policy"},
		},
	}
}

func triggerDesktopDevice(ctx context.Context, env Env) ([]string, error) {
	commit := localturn.DeviceCommit{
		ProjectID: Project, ActorUserID: objectids.UserIDFromTestNumber(1), ExecutionID: "exec-desktop-device",
		SignalContract: localturn.SignalContractOutcomeKinds,
	}
	for _, key := range []string{"run-secure", "run-app", "run-browser", "run-shell"} {
		step, ok := localturn.DeviceStepOf(key, DeviceToolCalls(env.Markers)[key])
		if !ok {
			return nil, fmt.Errorf("the device step %s was not read", key)
		}
		commit.Steps = append(commit.Steps, step)
	}
	inputs := securitysignal.DeriveDeviceSignals(commit)
	if len(inputs) != 4 {
		return nil, fmt.Errorf("the device producer derived %d signals, want 4", len(inputs))
	}
	hook := securitysignal.DeviceSignals(env.Ingester)
	if err := pgx.BeginFunc(ctx, env.DB, func(tx pgx.Tx) error { return hook(ctx, tx, commit) }); err != nil {
		return nil, fmt.Errorf("device commit: %w", err)
	}
	ids := make([]string, 0, len(inputs))
	for _, in := range inputs {
		ids = append(ids, in.EventID)
	}
	return ids, nil
}
